package firmware

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/internal/history"
)

func recordIsolatedHistory(t *testing.T) *history.Recorder {
	t.Helper()
	recorder := &history.Recorder{Dir: filepath.Join(t.TempDir(), "history")}
	restore := history.SetActive(recorder)
	t.Cleanup(restore)
	return recorder
}

func readRecordedEvents(t *testing.T, recorder *history.Recorder) []history.Event {
	t.Helper()
	events, skipped, err := recorder.Read(200)
	if err != nil || skipped != 0 {
		t.Fatalf("read history: events=%d skipped=%d err=%v", len(events), skipped, err)
	}
	return events
}

func assertNoPrivateDataOnDisk(t *testing.T, recorder *history.Recorder, secrets ...string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(recorder.Dir, "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("expected history jsonl file in %s, got %v err=%v", recorder.Dir, files, err)
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range secrets {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("private string %q leaked into %s:\n%s", secret, path, string(raw))
			}
		}
	}
}

type dectBackendOverride struct {
	*sitelDECTWorld
	runtimeFn func(context.Context, USBDevice, *sitelDECTArchive) (sitelDECTIdentity, error)
	enterFn   func(context.Context, USBDevice, byte) error
}

func (b *dectBackendOverride) runtime(ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
	if b.runtimeFn != nil {
		return b.runtimeFn(ctx, device, archive)
	}
	return b.sitelDECTWorld.runtime(ctx, device, archive)
}

func (b *dectBackendOverride) enter(ctx context.Context, device USBDevice, address byte) error {
	if b.enterFn != nil {
		return b.enterFn(ctx, device, address)
	}
	return b.sitelDECTWorld.enter(ctx, device, address)
}

type preflightStubIO struct {
	replies map[[3]byte][]byte
	queue   [][]byte
}

func (p *preflightStubIO) Write(_ context.Context, packet []byte) error {
	if len(packet) < 7 {
		return errors.New("short management packet")
	}
	address, seq, class, op := packet[1], packet[3], packet[5], packet[6]
	key := [3]byte{address, class, op}
	payload, ok := p.replies[key]
	if !ok {
		reply := []byte{5, 0, address, seq, 0xc6, 0xfe, 1}
		p.queue = append(p.queue, reply)
		return nil
	}
	reply := append([]byte{5, 0, address, seq, 0xc0 | byte(6+len(payload)), class, op}, payload...)
	p.queue = append(p.queue, reply)
	return nil
}

func (p *preflightStubIO) Read(context.Context) ([]byte, error) {
	if len(p.queue) == 0 {
		return nil, context.DeadlineExceeded
	}
	reply := p.queue[0]
	p.queue = p.queue[1:]
	return reply, nil
}

func TestSitelDECTHistoryHappyPathRecordsOrderedStages(t *testing.T) {
	recorder := recordIsolatedHistory(t)
	w := makeSitelDECTWorld(sitelDECTProfiles[1]) // Engage 65
	state := dectTestState(w)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.run(ctx, &state); err != nil {
		t.Fatalf("DECT install failed: %v", err)
	}

	events := readRecordedEvents(t, recorder)
	wantStages := []string{
		"sitel-plan",
		"sitel-identify",
		"sitel-enter",
		"sitel-wait-boot",
		"sitel-open-boot",
		"sitel-prepare",
		"sitel-transfer",
		"sitel-verify",
		"sitel-start-runtime",
		"sitel-wait-runtime",
		"sitel-identify",
	}
	if len(events) != len(wantStages)*2 {
		t.Fatalf("event count = %d, want %d: %+v", len(events), len(wantStages)*2, events)
	}
	runtimePID := w.archive.Profile.RuntimePIDs[0]
	bootPID := w.archive.Profile.BootPID
	for i, stage := range wantStages {
		startEvt := events[i*2]
		okEvt := events[i*2+1]
		if startEvt.Component != "firmware" || startEvt.Action != stage || startEvt.Phase != "start" || startEvt.Connection != "usb" {
			t.Fatalf("stage %d start mismatch: %+v", i, startEvt)
		}
		if okEvt.Component != "firmware" || okEvt.Action != stage || okEvt.Phase != "ok" || okEvt.Error != "" || okEvt.Connection != "usb" {
			t.Fatalf("stage %d ok mismatch: %+v", i, okEvt)
		}
		wantPID := runtimePID
		if i >= 4 && i <= 9 {
			wantPID = bootPID
		}
		if startEvt.USBProduct != wantPID || okEvt.USBProduct != wantPID {
			t.Fatalf("stage %d (%s) PID = 0x%04x/0x%04x, want 0x%04x", i, stage, startEvt.USBProduct, okEvt.USBProduct, wantPID)
		}
	}
	assertNoPrivateDataOnDisk(t, recorder, "base-fixture", "docked-fixture", w.base.device().SysPath)
}

func TestSitelDECTHistoryFailuresRecordExactStageAndCode(t *testing.T) {
	t.Run("not-docked", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		io := &preflightStubIO{replies: map[[3]byte][]byte{
			{1, engage75StatusClass, engage75StatusOp}: {0x00, 0x00},
			{1, engage75DockedClass, engage75DockedOp}: {0x00},
		}}
		preflightErr := (&sitelRuntime{io: io}).engage75VendorPreflight(context.Background())
		const wantText = "engage 75 headset is not docked; dock the headset in its base"
		if preflightErr == nil || preflightErr.Error() != wantText {
			t.Fatalf("preflight error = %v, want exact %q", preflightErr, wantText)
		}
		if got := history.Classify(preflightErr); got != "not-docked" {
			t.Fatalf("Classify(preflightErr) = %q, want not-docked", got)
		}

		// Verify coded error survives retryDECTIdentity timeout and records sitel-identify error=not-docked.
		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		state := dectTestState(w)
		backend := &dectBackendOverride{
			sitelDECTWorld: w,
			runtimeFn: func(ctx context.Context, _ USBDevice, _ *sitelDECTArchive) (sitelDECTIdentity, error) {
				return retryDECTIdentity(ctx, func(context.Context) (sitelDECTIdentity, error) {
					return sitelDECTIdentity{}, preflightErr
				}, func(context.Context) error {
					return context.DeadlineExceeded
				})
			},
		}
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error { return nil }, nil)
		if err == nil || !strings.Contains(err.Error(), wantText) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := history.Classify(err); got != "not-docked" {
			t.Fatalf("Classify(runSitelDECTInstall) = %q, want not-docked", got)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Component != "firmware" || last.Action != "sitel-identify" || last.Phase != "error" || last.Error != "not-docked" {
			t.Fatalf("last event = %+v, want sitel-identify error=not-docked", last)
		}
	})

	t.Run("device-busy", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		var busyPayload [2]byte
		binary.LittleEndian.PutUint16(busyPayload[:], engage75BusyBit)
		io := &preflightStubIO{replies: map[[3]byte][]byte{
			{1, engage75StatusClass, engage75StatusOp}: busyPayload[:],
		}}
		preflightErr := (&sitelRuntime{io: io}).engage75VendorPreflight(context.Background())
		const wantText = "engage 75 base is busy; end calls and stop audio first"
		if preflightErr == nil || preflightErr.Error() != wantText {
			t.Fatalf("preflight error = %v, want exact %q", preflightErr, wantText)
		}
		if got := history.Classify(preflightErr); got != "device-busy" {
			t.Fatalf("Classify(preflightErr) = %q, want device-busy", got)
		}

		// Camera busy flag also classifies as device-busy with identical error text.
		camIO := &preflightStubIO{replies: map[[3]byte][]byte{
			{1, engage75StatusClass, engage75StatusOp}: {0x00, 0x00},
			{1, engage75CameraClass, engage75CameraOp}: {0x01},
		}}
		camErr := (&sitelRuntime{io: camIO}).engage75VendorPreflight(context.Background())
		if camErr == nil || camErr.Error() != wantText || history.Classify(camErr) != "device-busy" {
			t.Fatalf("camera busy err = %v classify=%q", camErr, history.Classify(camErr))
		}

		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		state := dectTestState(w)
		backend := &dectBackendOverride{
			sitelDECTWorld: w,
			runtimeFn: func(ctx context.Context, _ USBDevice, _ *sitelDECTArchive) (sitelDECTIdentity, error) {
				return retryDECTIdentity(ctx, func(context.Context) (sitelDECTIdentity, error) {
					return sitelDECTIdentity{}, preflightErr
				}, func(context.Context) error {
					return context.DeadlineExceeded
				})
			},
		}
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error { return nil }, nil)
		if err == nil || !strings.Contains(err.Error(), wantText) {
			t.Fatalf("unexpected error: %v", err)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "sitel-identify" || last.Phase != "error" || last.Error != "device-busy" {
			t.Fatalf("last event = %+v, want sitel-identify error=device-busy", last)
		}
	})

	t.Run("version-mismatch-downgrade", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		w.base.version = "9.9.9"
		state := dectTestState(w)
		err := w.run(context.Background(), &state)
		const wantText = "a DECT component is newer than this archive; refusing a downgrade"
		if err == nil || err.Error() != wantText {
			t.Fatalf("err = %v, want exact %q", err, wantText)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "sitel-identify" || last.Phase != "error" || last.Error != "version-mismatch" {
			t.Fatalf("last event = %+v, want sitel-identify error=version-mismatch", last)
		}
	})

	t.Run("version-mismatch-post-restart", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		state := dectTestState(w)
		calls := 0
		backend := &dectBackendOverride{
			sitelDECTWorld: w,
			runtimeFn: func(ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
				calls++
				id, err := w.runtime(ctx, device, archive)
				if calls > 1 {
					id.Base.Version = "1.0.0"
				}
				return id, err
			},
		}
		previous := commandLineRiskAccepted.Swap(true)
		defer commandLineRiskAccepted.Store(previous)
		check := func() bool { return w.saved != nil && w.saved.Phase == "flashing" }
		w.base.checkpoint, w.head.checkpoint = check, check
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error { copyState := state; w.saved = &copyState; return nil }, nil)
		const wantText = "DECT component versions did not verify after restart"
		if err == nil || err.Error() != wantText {
			t.Fatalf("err = %v, want exact %q", err, wantText)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "sitel-identify" || last.Phase != "error" || last.Error != "version-mismatch" {
			t.Fatalf("last event = %+v, want post-restart sitel-identify error=version-mismatch", last)
		}
	})

	t.Run("identity-changed-headset-swap", func(t *testing.T) {
		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		state := dectTestState(w)
		if err := w.run(context.Background(), &state); err != nil {
			t.Fatalf("initial run failed: %v", err)
		}
		// Record only the recovery attempt cleanly.
		recorder := recordIsolatedHistory(t)
		w.headSerial = "PRIVATE_SWAPPED_HEADSET"
		err := w.run(context.Background(), &state)
		if err == nil || !strings.Contains(err.Error(), "DECT base, docked headset or region changed during recovery") {
			t.Fatalf("unexpected error: %v", err)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "sitel-identify" || last.Phase != "error" || last.Error != "identity-changed" {
			t.Fatalf("last event = %+v, want sitel-identify error=identity-changed", last)
		}
		assertNoPrivateDataOnDisk(t, recorder, "PRIVATE_SWAPPED_HEADSET")
	})

	t.Run("identity-changed-bootloader-image-id", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		w.head.wrongImageID = true
		state := dectTestState(w)
		err := w.run(context.Background(), &state)
		if err == nil || !strings.Contains(err.Error(), "DECT bootloader component image ID mismatch") {
			t.Fatalf("unexpected error: %v", err)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "sitel-prepare" || last.Phase != "error" || last.Error != "identity-changed" {
			t.Fatalf("last event = %+v, want sitel-prepare error=identity-changed", last)
		}
	})

	t.Run("recovery-required-wrong-port", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		w.base.bootMode = true
		state := dectTestState(w)
		state.Protocol = 4
		state.BootPID = w.archive.Profile.BootPID
		state.USBPort = "9-9"
		state.Phase = "flashing"
		state.SitelDECT = &sitelDECTRecovery{HeadsetImagePID: w.archive.Profile.HeadsetImagePID}
		err := w.run(context.Background(), &state)
		const wantText = "DECT recovery needs its original USB port"
		if err == nil || err.Error() != wantText {
			t.Fatalf("err = %v, want exact %q", err, wantText)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "sitel-plan" || last.Phase != "error" || last.Error != "recovery-required" {
			t.Fatalf("last event = %+v, want sitel-plan error=recovery-required", last)
		}
	})

	t.Run("panic-captured-on-active-stage", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		w := makeSitelDECTWorld(sitelDECTProfiles[1])
		state := dectTestState(w)
		backend := &dectBackendOverride{
			sitelDECTWorld: w,
			enterFn: func(context.Context, USBDevice, byte) error {
				panic("synthetic DECT panic")
			},
		}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error { return nil }, nil)
		}()
		if recovered != "synthetic DECT panic" {
			t.Fatalf("recovered = %v, want synthetic DECT panic", recovered)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "sitel-enter" || last.Phase != "error" || last.Error != "panic" {
			t.Fatalf("last event = %+v, want sitel-enter error=panic", last)
		}
		assertNoPrivateDataOnDisk(t, recorder, "synthetic DECT panic")
	})
}

// csrMultiPartTransport handles arbitrary multi-partition, multi-chunk CSR OTA transfers
// without emitting any per-chunk history events.
type csrMultiPartTransport struct {
	address      byte
	preload      int
	partChunks   map[byte]int
	failVerifyOn map[byte]byte
	currentPart  byte
	replies      [][]byte
	eventSeq     byte
}

func newCSRMultiPartTransport(address byte, preload int, partitions []OtaPartition) *csrMultiPartTransport {
	counts := map[byte]int{}
	for _, p := range partitions {
		counts[p.ID] = len(splitChunksSized(p.Data, extendedCSRChunkBytes))
	}
	return &csrMultiPartTransport{
		address:      address,
		preload:      preload,
		partChunks:   counts,
		failVerifyOn: map[byte]byte{},
		eventSeq:     0x40,
	}
}

func (f *csrMultiPartTransport) Close() error { return nil }

func (f *csrMultiPartTransport) nextEventSeq() byte {
	s := f.eventSeq
	f.eventSeq++
	return s
}

func (f *csrMultiPartTransport) Write(report []byte) error {
	address, seq, flags, class, op := report[1], report[3], report[4], report[5], report[6]
	if flags&0xc0 == GnpFlagQuery {
		data := []byte{2, 0x01, 0x82}
		switch {
		case class == 0x02 && op == 0x03:
			data = []byte{5, '1', '.', '4', '.', '8'}
		case class == 0x02 && op == 0x11:
			data = []byte{0x17, 0x25}
		case class == 0x12 && op == 0x00:
			data = []byte{0, 0, 0, 0}
		}
		reply := append([]byte{GnpReportID, 0x00, address, seq, GnpFlagResponse | byte(6+len(data)), class, op}, data...)
		f.replies = append(f.replies, padTo64(reply))
		return nil
	}
	if class == GnpClassCsrOta && op == OtaOpWriteBlock {
		idx := int(binary.LittleEndian.Uint16(report[7:9]))
		if idx%f.preload == 0 {
			var payload [4]byte
			binary.LittleEndian.PutUint32(payload[:], uint32(idx))
			evt := append([]byte{GnpReportID, 0x00, f.address, f.nextEventSeq(), GnpFlagEvent, GnpEventTag, OtaEventPreloadProgress}, payload[:]...)
			f.replies = append(f.replies, padTo64(evt))
		}
		if idx == f.partChunks[f.currentPart]-1 {
			status := f.failVerifyOn[f.currentPart]
			evt := []byte{GnpReportID, 0x00, f.address, f.nextEventSeq(), 0x07, GnpEventTag, OtaEventVerifyStatus, status}
			f.replies = append(f.replies, padTo64(evt))
		}
		return nil
	}
	ack := append([]byte{GnpReportID, 0x00, address, seq, GnpFlagAck, GnpAckOK}, report[1:6]...)
	f.replies = append(f.replies, padTo64(ack))
	switch op {
	case OtaOpSelectPartition:
		f.currentPart = report[7]
	case OtaOpSendStart:
		evt := []byte{GnpReportID, 0x00, f.address, f.nextEventSeq(), GnpFlagEvent, GnpEventTag, OtaEventFlashEraseDone, 0, 0, 0, 0}
		f.replies = append(f.replies, padTo64(evt))
	}
	return nil
}

func (f *csrMultiPartTransport) Read(time.Duration) ([]byte, error) {
	if len(f.replies) == 0 {
		return nil, errors.New("test transport read timeout")
	}
	r := f.replies[0]
	f.replies = f.replies[1:]
	return r, nil
}

func TestCSROTAHistoryHappyPathIsStageLevelAndBounded(t *testing.T) {
	recorder := recordIsolatedHistory(t)
	largePayload := make([]byte, 52*120) // 120 chunks in partition 1
	for i := range largePayload {
		largePayload[i] = byte(i)
	}
	footer := makeTestFooter256() // 5 chunks in partition 254
	partitions := []OtaPartition{
		{ID: 1, CRC32: csrImageCRC(largePayload), Data: largePayload},
		{ID: 254, CRC32: csrImageCRC(footer), Data: footer},
	}
	tr := newCSRMultiPartTransport(GnpSrcHost, 10, partitions)
	u := NewCsrOtaUpdater(tr, CsrOtaOptions{
		AckTimeout:    200 * time.Millisecond,
		EraseTimeout:  200 * time.Millisecond,
		VerifyTimeout: 200 * time.Millisecond,
		ReattachWait:  200 * time.Millisecond,
		Preload:       10,
	}, 64, GnpSrcHost, 0x2517)
	u.recordCommit = func() error { return nil }
	u.verifyReattach = func() error { return nil }

	if err := u.FlashAll(partitions, [3]byte{1, 6, 2}); err != nil {
		t.Fatalf("FlashAll failed: %v", err)
	}

	events := readRecordedEvents(t, recorder)
	wantStages := []string{"csr-prepare", "csr-transfer", "csr-verify", "csr-commit", "csr-reattach"}
	if len(events) != len(wantStages)*2 {
		t.Fatalf("event count = %d (want %d; must not emit per-chunk events): %+v", len(events), len(wantStages)*2, events)
	}
	var gotStages []string
	for i := 0; i < len(events); i += 2 {
		if events[i].Component != "firmware" || events[i].Phase != "start" || events[i+1].Phase != "ok" || events[i].Action != events[i+1].Action {
			t.Fatalf("stage pair %d mismatch: start=%+v end=%+v", i/2, events[i], events[i+1])
		}
		if events[i].USBProduct != 0x2517 || events[i].Connection != "usb" {
			t.Fatalf("stage %s metadata mismatch: %+v", events[i].Action, events[i])
		}
		gotStages = append(gotStages, events[i].Action)
	}
	if !reflect.DeepEqual(gotStages, wantStages) {
		t.Fatalf("stages = %v, want %v", gotStages, wantStages)
	}
}

func TestCSROTAHistoryFailuresRecordExactStageAndCode(t *testing.T) {
	t.Run("verify-failed-final-partition", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		footer := makeTestFooter256()
		tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
		tr.verifyStatus = 0x01
		u := NewCsrOtaUpdater(tr, CsrOtaOptions{
			AckTimeout:    200 * time.Millisecond,
			EraseTimeout:  200 * time.Millisecond,
			VerifyTimeout: 200 * time.Millisecond,
			ReattachWait:  200 * time.Millisecond,
			Preload:       10,
		}, 64, GnpSrcHost, 0x2517)
		u.verifyReattach = func() error { return nil }

		err := u.FlashAll([]OtaPartition{{ID: 254, CRC32: csrImageCRC(footer), Data: footer}}, [3]byte{1, 6, 2})
		const wantText = "partition 254 verifyStatus failed: 01"
		if err == nil || err.Error() != wantText {
			t.Fatalf("err = %v, want exact %q", err, wantText)
		}
		if got := history.Classify(err); got != "verify-failed" {
			t.Fatalf("Classify = %q, want verify-failed", got)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "csr-verify" || last.Phase != "error" || last.Error != "verify-failed" || last.USBProduct != 0x2517 {
			t.Fatalf("last event = %+v, want csr-verify error=verify-failed", last)
		}
	})

	t.Run("verify-failed-early-partition", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		part1 := make([]byte, 52*3)
		footer := makeTestFooter256()
		partitions := []OtaPartition{
			{ID: 1, CRC32: csrImageCRC(part1), Data: part1},
			{ID: 254, CRC32: csrImageCRC(footer), Data: footer},
		}
		tr := newCSRMultiPartTransport(GnpSrcHost, 10, partitions)
		tr.failVerifyOn[1] = 0x02
		u := NewCsrOtaUpdater(tr, CsrOtaOptions{
			AckTimeout:    200 * time.Millisecond,
			EraseTimeout:  200 * time.Millisecond,
			VerifyTimeout: 200 * time.Millisecond,
			ReattachWait:  200 * time.Millisecond,
			Preload:       10,
		}, 64, GnpSrcHost, 0x2517)
		u.verifyReattach = func() error { return nil }

		err := u.FlashAll(partitions, [3]byte{1, 6, 2})
		const wantText = "partition 1 verifyStatus failed: 02"
		if err == nil || err.Error() != wantText {
			t.Fatalf("err = %v, want exact %q", err, wantText)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "csr-verify" || last.Phase != "error" || last.Error != "verify-failed" {
			t.Fatalf("last event = %+v, want csr-verify error=verify-failed", last)
		}
	})

	t.Run("timeout-on-chunk-exhaustion", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		footer := makeTestFooter256()
		tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
		tr.chunkErrors[4] = []error{
			wrappedHidrawWriteErr(syscall.ETIMEDOUT),
			wrappedHidrawWriteErr(syscall.ETIMEDOUT),
			wrappedHidrawWriteErr(syscall.ETIMEDOUT),
			wrappedHidrawWriteErr(syscall.ETIMEDOUT),
		}
		u := NewCsrOtaUpdater(tr, CsrOtaOptions{
			AckTimeout:    200 * time.Millisecond,
			EraseTimeout:  200 * time.Millisecond,
			VerifyTimeout: 200 * time.Millisecond,
			ReattachWait:  200 * time.Millisecond,
			Preload:       10,
		}, 64, GnpSrcHost, 0x2517)
		u.sleep = func(time.Duration) {}
		u.verifyReattach = func() error { return nil }

		err := u.FlashAll([]OtaPartition{{ID: 254, CRC32: csrImageCRC(footer), Data: footer}}, [3]byte{1, 6, 2})
		if err == nil || !strings.Contains(err.Error(), "partition 254 chunk 4") || !errors.Is(err, syscall.ETIMEDOUT) {
			t.Fatalf("unexpected chunk exhaustion error: %v", err)
		}
		events := readRecordedEvents(t, recorder)
		if len(events) != 4 {
			t.Fatalf("event count = %d, want 4 (csr-prepare start/ok + csr-transfer start/error): %+v", len(events), events)
		}
		last := events[len(events)-1]
		if last.Action != "csr-transfer" || last.Phase != "error" || last.Error != "timeout" {
			t.Fatalf("last event = %+v, want csr-transfer error=timeout", last)
		}
		assertNoPrivateDataOnDisk(t, recorder, "/dev/hidraw17")
	})

	t.Run("version-mismatch-on-reattach", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		footer := makeTestFooter256()
		tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
		original := USBDevice{SysPath: "/sys/bus/usb/devices/1-2", VendorID: JabraVendorID, ProductID: 0x2517, Serial: "PRIVATE_SERIAL_123"}

		u := NewCsrOtaUpdater(tr, CsrOtaOptions{
			AckTimeout:    200 * time.Millisecond,
			EraseTimeout:  200 * time.Millisecond,
			VerifyTimeout: 200 * time.Millisecond,
			ReattachWait:  200 * time.Millisecond,
			Preload:       10,
		}, 64, GnpSrcHost, 0x2517)
		u.recordCommit = func() error { return nil }
		u.verifyReattach = func() error {
			return awaitCSRReattach(context.Background(), original, "1.6.2", csrReattachSteps{
				originalGone: func() bool { return true },
				enumerate:    func() ([]USBDevice, error) { return []USBDevice{original}, nil },
				readVersion:  func(USBDevice, time.Duration) (string, error) { return "1.4.8", nil },
				wait:         func(context.Context) error { return nil },
			})
		}

		err := u.FlashAll([]OtaPartition{{ID: 254, CRC32: csrImageCRC(footer), Data: footer}}, [3]byte{1, 6, 2})
		const wantText = "installed firmware reads 1.4.8, expected 1.6.2"
		if err == nil || err.Error() != wantText {
			t.Fatalf("err = %v, want exact %q", err, wantText)
		}
		if got := history.Classify(err); got != "version-mismatch" {
			t.Fatalf("Classify = %q, want version-mismatch", got)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "csr-reattach" || last.Phase != "error" || last.Error != "version-mismatch" {
			t.Fatalf("last event = %+v, want csr-reattach error=version-mismatch", last)
		}
		assertNoPrivateDataOnDisk(t, recorder, "PRIVATE_SERIAL_123", "/sys/bus/usb/devices/1-2")
	})

	t.Run("identity-changed-on-reattach", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		footer := makeTestFooter256()
		tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
		original := USBDevice{SysPath: "/sys/bus/usb/devices/1-2", VendorID: JabraVendorID, ProductID: 0x2517, Serial: "PRIVATE_SERIAL_A"}
		other := original
		other.Serial = "PRIVATE_SERIAL_B"

		u := NewCsrOtaUpdater(tr, CsrOtaOptions{
			AckTimeout:    200 * time.Millisecond,
			EraseTimeout:  200 * time.Millisecond,
			VerifyTimeout: 200 * time.Millisecond,
			ReattachWait:  200 * time.Millisecond,
			Preload:       10,
		}, 64, GnpSrcHost, 0x2517)
		u.recordCommit = func() error { return nil }
		u.verifyReattach = func() error {
			return awaitCSRReattach(context.Background(), original, "1.6.2", csrReattachSteps{
				originalGone: func() bool { return true },
				enumerate:    func() ([]USBDevice, error) { return []USBDevice{other}, nil },
				readVersion:  func(USBDevice, time.Duration) (string, error) { t.Fatal("must not query wrong serial"); return "", nil },
				wait:         func(context.Context) error { return nil },
			})
		}

		err := u.FlashAll([]OtaPartition{{ID: 254, CRC32: csrImageCRC(footer), Data: footer}}, [3]byte{1, 6, 2})
		const wantText = "reconnected firmware target has a different serial identity"
		if err == nil || err.Error() != wantText {
			t.Fatalf("err = %v, want exact %q", err, wantText)
		}
		events := readRecordedEvents(t, recorder)
		last := events[len(events)-1]
		if last.Action != "csr-reattach" || last.Phase != "error" || last.Error != "identity-changed" {
			t.Fatalf("last event = %+v, want csr-reattach error=identity-changed", last)
		}
		assertNoPrivateDataOnDisk(t, recorder, "PRIVATE_SERIAL_A", "PRIVATE_SERIAL_B")
	})
}

func TestFirmwareInstallGatingAndDiePreserveHistoryCodes(t *testing.T) {
	t.Run("opt-in-required", func(t *testing.T) {
		t.Setenv(HardwareWriteEnv, "")
		previous := commandLineRiskAccepted.Swap(false)
		defer commandLineRiskAccepted.Store(previous)
		err := requireHardwareWrites()
		if err == nil || err.Error() != "firmware installation requires the explicit --i-accept-risk option" {
			t.Fatalf("unexpected requireHardwareWrites err: %v", err)
		}
		if got := history.Classify(err); got != "opt-in-required" {
			t.Fatalf("Classify(requireHardwareWrites) = %q, want opt-in-required", got)
		}

		t.Setenv(CSRLanguageEnv, "")
		if got := history.Classify(checkCSRLanguageOptIn()); got != "opt-in-required" {
			t.Fatalf("Classify(checkCSRLanguageOptIn) = %q, want opt-in-required", got)
		}
	})

	t.Run("recovery-required-conflicting-archive", func(t *testing.T) {
		t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
		existing := firmwareRecoveryState{
			FormatVersion:   firmwareRecoveryStateVersion,
			ArchiveSHA256:   strings.Repeat("a", 64),
			ProductName:     "Jabra Evolve2 85",
			FirmwareVersion: "1.5.7",
			TargetUSBPIDs:   []string{"0x24B7"},
			Attempt:         1,
		}
		if err := saveFirmwareRecoveryState(existing); err != nil {
			t.Fatal(err)
		}
		archivePath := filepath.Join(t.TempDir(), "other.zip")
		if err := os.WriteFile(archivePath, []byte("different archive bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := prepareFirmwareTransfer(archivePath, &BuildVector{
			ProductName:   "Jabra Evolve2 85",
			Version:       "1.6.0",
			TargetUSBPIDs: []string{"0x24B7"},
		})
		if err == nil || !strings.Contains(err.Error(), "expects archive SHA-256") {
			t.Fatalf("unexpected prepareFirmwareTransfer err: %v", err)
		}
		if got := history.Classify(err); got != "recovery-required" {
			t.Fatalf("Classify(prepareFirmwareTransfer) = %q, want recovery-required", got)
		}
	})

	t.Run("die-preserves-coded-errors-and-text", func(t *testing.T) {
		inner := firmwareHistoryError("not-docked", errors.New("engage 75 headset is not docked; dock the headset in its base"))
		runErr := func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					if failure, ok := recovered.(commandFailure); ok {
						if failure.err != nil {
							err = failure.err
						} else {
							err = errors.New(failure.message)
						}
						return
					}
					panic(recovered)
				}
			}()
			die("DECT firmware: %v", inner)
			return nil
		}()
		const wantText = "DECT firmware: engage 75 headset is not docked; dock the headset in its base"
		if runErr == nil || runErr.Error() != wantText {
			t.Fatalf("runErr = %v, want exact %q", runErr, wantText)
		}
		if !errors.Is(runErr, inner) {
			t.Fatalf("die lost unwrap chain for %v", runErr)
		}
		if got := history.Classify(runErr); got != "not-docked" {
			t.Fatalf("Classify(die wrapped) = %q, want not-docked", got)
		}

		cancelErr := func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					if failure, ok := recovered.(commandFailure); ok {
						if failure.err != nil {
							err = failure.err
						} else {
							err = errors.New(failure.message)
						}
						return
					}
					panic(recovered)
				}
			}()
			dieCoded("cancelled", "firmware install cancelled")
			return nil
		}()
		if cancelErr == nil || cancelErr.Error() != "firmware install cancelled" || history.Classify(cancelErr) != "cancelled" {
			t.Fatalf("cancelErr = %v classify=%q", cancelErr, history.Classify(cancelErr))
		}
	})

	t.Run("extended-csr-verify-failed-and-stages", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		backend, plan := extendedFixture(false)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := runExtendedCSRUpdate(ctx, backend, plan, func(int) error { return nil }, nil); err != nil {
			t.Fatalf("extended CSR happy path failed: %v", err)
		}
		events := readRecordedEvents(t, recorder)
		wantStages := []string{"csr-prepare", "csr-transfer", "csr-verify", "csr-commit", "csr-reattach"}
		if len(events) != len(wantStages)*2 {
			t.Fatalf("extended CSR event count = %d, want %d: %+v", len(events), len(wantStages)*2, events)
		}
		for i, stage := range wantStages {
			if events[i*2].Action != stage || events[i*2].Phase != "start" || events[i*2+1].Action != stage || events[i*2+1].Phase != "ok" {
				t.Fatalf("extended CSR stage %d mismatch: %+v %+v", i, events[i*2], events[i*2+1])
			}
		}

		// Verify failure in extended stage produces verify-failed.
		recorder = recordIsolatedHistory(t)
		badBackend, badPlan := extendedFixture(false)
		badBackend.peers[0].bad = true
		err := runExtendedCSRUpdate(ctx, badBackend, badPlan, func(int) error { return nil }, nil)
		if err == nil || !strings.Contains(err.Error(), "CSR image verification failed: status 1") {
			t.Fatalf("unexpected extended verify err: %v", err)
		}
		if got := history.Classify(err); got != "verify-failed" {
			t.Fatalf("Classify(extended verify) = %q, want verify-failed", got)
		}
		failEvents := readRecordedEvents(t, recorder)
		last := failEvents[len(failEvents)-1]
		if last.Action != "csr-verify" || last.Phase != "error" || last.Error != "verify-failed" {
			t.Fatalf("last extended event = %+v, want csr-verify error=verify-failed", last)
		}
		_ = fmt.Sprint(history.Describe(last))
	})

	t.Run("extended-csr-early-image-verify-timeout", func(t *testing.T) {
		recorder := recordIsolatedHistory(t)
		baseBackend, plan := extendedFixture(false)
		// Two-image stage where image 0 drops verifyStatus so waitEvent times out.
		second := plan.Stages[0].Images[0]
		second.Partition = 1
		plan.Stages[0].Images = append(plan.Stages[0].Images, second)
		backend := &overrideExtendedIOBackend{
			extendedBackendPeer: baseBackend,
			wrapIO: func(peer *extendedUpdatePeer) csrStageIO {
				return &dropVerifyExtendedIO{peer: peer}
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := runExtendedCSRUpdate(ctx, backend, plan, func(int) error { return nil }, nil)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "CSR event 1c") {
			t.Fatalf("unexpected early-image verify timeout err: %v", err)
		}
		if got := history.Classify(err); got != "timeout" {
			t.Fatalf("Classify(early verify timeout) = %q, want timeout", got)
		}
		events := readRecordedEvents(t, recorder)
		wantStages := []string{"csr-prepare", "csr-transfer", "csr-verify"}
		if len(events) != len(wantStages)*2 {
			t.Fatalf("event count = %d, want %d: %+v", len(events), len(wantStages)*2, events)
		}
		last := events[len(events)-1]
		if last.Action != "csr-verify" || last.Phase != "error" || last.Error != "timeout" {
			t.Fatalf("last event = %+v, want csr-verify error=timeout", last)
		}
	})
}

type overrideExtendedIOBackend struct {
	*extendedBackendPeer
	wrapIO func(*extendedUpdatePeer) csrStageIO
}

func (b *overrideExtendedIOBackend) Open(ctx context.Context) (csrExtendedConnection, error) {
	conn, err := b.extendedBackendPeer.Open(ctx)
	if err == nil && b.wrapIO != nil {
		conn.IO = b.wrapIO(b.peers[b.current])
	}
	return conn, err
}

type dropVerifyExtendedIO struct {
	peer *extendedUpdatePeer
}

func (d *dropVerifyExtendedIO) Write(ctx context.Context, raw []byte) error {
	if err := d.peer.Write(ctx, raw); err != nil {
		return err
	}
	for len(d.peer.queue) > 0 {
		last := d.peer.queue[len(d.peer.queue)-1]
		if len(last) >= 7 && last[5] == GnpClassCsrOta && last[6] == OtaEventVerifyStatus {
			d.peer.queue = d.peer.queue[:len(d.peer.queue)-1]
			continue
		}
		break
	}
	return nil
}

func (d *dropVerifyExtendedIO) Read(ctx context.Context) ([]byte, error) {
	if len(d.peer.queue) == 0 {
		return nil, context.DeadlineExceeded
	}
	return d.peer.Read(ctx)
}
