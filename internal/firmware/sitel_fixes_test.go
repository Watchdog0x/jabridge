package firmware

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/internal/history"
)

func TestDecodeSitelInfoSectorOverrideAppliesToBaseOnly(t *testing.T) {
	// 17-byte reply (FwuVersion omitted -> zero) with 4096-byte sectors.
	raw := make([]byte, 17)
	binary.LittleEndian.PutUint32(raw[0:], 0x0b0e1116)
	binary.LittleEndian.PutUint32(raw[4:], 0x100)
	binary.LittleEndian.PutUint32(raw[8:], 4096)
	binary.LittleEndian.PutUint32(raw[12:], 1001)
	raw[16] = 0

	baseInfo, err := decodeSitelInfoForEndpoint(raw, true)
	if err != nil {
		t.Fatalf("base decode failed: %v", err)
	}
	if baseInfo.SectorSize != 65536 {
		t.Fatalf("base zero-version 4096 sector size = %d, want 65536", baseInfo.SectorSize)
	}

	childInfo, err := decodeSitelInfoForEndpoint(raw, false)
	if err != nil {
		t.Fatalf("child decode failed: %v", err)
	}
	if childInfo.SectorSize != 4096 {
		t.Fatalf("non-base zero-version 4096 sector size = %d, want 4096", childInfo.SectorSize)
	}

	// Explicit 19-byte reply with 16-bit version == 0: still base-only.
	raw19 := append(append([]byte(nil), raw...), 0, 0)
	baseInfo19, err := decodeSitelInfoForEndpoint(raw19, true)
	if err != nil || baseInfo19.SectorSize != 65536 {
		t.Fatalf("base 19-byte zero-version decode = %+v, %v", baseInfo19, err)
	}
	childInfo19, err := decodeSitelInfoForEndpoint(raw19, false)
	if err != nil || childInfo19.SectorSize != 4096 {
		t.Fatalf("non-base 19-byte zero-version decode = %+v, %v", childInfo19, err)
	}
}

func TestSitelHIDAssemblerHandlesHeadsetTruncated0x400ReplyQuirk(t *testing.T) {
	layout := sitelHIDLayout{ReportID: 5, ReportBytes: 64, MaxMessage: 2048}
	// Multi-fragment headset reply from src=0x0a to dst=0x00 with declared length
	// 0x400, GNP seq=0x00, reply flags 0xc0 | 9 (9-byte GNP reply), followed by a
	// new 0x30 start frame before the remaining 0x400 bytes arrive.
	gnpReply := []byte{0x00, 0x0a, 0x00, 0xc9, 0x0f, 0x00, 0xaa, 0xbb, 0xcc}
	firstFrame := make([]byte, 64)
	firstFrame[0] = layout.ReportID
	firstFrame[1] = 0x30 // start of multi-fragment message, fragSeq=0
	binary.LittleEndian.PutUint16(firstFrame[2:4], 0x0400)
	firstFrame[4] = 0x01 // messageSequence=1
	copy(firstFrame[5:], gnpReply)

	secondGNP := []byte{0x00, 0x01, 0x02, 0xc6, 0x0f, 0x00, 0x42}
	secondFrame := make([]byte, 64)
	secondFrame[0] = layout.ReportID
	secondFrame[1] = 0x31 // start of new single-frame message, fragSeq=1
	binary.LittleEndian.PutUint16(secondFrame[2:4], uint16(len(secondGNP)))
	secondFrame[4] = 0x02 // messageSequence=2
	copy(secondFrame[5:], secondGNP)

	a := sitelHIDAssembler{layout: layout}
	msg, err := a.Push(firstFrame)
	if err != nil || msg.Complete {
		t.Fatalf("first fragment should buffer without error: msg=%+v err=%v", msg, err)
	}
	msg, err = a.Push(secondFrame)
	if err != nil {
		t.Fatalf("headset 0x400 truncated reply quirk failed: %v", err)
	}
	if !msg.Complete || msg.Truncated == nil {
		t.Fatalf("expected Complete message with Truncated earlier reply, got %+v", msg)
	}
	if msg.Truncated.Sequence != 1 || !bytes.Equal(msg.Truncated.Payload, gnpReply) {
		t.Fatalf("truncated reply mismatch: seq=%d payload=%x want=%x", msg.Truncated.Sequence, msg.Truncated.Payload, gnpReply)
	}
	if msg.Sequence != 2 || !bytes.Equal(msg.Payload, secondGNP) {
		t.Fatalf("following message mismatch: seq=%d payload=%x want=%x", msg.Sequence, msg.Payload, secondGNP)
	}

	// Non-headset interrupted multi-fragment message must still fail.
	badFirst := append([]byte(nil), firstFrame...)
	badFirst[6] = 0x01 // src = base, not headset 0x0a
	b := sitelHIDAssembler{layout: layout}
	if _, err := b.Push(badFirst); err != nil {
		t.Fatalf("unexpected error on initial bad frame: %v", err)
	}
	if _, err := b.Push(secondFrame); err == nil {
		t.Fatal("non-headset interrupted multi-fragment message should still fail")
	}
}

func TestSitelLinkSharesRollingFWUSequenceAcrossEndpoints(t *testing.T) {
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	conn, err := w.boot(context.Background(), w.base.device())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	wire := conn.Root.link.io.(*sitelBootPeer)
	orig := wire.onPacket
	var seen []struct {
		addr byte
		seq  byte
	}
	wire.onPacket = func(packet []byte) ([]byte, error) {
		seen = append(seen, struct {
			addr byte
			seq  byte
		}{addr: packet[0], seq: packet[2]})
		return orig(packet)
	}

	for _, addr := range []byte{1, 10, 3, 10, 1} {
		if _, err := conn.peer(addr).request(context.Background(), 0, nil); err != nil {
			t.Fatalf("request to addr %d failed: %v", addr, err)
		}
	}
	if len(seen) != 5 {
		t.Fatalf("expected 5 requests, saw %d", len(seen))
	}
	for i, got := range seen {
		wantSeq := byte(i + 1)
		if got.seq != wantSeq {
			t.Fatalf("request %d (addr %d) seq = %d, want shared monotonic %d (all=%+v)", i, got.addr, got.seq, wantSeq, seen)
		}
	}
}

func TestSitelDECTDirectBootloaderRecoveryAndChildNAKInstall(t *testing.T) {
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(false) })
	// 1. Engage 65 with headset rejecting 0x11/0x13 in normal mode completes full install.
	profile := sitelDECTProfiles[1] // Engage 65
	w := makeSitelDECTWorld(profile)
	w.base.pid = 0x1123
	backend := &childNAKDECTBackend{sitelDECTWorld: w, rejectOps: map[[2]byte]bool{{10, 0x11}: true, {10, 0x13}: true}}
	state := dectTestState(w)
	if err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error {
		w.saved = &state
		return nil
	}, nil); err != nil {
		t.Fatalf("Engage 65 install with child 0x11/0x13 NAK failed: %v", err)
	}
	if w.base.version != w.archive.Manifest.Version || w.head.version != w.archive.Manifest.Version {
		t.Fatalf("versions did not update: base=%s head=%s want=%s", w.base.version, w.head.version, w.archive.Manifest.Version)
	}

	// 2. Base already in bootloader mode (PID == BootPID) flashes cleanly without prior recovery state.
	wBoot := makeSitelDECTWorld(profile)
	wBoot.base.pid = 0x1123
	bootDevice := wBoot.base.device()
	bootDevice.ProductID = profile.BootPID
	bootState := dectTestState(wBoot)
	bootState.Phase = ""
	if err := runSitelDECTInstall(context.Background(), wBoot, bootDevice, wBoot.archive, &bootState, func() error {
		wBoot.saved = &bootState
		return nil
	}, nil); err != nil {
		t.Fatalf("direct bootloader-mode DECT install failed: %v", err)
	}
	if wBoot.entries != 0 {
		t.Fatalf("direct bootloader-mode install should not send runtime enter command, got %d", wBoot.entries)
	}
	if wBoot.base.version != wBoot.archive.Manifest.Version || wBoot.head.version != wBoot.archive.Manifest.Version {
		t.Fatalf("direct bootloader-mode versions did not update: base=%s head=%s", wBoot.base.version, wBoot.head.version)
	}
}

type childNAKDECTBackend struct {
	*sitelDECTWorld
	rejectOps map[[2]byte]bool
	// clearRejectsAfterFlash simulates upgraded firmware starting to answer
	// previously NAK'd child identity/region ops after flashing completes.
	clearRejectsAfterFlash bool
}

func (b *childNAKDECTBackend) runtime(ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
	rejects := b.rejectOps
	if b.clearRejectsAfterFlash && b.head.version == archive.Manifest.Version {
		rejects = nil
	}
	return (&sitelRuntime{io: &genericDECTManagementPeer{world: b.sitelDECTWorld, rejectOps: rejects}}).identifyDECT(ctx, device, archive)
}

func TestSitelDECTDirectBootRecoverySaveLoadRetryAndEngage75Preservation(t *testing.T) {
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(false) })

	// 1. Engage 65 direct-bootloader install interrupted during flashing saves a
	// reloadable recovery record, resumes cleanly after loadFirmwareRecoveryState,
	// and completes.
	profile := sitelDECTProfiles[1] // Engage 65
	w := makeSitelDECTWorld(profile)
	w.base.pid = 0x1123
	w.base.failWrite = 2
	bootDevice := w.base.device()
	bootDevice.ProductID = profile.BootPID
	state := dectTestState(w)
	save := func() error {
		copyState := state
		w.saved = &copyState
		return saveFirmwareRecoveryState(state)
	}

	if err := runSitelDECTInstall(context.Background(), w, bootDevice, w.archive, &state, save, nil); err == nil {
		t.Fatal("expected interrupted direct-boot write to fail")
	}
	reloaded, err := loadFirmwareRecoveryState()
	if err != nil {
		t.Fatalf("loadFirmwareRecoveryState rejected interrupted direct-boot DECT record: %v", err)
	}
	if reloaded.RuntimePID != 0 || reloaded.BootPID != profile.BootPID || reloaded.Phase != "flashing" {
		t.Fatalf("unexpected reloaded direct-boot state: %+v", reloaded)
	}
	// Corrupting direct-boot state with partial identity hash or entering-bootloader phase must fail.
	badPartial := reloaded
	badPartial.TargetIdentitySHA256 = strings.Repeat("b", 64)
	if err := validSitelDECTRecovery(badPartial); err == nil {
		t.Fatal("direct-boot recovery accepted partial TargetIdentitySHA256")
	}
	badPhase := reloaded
	badPhase.Phase = "entering-bootloader"
	if err := validSitelDECTRecovery(badPhase); err == nil {
		t.Fatal("direct-boot recovery accepted entering-bootloader phase")
	}
	// Retry from reloaded state succeeds.
	w.base.failWrite = 0
	state = reloaded
	if err := runSitelDECTInstall(context.Background(), w, bootDevice, w.archive, &state, save, nil); err != nil {
		t.Fatalf("direct-boot DECT retry after loadFirmwareRecoveryState failed: %v", err)
	}
	if state.RuntimePID != 0x1123 || state.TargetIdentitySHA256 == "" || state.SitelDECT.HeadsetIdentitySHA256 == "" {
		t.Fatalf("post-restart bind did not populate runtime identity: %+v", state)
	}

	// 2. Engage 75 direct-boot post-restart bind preserves RadioRevision,
	// SettingsVerified, and booting-runtime Phase.
	e75 := newEngage75World(syntheticEngage75Archive(), 0x35)
	e75Boot := e75.base.device()
	e75Boot.ProductID = engage75Profile.BootPID
	e75State := dectTestState(e75.sitelDECTWorld)
	e75Save := func() error {
		copyState := e75State
		e75.saved = &copyState
		return saveFirmwareRecoveryState(e75State)
	}
	if err := runSitelDECTInstall(context.Background(), e75, e75Boot, e75.archive, &e75State, e75Save, nil); err != nil {
		t.Fatalf("Engage 75 direct-boot install failed: %v", err)
	}
	if e75State.SitelDECT == nil || byte(e75State.SitelDECT.RadioRevision) != 0x35 || !e75State.SitelDECT.SettingsVerified || e75State.Phase != "booting-runtime" {
		t.Fatalf("Engage 75 direct-boot post-restart bind lost radio/phase fields: phase=%q dect=%+v", e75State.Phase, e75State.SitelDECT)
	}

	// 3. Wait failure during direct-boot does not print USB 0x0000.
	wFailWait := makeSitelDECTWorld(profile)
	wFailWait.base.pid = 0x1123
	waitBootDevice := wFailWait.base.device()
	waitBootDevice.ProductID = profile.BootPID
	waitFailState := dectTestState(wFailWait)
	failBackend := &waitFailDECTBackend{sitelDECTWorld: wFailWait}
	err = runSitelDECTInstall(context.Background(), failBackend, waitBootDevice, wFailWait.archive, &waitFailState, func() error {
		copyState := waitFailState
		wFailWait.saved = &copyState
		return nil
	}, nil)
	if err == nil || strings.Contains(err.Error(), "0x0000") {
		t.Fatalf("expected direct-boot wait failure without 0x0000, got: %v", err)
	}
}

type waitFailDECTBackend struct {
	*sitelDECTWorld
}

func (b *waitFailDECTBackend) wait(ctx context.Context, device USBDevice, pid uint16) (USBDevice, error) {
	if pid == 0 {
		return USBDevice{}, errors.New("reconnect timed out")
	}
	return b.sitelDECTWorld.wait(ctx, device, pid)
}

func TestSitelDECTUpgradeWhenChildStartsAnsweringPreviouslyNAKdOps(t *testing.T) {
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(false) })

	profile := sitelDECTProfiles[1] // Engage 65
	w := makeSitelDECTWorld(profile)
	w.base.pid = 0x1123
	backend := &childNAKDECTBackend{
		sitelDECTWorld: w,
		rejectOps: map[[2]byte]bool{
			{10, 0x11}: true, // headset PID NAK pre-flash
			{10, 0x01}: true, // headset serial NAK pre-flash
			{10, 0x13}: true, // headset DFU PID NAK pre-flash
			{10, 0x22}: true, // headset region NAK pre-flash
		},
		clearRejectsAfterFlash: true, // post-flash upgraded firmware answers all ops!
	}
	state := dectTestState(w)
	if err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error {
		copyState := state
		w.saved = &copyState
		return nil
	}, nil); err != nil {
		t.Fatalf("upgrade where upgraded child starts answering previously NAK'd ops failed: %v", err)
	}

	// Verify observed pre-flash fields (e.g. Variant) still fail if contradicted post-flash.
	wBad := makeSitelDECTWorld(profile)
	wBad.base.pid = 0x1123
	device := wBad.base.device()
	badState := dectTestState(wBad)
	preID := sitelDECTIdentity{
		Base:       sitelIdentity{Address: 1, PID: 0x1123, BootPID: 0x1119, Port: device.SysPath, Serial: "base-1", Variant: "0172", Version: "3.4.1"},
		Headset:    sitelIdentity{Address: 10, PID: 0, BootPID: 0, Port: device.SysPath, Serial: "head-1", Variant: "0372", Version: "3.4.1"},
		BaseRegion: 1,
	}
	if err := bindSitelDECTRecovery(&badState, preID, device, wBad.archive); err != nil {
		t.Fatalf("initial bind failed: %v", err)
	}
	// Newly exposed expected headset PID (0x1116) and region (1) must match.
	postGood := preID
	postGood.Headset.PID = 0x1116
	postGood.Headset.BootPID = 0x1116
	postGood.HeadsetRegion = 1
	if err := bindSitelDECTRecovery(&badState, postGood, device, wBad.archive); err != nil {
		t.Fatalf("post-flash bind with newly exposed expected PID/region failed: %v", err)
	}
	// Contradicting observed serial must fail.
	postBadSerial := postGood
	postBadSerial.Headset.Serial = "swapped-head"
	if err := bindSitelDECTRecovery(&badState, postBadSerial, device, wBad.archive); err == nil {
		t.Fatal("post-flash bind accepted changed pre-observed headset serial")
	}
	// Newly exposed bogus headset PID must fail.
	postBadPID := postGood
	postBadPID.Headset.PID = 0x9999
	if err := bindSitelDECTRecovery(&badState, postBadPID, device, wBad.archive); err == nil {
		t.Fatal("post-flash bind accepted bogus newly exposed headset PID")
	}
}

func TestSitelSPISharesRollingFWUSequenceAndWraps255To1(t *testing.T) {
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	conn, err := w.boot(context.Background(), w.base.device())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	// Position counter at 254 to exercise 255 -> 1 wraparound across both
	// sitelRequester and sitelSPI on the same sitelLink.
	conn.Root.link.fwuSequence = 253
	wire := conn.Root.link.io.(*sitelBootPeer)
	orig := wire.onPacket
	var seqs []byte
	wire.onPacket = func(packet []byte) ([]byte, error) {
		seqs = append(seqs, packet[2])
		return orig(packet)
	}

	spi, err := newSitelSPI(conn.Root, 23, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.peer(1).request(context.Background(), 0, nil); err != nil {
		t.Fatalf("peer(1) #1 failed: %v", err)
	}
	if _, err := spi.read(context.Background(), 0xfe81, 1, false); err != nil {
		t.Fatalf("spi.read #1 failed: %v", err)
	}
	if _, err := conn.peer(3).request(context.Background(), 0, nil); err != nil {
		t.Fatalf("peer(3) #2 failed: %v", err)
	}
	if _, err := spi.read(context.Background(), 0xfe81, 1, false); err != nil {
		t.Fatalf("spi.read #2 failed: %v", err)
	}
	want := []byte{254, 255, 1, 2}
	if !bytes.Equal(seqs, want) {
		t.Fatalf("interleaved FWU+SPI sequences = %v, want %v", seqs, want)
	}
}

func TestSitelHIDTruncatedOp1GetAreaInfoAndLinkDelivery(t *testing.T) {
	layout := sitelHIDLayout{ReportID: 5, ReportBytes: 64, MaxMessage: 2048}
	// Build a valid op=1 GetAreaInfo GNP reply from headset (src 0x0a -> dst 0x00, seq 0).
	areaData := make([]byte, 17+2+5)
	binary.LittleEndian.PutUint32(areaData[0:4], 0x10000)
	binary.LittleEndian.PutUint32(areaData[4:8], 0x20000)
	areaData[15] = 2 // extra name/meta len
	areaData[16] = 5 // version len
	copy(areaData[17+2:], []byte("5.20\x00"))
	gnpArea := append([]byte{0x00, 0x0a, 0x00, 0xc0 | byte(6+len(areaData)), 15, 1}, areaData...)

	// Put gnpArea into a 0x400-declared truncated 0x30 start frame (padded with zeros to 64 bytes).
	frame1 := make([]byte, 64)
	frame1[0] = layout.ReportID
	frame1[1] = 0x30 // fragSeq=0
	binary.LittleEndian.PutUint16(frame1[2:4], 0x0400)
	frame1[4] = 0x00 // msgSeq=0
	copy(frame1[5:], gnpArea)

	// Follow with a multi-fragment 0x30 + 0x40 message (70 bytes payload).
	multiPayload := bytes.Repeat([]byte{0x5a}, 70)
	frame2 := make([]byte, 64)
	frame2[0] = layout.ReportID
	frame2[1] = 0x31 // fragSeq=1
	binary.LittleEndian.PutUint16(frame2[2:4], uint16(len(multiPayload)))
	frame2[4] = 0x01 // msgSeq=1
	copy(frame2[5:], multiPayload[:59])

	frame3 := make([]byte, 64)
	frame3[0] = layout.ReportID
	frame3[1] = 0x42 // continuation, fragSeq=2
	copy(frame3[2:], multiPayload[59:])

	// Follow with a single-frame 0x30 message.
	singlePayload := []byte{0x00, 0x01, 0x03, 0xc6, 0x0f, 0x00}
	frame4 := make([]byte, 64)
	frame4[0] = layout.ReportID
	frame4[1] = 0x33 // fragSeq=3
	binary.LittleEndian.PutUint16(frame4[2:4], uint16(len(singlePayload)))
	frame4[4] = 0x02 // msgSeq=2
	copy(frame4[5:], singlePayload)

	var written [][]byte
	io := &scriptedSitelIO{
		reads: [][]byte{frame1, frame2, frame3, frame4},
		onWrite: func(raw []byte) {
			written = append(written, append([]byte(nil), raw...))
		},
	}
	link := &sitelLink{
		io:      io,
		in:      layout,
		out:     layout,
		rx:      sitelHIDAssembler{layout: layout},
		ready:   true,
		timeout: time.Second,
	}

	got1, err := link.receive(context.Background())
	if err != nil {
		t.Fatalf("receive truncated op=1 failed: %v", err)
	}
	if !bytes.Equal(got1, gnpArea) {
		t.Fatalf("truncated op=1 payload mismatch: len=%d want=%d", len(got1), len(gnpArea))
	}
	area, err := decodeSitelArea(got1[6:])
	if err != nil || area.Address != 0x10000 || area.Size != 0x20000 || area.Version != "5.20" {
		t.Fatalf("decodeSitelArea on truncated op=1 failed: area=%+v err=%v", area, err)
	}
	got2, err := link.receive(context.Background())
	if err != nil || !bytes.Equal(got2, multiPayload) {
		t.Fatalf("receive following multi-fragment failed: len=%d err=%v", len(got2), err)
	}
	got3, err := link.receive(context.Background())
	if err != nil || !bytes.Equal(got3, singlePayload) {
		t.Fatalf("receive following single-fragment failed: got=%x err=%v", got3, err)
	}
	// Verify all three HP ACKs (for msgSeq 0, 1, 2) were sent and rxMessage advanced to 3.
	if link.rxMessage != 3 || len(written) != 3 {
		t.Fatalf("rxMessage=%d acks=%d, want 3 and 3", link.rxMessage, len(written))
	}
	for i, ack := range written {
		if ack[1]>>4 != 5 || ack[2] != byte(i) {
			t.Fatalf("ack[%d] = kind %d seq %d, want kind 5 seq %d", i, ack[1]>>4, ack[2], i)
		}
	}
}

type scriptedSitelIO struct {
	reads   [][]byte
	onWrite func([]byte)
}

func (s *scriptedSitelIO) Read(context.Context) ([]byte, error) {
	if len(s.reads) == 0 {
		return nil, context.DeadlineExceeded
	}
	next := s.reads[0]
	s.reads = s.reads[1:]
	return next, nil
}

func (s *scriptedSitelIO) Write(_ context.Context, raw []byte) error {
	if s.onWrite != nil {
		s.onWrite(raw)
	}
	return nil
}

func TestCheckSitelBootAccessAcceptsDECTBootPIDs(t *testing.T) {
	dectBootPIDs := []uint16{0x1111, 0x1119, 0x1125, 0x1020, 0x1015}
	for _, pid := range dectBootPIDs {
		opened := false
		err := checkSitelBootAccessWith(pid, func() ([]USBDevice, error) {
			return []USBDevice{{VendorID: JabraVendorID, ProductID: pid, SysPath: "/sys/bus/usb/devices/1-1"}}, nil
		}, func(device USBDevice) error {
			if device.ProductID != pid {
				t.Fatalf("opened wrong pid 0x%04x", device.ProductID)
			}
			opened = true
			return nil
		})
		if err != nil || !opened {
			t.Fatalf("checkSitelBootAccessWith(0x%04x) failed: err=%v opened=%v", pid, err, opened)
		}
	}
	// Reject runtime / unknown PIDs.
	if err := checkSitelBootAccessWith(0x1113, func() ([]USBDevice, error) { return nil, nil }, func(USBDevice) error { return nil }); err == nil {
		t.Fatal("checkSitelBootAccessWith accepted runtime PID 0x1113")
	}
}

func TestSitelRequesterRejectsNilLink(t *testing.T) {
	r := &sitelRequester{address: 1, timeout: time.Second}
	if _, err := r.request(context.Background(), 0, nil); err == nil {
		t.Fatal("sitelRequester with nil link did not return error")
	}
}

func TestNativeEngage75PreviewBackendImplementsInterface(t *testing.T) {
	var _ engage75PreviewBackend = nativeEngage75PreviewBackend{}
}

// baseSerialOverrideIO intercepts GNP query `0x01` on base address 1 so tests
// can exercise the `identifyDECT` serial fallback with realistic serial values.
type baseSerialOverrideIO struct {
	inner      csrStageIO
	baseSerial string
	onQuery    func()
	queued     [][]byte
}

func (p *baseSerialOverrideIO) Write(ctx context.Context, packet []byte) error {
	if len(packet) >= 7 && packet[0] == 5 && packet[1] == 1 && packet[4] == 0x46 && packet[5] == 2 && packet[6] == 1 {
		if p.onQuery != nil {
			p.onQuery()
		}
		data := append([]byte{byte(len(p.baseSerial))}, []byte(p.baseSerial)...)
		reply := append([]byte{5, 0, 1, packet[3], 0xc0 | byte(6+len(data)), 2, 1}, data...)
		p.queued = append(p.queued, reply)
		return nil
	}
	return p.inner.Write(ctx, packet)
}

func (p *baseSerialOverrideIO) Read(ctx context.Context) ([]byte, error) {
	if len(p.queued) > 0 {
		next := p.queued[0]
		p.queued = p.queued[1:]
		return next, nil
	}
	return p.inner.Read(ctx)
}

type serialFallbackDECTBackend struct {
	*sitelDECTWorld
	gnpBaseSerial       string
	postWaitSerial      string
	postWaitSerialSet   bool
	baseGNPSerialCounts []int
}

func (b *serialFallbackDECTBackend) runtime(ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
	count := 0
	peer := &baseSerialOverrideIO{
		inner:      &genericDECTManagementPeer{world: b.sitelDECTWorld},
		baseSerial: b.gnpBaseSerial,
		onQuery:    func() { count++ },
	}
	id, err := (&sitelRuntime{io: peer}).identifyDECT(ctx, device, archive)
	b.baseGNPSerialCounts = append(b.baseGNPSerialCounts, count)
	return id, err
}

func (b *serialFallbackDECTBackend) wait(ctx context.Context, previous USBDevice, pid uint16) (USBDevice, error) {
	dev, err := b.sitelDECTWorld.wait(ctx, previous, pid)
	if err != nil {
		return dev, err
	}
	if b.postWaitSerialSet && b.archive.Profile.runtime(dev.ProductID) {
		dev.Serial = b.postWaitSerial
	}
	return dev, nil
}

func TestSitelDECTEmptyUSBSerialFallbackAndMismatch(t *testing.T) {
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(false) })

	profile := sitelDECTProfiles[1] // Engage 65 / 65 SE

	t.Run("empty post restart USB serial succeeds with matching GNP base identity", func(t *testing.T) {
		w := makeSitelDECTWorld(profile)
		w.base.pid = 0x1123
		backend := &serialFallbackDECTBackend{
			sitelDECTWorld:    w,
			gnpBaseSerial:     "fixture-usb",
			postWaitSerial:    "",
			postWaitSerialSet: true,
		}
		state := dectTestState(w)
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error {
			copyState := state
			if state.SitelDECT != nil {
				copyDECT := *state.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			w.saved = &copyState
			return nil
		}, nil)
		if err != nil {
			t.Fatalf("install failed with empty post restart USB serial and matching GNP serial: %v", err)
		}
		if len(backend.baseGNPSerialCounts) != 2 || backend.baseGNPSerialCounts[0] != 0 || backend.baseGNPSerialCounts[1] != 1 {
			t.Fatalf("base GNP query 0x01 counts = %v, want [0 1]", backend.baseGNPSerialCounts)
		}
		if w.base.version != w.archive.Manifest.Version || w.head.version != w.archive.Manifest.Version {
			t.Fatalf("versions did not update: base=%s head=%s want=%s", w.base.version, w.head.version, w.archive.Manifest.Version)
		}
	})

	t.Run("empty post restart USB serial with empty GNP serial fails closed", func(t *testing.T) {
		w := makeSitelDECTWorld(profile)
		w.base.pid = 0x1123
		backend := &serialFallbackDECTBackend{
			sitelDECTWorld:    w,
			gnpBaseSerial:     "",
			postWaitSerial:    "",
			postWaitSerialSet: true,
		}
		state := dectTestState(w)
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error {
			copyState := state
			if state.SitelDECT != nil {
				copyDECT := *state.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			w.saved = &copyState
			return nil
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "component has no readable serial") {
			t.Fatalf("empty post restart USB and GNP serial error = %v, want no readable serial failure", err)
		}
	})

	t.Run("changed non empty post restart USB serial succeeds on verified Engage 65 upgrade", func(t *testing.T) {
		t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
		w := makeSitelDECTWorld(profile)
		w.base.pid = 0x1123
		w.base.version = "3.4.1"
		w.head.version = "3.4.1"
		backend := &serialFallbackDECTBackend{
			sitelDECTWorld:    w,
			gnpBaseSerial:     "upgraded-5193-usb",
			postWaitSerial:    "upgraded-5193-usb",
			postWaitSerialSet: true,
		}
		state := dectTestState(w)
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error {
			copyState := state
			if state.SitelDECT != nil {
				copyDECT := *state.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			w.saved = &copyState
			return saveFirmwareRecoveryState(copyState)
		}, nil)
		if err != nil {
			t.Fatalf("Engage 65 upgrade with changed non empty post restart USB serial failed: %v", err)
		}
		if err := clearFirmwareRecoveryState(); err != nil {
			t.Fatalf("clearFirmwareRecoveryState failed: %v", err)
		}
		if _, err := loadFirmwareRecoveryState(); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("recovery state still present after completion: %v", err)
		}
		if w.base.version != "5.19.3" || w.head.version != "5.19.3" {
			t.Fatalf("versions did not update: base=%s head=%s want=5.19.3", w.base.version, w.head.version)
		}
		if state.SitelDECT == nil || state.SitelDECT.BaseIdentityWithoutSerialSHA256 == "" {
			t.Fatalf("BaseIdentityWithoutSerialSHA256 was not recorded: %+v", state.SitelDECT)
		}
	})

	t.Run("bindSitelDECTRecovery serial checks", func(t *testing.T) {
		w := makeSitelDECTWorld(profile)
		w.base.pid = 0x1123
		device := w.base.device()
		state := dectTestState(w)
		id := sitelDECTIdentity{
			Base:          sitelIdentity{Address: 1, PID: 0x1123, BootPID: 0x1119, Port: device.SysPath, Serial: device.Serial, Variant: "0172", Version: "3.4.1"},
			Headset:       sitelIdentity{Address: 10, PID: 0x1116, BootPID: 0x1116, Port: device.SysPath, Serial: "head-1", Variant: "0372", Version: "3.4.1"},
			BaseRegion:    1,
			HeadsetRegion: 1,
		}
		if err := bindSitelDECTRecovery(&state, id, device, w.archive); err != nil {
			t.Fatalf("initial bind failed: %v", err)
		}

		// Empty USB serial with matching GNP base serial succeeds.
		emptyUSB := device
		emptyUSB.Serial = ""
		if err := bindSitelDECTRecovery(&state, id, emptyUSB, w.archive); err != nil {
			t.Fatalf("empty USB serial with matching base serial failed: %v", err)
		}

		// Empty USB serial with empty base serial fails closed.
		emptyBoth := id
		emptyBoth.Base.Serial = ""
		if err := bindSitelDECTRecovery(&state, emptyBoth, emptyUSB, w.archive); err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") || history.Classify(err) != "identity-changed" {
			t.Fatalf("empty USB and base serial = %v (code %q), want identity-changed", err, history.Classify(err))
		}

		// Empty USB serial with mismatched base serial fails closed before completion.
		wrongBase := id
		wrongBase.Base.Serial = "other-base"
		if err := bindSitelDECTRecovery(&state, wrongBase, emptyUSB, w.archive); err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") || history.Classify(err) != "identity-changed" {
			t.Fatalf("empty USB with mismatched base serial = %v (code %q), want identity-changed", err, history.Classify(err))
		}

		// Mismatched non empty USB serial fails closed before completion even when base serial matches.
		wrongUSB := device
		wrongUSB.Serial = "other-usb"
		if err := bindSitelDECTRecovery(&state, id, wrongUSB, w.archive); err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") || history.Classify(err) != "identity-changed" {
			t.Fatalf("mismatched non empty USB serial = %v (code %q), want identity-changed", err, history.Classify(err))
		}

		// Verified `booting-runtime` completion accepts a changed non empty USB
		// serial when port, PID, base variant, docked headset, and versions match.
		completedState := state
		completedDECT := *state.SitelDECT
		completedState.SitelDECT = &completedDECT
		completedState.Phase = "booting-runtime"
		upgradedUSB := device
		upgradedUSB.Serial = "upgraded-5193-usb"
		upgradedID := id
		upgradedID.Base.Serial = upgradedUSB.Serial
		upgradedID.Base.Version = "5.19.3"
		upgradedID.Headset.Version = "5.19.3"
		upgradedID.BaseTunes = "5.17.1"
		upgradedID.HeadsetTunes = "5.17.1"
		if err := bindSitelDECTRecovery(&completedState, upgradedID, upgradedUSB, w.archive); err != nil {
			t.Fatalf("verified booting-runtime bind with changed USB serial failed: %v", err)
		}

		// Verified `booting-runtime` with both USB and base serial empty still fails closed.
		emptyUpgraded := upgradedID
		emptyUpgraded.Base.Serial = ""
		if err := bindSitelDECTRecovery(&completedState, emptyUpgraded, emptyUSB, w.archive); err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") || history.Classify(err) != "identity-changed" {
			t.Fatalf("verified booting-runtime with empty USB and base serial = %v (code %q), want identity-changed", err, history.Classify(err))
		}

		// Verified `booting-runtime` with changed base variant fails closed.
		wrongVariant := upgradedID
		wrongVariant.Base.Variant = "9999"
		if err := bindSitelDECTRecovery(&completedState, wrongVariant, upgradedUSB, w.archive); err == nil || history.Classify(err) != "identity-changed" {
			t.Fatalf("verified booting-runtime with changed base variant = %v (code %q), want identity-changed", err, history.Classify(err))
		}
	})

	t.Run("runtime recovery with empty USB serial matches GNP or fails closed before erase", func(t *testing.T) {
		w := makeSitelDECTWorld(profile)
		w.base.pid = 0x1123
		w.base.failWrite = 2
		backend := &serialFallbackDECTBackend{
			sitelDECTWorld: w,
			gnpBaseSerial:  "fixture-usb",
		}
		state := dectTestState(w)
		save := func() error {
			copyState := state
			if state.SitelDECT != nil {
				copyDECT := *state.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			w.saved = &copyState
			return nil
		}
		if err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, save, nil); err == nil {
			t.Fatal("expected interrupted write to fail")
		}
		// Base reboots back to runtime mode with an empty USB sysfs serial.
		w.base.bootMode = false
		w.base.failWrite = 0
		runtimeEmpty := w.base.device()
		runtimeEmpty.Serial = ""

		// Mismatched GNP serial fails closed with zero new erases.
		erasesBefore := w.base.erases + w.head.erases
		backend.gnpBaseSerial = "swapped-gnp-base"
		err := runSitelDECTInstall(context.Background(), backend, runtimeEmpty, w.archive, &state, save, nil)
		if err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") || history.Classify(err) != "identity-changed" {
			t.Fatalf("runtime recovery with mismatched GNP serial = %v (code %q), want identity-changed", err, history.Classify(err))
		}
		if w.base.erases+w.head.erases != erasesBefore {
			t.Fatalf("mismatched GNP serial reached erase: before=%d after=%d", erasesBefore, w.base.erases+w.head.erases)
		}

		// Matching GNP serial completes runtime recovery cleanly.
		backend.gnpBaseSerial = "fixture-usb"
		if err := runSitelDECTInstall(context.Background(), backend, runtimeEmpty, w.archive, &state, save, nil); err != nil {
			t.Fatalf("runtime recovery with empty USB serial and matching GNP serial failed: %v", err)
		}
		if w.base.version != w.archive.Manifest.Version || w.head.version != w.archive.Manifest.Version {
			t.Fatalf("runtime recovery versions base=%s head=%s, want %s", w.base.version, w.head.version, w.archive.Manifest.Version)
		}
	})
}

type identityMutatingDECTBackend struct {
	*sitelDECTWorld
	mutate func(*sitelDECTIdentity)
}

func (b *identityMutatingDECTBackend) runtime(ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
	id, err := b.sitelDECTWorld.runtime(ctx, device, archive)
	if err == nil && b.mutate != nil {
		b.mutate(&id)
	}
	return id, err
}

func TestSitelDECTPostRestartUSBSerialChangeAndGuards(t *testing.T) {
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(false) })

	profile := sitelDECTProfiles[1] // Engage 65 / 65 SE

	makeBoundState := func(t *testing.T, w *sitelDECTWorld, phase string, legacyRecord bool) firmwareRecoveryState {
		t.Helper()
		dev := w.base.device()
		dev.Serial = "old-341-serial"
		id, err := w.runtime(context.Background(), dev, w.archive)
		if err != nil {
			t.Fatalf("initial runtime read failed: %v", err)
		}
		id.Base.Serial = dev.Serial
		state := dectTestState(w)
		if err := bindSitelDECTRecovery(&state, id, dev, w.archive); err != nil {
			t.Fatalf("initial bindSitelDECTRecovery failed: %v", err)
		}
		state.Phase = phase
		if legacyRecord {
			state.SitelDECT.BaseIdentityWithoutSerialSHA256 = ""
		}
		return state
	}

	t.Run("resume legacy booting-runtime recovery file on 5.19.3 with changed USB serial succeeds and clears recovery", func(t *testing.T) {
		t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
		w := makeSitelDECTWorld(profile)
		w.base.pid = 0x1123
		w.base.version = "3.4.1"
		w.head.version = "3.4.1"

		legacyState := makeBoundState(t, w, "booting-runtime", true)
		if err := saveFirmwareRecoveryState(legacyState); err != nil {
			t.Fatalf("saveFirmwareRecoveryState failed: %v", err)
		}
		reloaded, err := loadFirmwareRecoveryState()
		if err != nil {
			t.Fatalf("loadFirmwareRecoveryState rejected legacy booting-runtime record: %v", err)
		}
		if reloaded.SitelDECT == nil || reloaded.SitelDECT.BaseIdentityWithoutSerialSHA256 != "" {
			t.Fatalf("unexpected BaseIdentityWithoutSerialSHA256 on legacy record: %+v", reloaded.SitelDECT)
		}

		// Base and headset now run `5.19.3` with a new non empty USB serial.
		w.base.version = "5.19.3"
		w.head.version = "5.19.3"
		upgradedDev := w.base.device()
		upgradedDev.Serial = "new-5193-serial"
		backend := &identityMutatingDECTBackend{
			sitelDECTWorld: w,
			mutate: func(id *sitelDECTIdentity) {
				id.Base.Serial = upgradedDev.Serial
			},
		}
		if err := runSitelDECTInstall(context.Background(), backend, upgradedDev, w.archive, &reloaded, func() error {
			return saveFirmwareRecoveryState(reloaded)
		}, nil); err != nil {
			t.Fatalf("resuming legacy booting-runtime record with changed USB serial failed: %v", err)
		}
		if w.entries != 0 || w.base.erases != 0 || w.head.erases != 0 {
			t.Fatalf("completed recovery touched hardware: entries=%d baseErases=%d headErases=%d", w.entries, w.base.erases, w.head.erases)
		}
		if err := clearFirmwareRecoveryState(); err != nil {
			t.Fatalf("clearFirmwareRecoveryState failed: %v", err)
		}
		if _, err := loadFirmwareRecoveryState(); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("legacy recovery file was not removed: %v", err)
		}
	})

	t.Run("booting-runtime changed USB serial fails closed on swapped headset, base variant, runtime PID, or old version", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			legacyRecord bool
			setup        func(w *sitelDECTWorld, dev *USBDevice) func(*sitelDECTIdentity)
		}{
			{
				name: "swapped-docked-headset",
				setup: func(w *sitelDECTWorld, dev *USBDevice) func(*sitelDECTIdentity) {
					w.base.version = "5.19.3"
					w.head.version = "5.19.3"
					w.headSerial = "swapped-headset"
					return func(id *sitelDECTIdentity) { id.Base.Serial = dev.Serial }
				},
			},
			{
				name: "swapped-base-variant",
				setup: func(w *sitelDECTWorld, dev *USBDevice) func(*sitelDECTIdentity) {
					w.base.version = "5.19.3"
					w.head.version = "5.19.3"
					return func(id *sitelDECTIdentity) {
						id.Base.Serial = dev.Serial
						id.Base.Variant = "9999"
					}
				},
			},
			{
				name:         "swapped-runtime-pid-legacy-record",
				legacyRecord: true,
				setup: func(w *sitelDECTWorld, dev *USBDevice) func(*sitelDECTIdentity) {
					w.base.pid = 0x1120
					w.base.version = "5.19.3"
					w.head.version = "5.19.3"
					dev.ProductID = 0x1120
					return func(id *sitelDECTIdentity) {
						id.Base.PID = 0x1120
						id.Base.Serial = dev.Serial
					}
				},
			},
			{
				name: "old-version-not-updated",
				setup: func(w *sitelDECTWorld, dev *USBDevice) func(*sitelDECTIdentity) {
					w.base.version = "3.4.1"
					w.head.version = "3.4.1"
					return func(id *sitelDECTIdentity) { id.Base.Serial = dev.Serial }
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := makeSitelDECTWorld(profile)
				w.base.pid = 0x1123
				w.base.version = "3.4.1"
				w.head.version = "3.4.1"
				state := makeBoundState(t, w, "booting-runtime", tc.legacyRecord)

				dev := w.base.device()
				dev.Serial = "new-5193-serial"
				mutate := tc.setup(w, &dev)
				backend := &identityMutatingDECTBackend{sitelDECTWorld: w, mutate: mutate}

				err := runSitelDECTInstall(context.Background(), backend, dev, w.archive, &state, func() error { return nil }, nil)
				if err == nil || history.Classify(err) != "identity-changed" {
					t.Fatalf("%s error = %v (code %q), want identity-changed", tc.name, err, history.Classify(err))
				}
				if w.entries != 0 || w.base.erases != 0 || w.head.erases != 0 {
					t.Fatalf("%s touched hardware: entries=%d baseErases=%d headErases=%d", tc.name, w.entries, w.base.erases, w.head.erases)
				}
			})
		}
	})

	t.Run("pre flash recovery phases with changed USB serial fail closed with zero erases", func(t *testing.T) {
		for _, phase := range []string{"entering-bootloader", "flashing"} {
			t.Run(phase, func(t *testing.T) {
				w := makeSitelDECTWorld(profile)
				w.base.pid = 0x1123
				w.base.version = "5.19.3"
				w.head.version = "5.19.3"
				state := makeBoundState(t, w, phase, false)

				dev := w.base.device()
				dev.Serial = "new-5193-serial"
				backend := &identityMutatingDECTBackend{
					sitelDECTWorld: w,
					mutate:         func(id *sitelDECTIdentity) { id.Base.Serial = dev.Serial },
				}
				err := runSitelDECTInstall(context.Background(), backend, dev, w.archive, &state, func() error { return nil }, nil)
				if err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") || history.Classify(err) != "identity-changed" {
					t.Fatalf("phase %s changed USB serial error = %v (code %q), want identity-changed", phase, err, history.Classify(err))
				}
				if w.entries != 0 || w.base.erases != 0 || w.head.erases != 0 {
					t.Fatalf("phase %s touched hardware: entries=%d baseErases=%d headErases=%d", phase, w.entries, w.base.erases, w.head.erases)
				}
			})
		}
	})

	t.Run("validSitelDECTRecovery validates BaseIdentityWithoutSerialSHA256", func(t *testing.T) {
		w := makeSitelDECTWorld(profile)
		w.base.pid = 0x1123
		validState := makeBoundState(t, w, "booting-runtime", false)
		if err := validSitelDECTRecovery(validState); err != nil {
			t.Fatalf("valid state with BaseIdentityWithoutSerialSHA256 failed: %v", err)
		}

		// Malformed digest in runtime bound recovery must fail.
		badDigest := validState
		badDECT := *validState.SitelDECT
		badDECT.BaseIdentityWithoutSerialSHA256 = "not-a-sha256"
		badDigest.SitelDECT = &badDECT
		if err := validSitelDECTRecovery(badDigest); err == nil {
			t.Fatal("validSitelDECTRecovery accepted malformed BaseIdentityWithoutSerialSHA256")
		}

		// Direct bootloader mode must reject non empty BaseIdentityWithoutSerialSHA256.
		directBoot := dectTestState(w)
		directBoot.Protocol = 4
		directBoot.BootPID = profile.BootPID
		directBoot.USBPort = "1-1"
		directBoot.Phase = "flashing"
		directBoot.SitelDECT = &sitelDECTRecovery{
			BaseIdentityWithoutSerialSHA256: strings.Repeat("c", 64),
			HeadsetImagePID:                 profile.HeadsetImagePID,
		}
		if err := validSitelDECTRecovery(directBoot); err == nil {
			t.Fatal("direct bootloader mode accepted partial BaseIdentityWithoutSerialSHA256")
		}
	})
}
