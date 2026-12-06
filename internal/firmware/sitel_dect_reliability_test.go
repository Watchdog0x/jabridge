package firmware

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEngage75CompatibilityDefaultRemainsDisabled(t *testing.T) {
	if Engage75Compatibility != "disabled" {
		t.Fatalf("Engage75Compatibility = %q, want disabled", Engage75Compatibility)
	}
}

type flakyChildBootIO struct {
	next            csrStageIO
	dropOp0         int
	seenOp5         int
	seenOp5Prepare  int
	seenOp0After5   int
	isBootingReturn func() bool
}

func (f *flakyChildBootIO) Write(ctx context.Context, frame []byte) error {
	// Observe outgoing FWU packets embedded in HP start frames (kind 3).
	if len(frame) >= 11 && frame[1]>>4 == 3 {
		payload := frame[5:]
		if len(payload) >= 6 && payload[0] == 10 && payload[4] == 15 {
			switch payload[5] {
			case 5:
				f.seenOp5++
				if f.isBootingReturn == nil || !f.isBootingReturn() {
					f.seenOp5Prepare++
				}
			case 0:
				if f.seenOp5Prepare > 0 {
					f.seenOp0After5++
					if f.dropOp0 > 0 {
						f.dropOp0--
						// Base ACKs the HP frame so l.send succeeds, while the rebooting
						// child emits no FWU reply until a subsequent op=0 poll.
						if peer, ok := f.next.(*sitelBootPeer); ok {
							peer.nextHost = (frame[1] + 1) & 15
							peer.haveLast = true
							peer.lastMessage = frame[4]
							peer.control(5, frame[4])
							return nil
						}
					}
				}
			}
		}
	}
	return f.next.Write(ctx, frame)
}

func (f *flakyChildBootIO) Read(ctx context.Context) ([]byte, error) {
	return f.next.Read(ctx)
}

type sleepRecordingDECTBackend struct {
	*sitelDECTWorld
	sleeps []time.Duration
	flaky  *flakyChildBootIO
	dropN  int
}

func (b *sleepRecordingDECTBackend) sleep(ctx context.Context, d time.Duration) error {
	b.sleeps = append(b.sleeps, d)
	return ctx.Err()
}

func (b *sleepRecordingDECTBackend) boot(ctx context.Context, dev USBDevice) (*sitelDECTConnection, error) {
	conn, err := b.sitelDECTWorld.boot(ctx, dev)
	if err != nil {
		return nil, err
	}
	if b.dropN > 0 {
		b.flaky = &flakyChildBootIO{
			next:    conn.Root.link.io,
			dropOp0: b.dropN,
			isBootingReturn: func() bool {
				return b.saved != nil && b.saved.Phase == "booting-runtime"
			},
		}
		conn.Root.link.io = b.flaky
		b.dropN = 0
	}
	return conn, nil
}

func TestSitelDECTModeSwitchRetriesWithoutLinkPoisoning(t *testing.T) {
	oldSettle, oldPoll, oldGap := sitelDECTModeSwitchSettle, sitelDECTModeSwitchPollTimeout, sitelDECTModeSwitchPollGap
	sitelDECTModeSwitchSettle = 7 * time.Millisecond
	sitelDECTModeSwitchPollTimeout = 15 * time.Millisecond
	sitelDECTModeSwitchPollGap = 2 * time.Millisecond
	t.Cleanup(func() {
		sitelDECTModeSwitchSettle = oldSettle
		sitelDECTModeSwitchPollTimeout = oldPoll
		sitelDECTModeSwitchPollGap = oldGap
	})

	// Engage 65 profile (index 1 in sitelDECTProfiles).
	w := makeSitelDECTWorld(sitelDECTProfiles[1])
	w.head.applicationMode = true
	backend := &sleepRecordingDECTBackend{sitelDECTWorld: w, dropN: 2}
	state := dectTestState(w)

	previous := commandLineRiskAccepted.Swap(true)
	defer commandLineRiskAccepted.Store(previous)
	check := func() bool { return w.saved != nil && w.saved.Phase == "flashing" }
	w.base.checkpoint, w.head.checkpoint = check, check

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := runSitelDECTInstall(ctx, backend, w.base.device(), w.archive, &state, func() error {
		copyState := state
		w.saved = &copyState
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("mode-switch retry failed despite transient child reboot timeouts: %v", err)
	}
	if backend.flaky == nil {
		t.Fatal("flaky child IO was not installed")
	}
	if backend.flaky.seenOp5Prepare != 1 || backend.flaky.seenOp5 != 2 {
		t.Fatalf("mode-switch op 0x05 prepare=%d total=%d, want prepare=1 total=2 (1 prepare switch + 1 runtime boot)", backend.flaky.seenOp5Prepare, backend.flaky.seenOp5)
	}
	if backend.flaky.seenOp0After5 != 3 {
		t.Fatalf("post-switch op 0x00 polls = %d, want 3 (2 timeouts + 1 success)", backend.flaky.seenOp0After5)
	}
	if len(backend.sleeps) == 0 || backend.sleeps[0] != sitelDECTModeSwitchSettle {
		t.Fatalf("first sleep = %v, want settle delay %v", backend.sleeps, sitelDECTModeSwitchSettle)
	}
	if !slices.Equal(w.boots, []byte{10, 1}) {
		t.Fatalf("unexpected boot order: %v", w.boots)
	}
}

type scriptedReadIO struct {
	frames [][]byte
	err    error
}

func (s *scriptedReadIO) Write(context.Context, []byte) error { return nil }
func (s *scriptedReadIO) Read(ctx context.Context) ([]byte, error) {
	if len(s.frames) > 0 {
		frame := s.frames[0]
		s.frames = s.frames[1:]
		return frame, nil
	}
	if s.err != nil {
		return nil, s.err
	}
	return nil, ctx.Err()
}

func TestSitelLinkReadyPreservedOnlyOnIdleReadTimeout(t *testing.T) {
	layout := sitelHIDLayout{ReportID: 10, ReportBytes: 64, MaxMessage: 1024}
	// Case 1: clean idle read timeout before any fragment arrives -> ready stays true.
	idleLink := &sitelLink{
		io:    &scriptedReadIO{err: context.DeadlineExceeded},
		in:    layout,
		out:   layout,
		rx:    sitelHIDAssembler{layout: layout},
		ready: true,
	}
	if _, err := idleLink.receive(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want DeadlineExceeded", err)
	}
	if !idleLink.ready {
		t.Fatal("clean idle read timeout poisoned sitelLink.ready")
	}

	// Case 2: mid-message timeout (start fragment arrived, continuation timed out) -> ready MUST be false.
	frames, _, err := encodeSitelHID(layout, make([]byte, 100), 0, 0)
	if err != nil || len(frames) < 2 {
		t.Fatalf("failed to build multi-fragment frames: len=%d err=%v", len(frames), err)
	}
	partialLink := &sitelLink{
		io:    &scriptedReadIO{frames: [][]byte{frames[0]}, err: context.DeadlineExceeded},
		in:    layout,
		out:   layout,
		rx:    sitelHIDAssembler{layout: layout},
		ready: true,
	}
	if _, err := partialLink.receive(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want DeadlineExceeded", err)
	}
	if partialLink.ready {
		t.Fatal("mid-fragment timeout left sitelLink.ready=true")
	}

	// Case 3: cancellation and transport errors MUST still poison ready.
	for _, cause := range []error{context.Canceled, syscall.EIO} {
		link := &sitelLink{
			io:    &scriptedReadIO{err: cause},
			in:    layout,
			out:   layout,
			rx:    sitelHIDAssembler{layout: layout},
			ready: true,
		}
		if _, err := link.receive(context.Background()); !errors.Is(err, cause) {
			t.Fatalf("got %v, want %v", err, cause)
		}
		if link.ready {
			t.Fatalf("error %v left sitelLink.ready=true", cause)
		}
	}
}

type failingSitelPeer struct{ err error }

func (f failingSitelPeer) request(context.Context, byte, []byte) ([]byte, error) {
	return nil, f.err
}

func TestSitelDECTUpdaterWrapsStagePhaseAddressAndOpcodeErrors(t *testing.T) {
	// 1. sitel_flash.go request errors carry stage/target/opcode and preserve DeadlineExceeded.
	info := sitelDeviceInfo{ID: 0x0b0e1116, SectorSize: 256, WriteSize: 128}
	prepared := sitelPreparedImage{
		Target:   1,
		Area:     sitelArea{Address: 0x30000, Size: 512},
		Segments: []hexImageSegment{{Address: 0x30000, Data: []byte{1, 2, 3, 4}}},
	}
	for _, tc := range []struct {
		name string
		run  func() error
		want []string
	}{
		{
			name: "prepare-area",
			run: func() error {
				_, err := prepareSitelTargets(context.Background(), failingSitelPeer{err: context.DeadlineExceeded}, []sitelPlannedImage{{File: GnVFile{SitelHidTargetID: "1", GNPAddress: "10", Version: "5.19.3"}}}, info, 3, "10")
				return err
			},
			want: []string{"target 1", "address 10", "op 0x01"},
		},
		{
			name: "transfer-crc",
			run: func() error {
				return transferSitelImage(context.Background(), failingSitelPeer{err: context.DeadlineExceeded}, prepared, info, nil)
			},
			want: []string{"transfer target 1", "op 0x04"},
		},
		{
			name: "final-verify-crc",
			run: func() error {
				return verifySitelImage(context.Background(), failingSitelPeer{err: context.DeadlineExceeded}, prepared, info.SectorSize)
			},
			want: []string{"final verify target 1", "op 0x04"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("got %v, want wrapped DeadlineExceeded", err)
			}
			if err.Error() == context.DeadlineExceeded.Error() {
				t.Fatalf("bare context deadline exceeded returned: %v", err)
			}
			for _, sub := range tc.want {
				if !strings.Contains(err.Error(), sub) {
					t.Fatalf("error %q missing %q", err.Error(), sub)
				}
			}
		})
	}

	// 2. Engage 75 preview error always carries LastPhase + stage + address/opcode (never bare deadline exceeded).
	enableEngage75PreviewTest(t)
	w := newEngage75PreviewWorld(syntheticEngage75PreviewArchive(), 0x35)
	w.fault = "head-return-no-reply"
	err := w.run(context.Background())
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want wrapped DeadlineExceeded", err)
	}
	for _, sub := range []string{"phase returning", "address 10", "op 0x05"} {
		if !strings.Contains(err.Error(), sub) {
			t.Fatalf("preview error %q missing %q", err.Error(), sub)
		}
	}
}

func TestEngage75PreviewPostFlashHeadset0x11AcceptanceAndGuards(t *testing.T) {
	enableEngage75PreviewTest(t)
	for _, tc := range []struct {
		name     string
		headPID  uint16
		expose3  bool
		wantPass bool
	}{
		{"head-0x1116-accepted", 0x1116, false, true},
		{"head-0x111c-accepted", 0x111c, false, true},
		{"head-se-0x1149-rejected-on-1113", 0x1149, false, false},
		{"head-unknown-0x9999-rejected", 0x9999, false, false},
		{"display-0x1117-still-rejected", 0x1116, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newEngage75PreviewWorld(syntheticEngage75PreviewArchive(), 0x35)
			w.head.pid = tc.headPID
			w.head.bootPID = 0x1116
			// Reuse a custom final verification hook on the real verifyEngage75SelectedRuntime path.
			backend := &postFlashPIDPreviewBackend{
				engage75PreviewWorld: w,
				exposeHead11:         true,
				exposeDisplay11:      tc.expose3,
			}
			err := runEngage75Preview(context.Background(), backend, w.runtimeDevice, w.archive, strings.Repeat("a", 64), w.store(), func(target byte, _, _ int) {
				if len(w.stages) == 0 || w.stages[len(w.stages)-1] != target {
					w.stages = append(w.stages, target)
				}
			})
			if tc.wantPass {
				if err != nil || w.pending.Phase != "final-verified" {
					t.Fatalf("expected post-flash headset 0x%04x to pass, got err=%v phase=%s", tc.headPID, err, w.pending.Phase)
				}
			} else {
				if err == nil || !w.pending.Unresolved || w.pending.Phase != "unresolved" {
					t.Fatalf("expected unexpected 0x11 PID to fail unresolved, got err=%v pending=%+v", err, w.pending)
				}
				if tc.expose3 && !strings.Contains(err.Error(), "address 3") {
					t.Fatalf("expected display address 3 error, got %v", err)
				}
				if !tc.expose3 && !strings.Contains(err.Error(), "address 10") {
					t.Fatalf("expected headset address 10 error, got %v", err)
				}
			}
		})
	}
}

type postFlashPIDPreviewBackend struct {
	*engage75PreviewWorld
	exposeHead11    bool
	exposeDisplay11 bool
}

func (b *postFlashPIDPreviewBackend) previewVerifyRuntime(ctx context.Context, device USBDevice, selected engage75SelectedIdentity, archive *sitelDECTArchive) error {
	b.finalChecks++
	base := &engage75PreviewFinalPeer{engage75ManagementPeer: &engage75ManagementPeer{world: b.engage75World}}
	peer := &selective0x11Peer{
		engage75PreviewFinalPeer: base,
		exposeHead11:             b.exposeHead11,
		exposeDisplay11:          b.exposeDisplay11,
		headPID:                  b.head.pid,
		displayPID:               b.mmi.pid,
	}
	return (&sitelRuntime{io: peer}).verifyEngage75SelectedRuntime(ctx, device, selected, archive, func() error { return nil })
}

type selective0x11Peer struct {
	*engage75PreviewFinalPeer
	exposeHead11    bool
	exposeDisplay11 bool
	headPID         uint16
	displayPID      uint16
}

func (p *selective0x11Peer) Write(ctx context.Context, packet []byte) error {
	address, op := packet[1], packet[6]
	if packet[5] == 2 && op == 0x11 {
		if address == 10 && p.exposeHead11 {
			data := make([]byte, 2)
			binary.LittleEndian.PutUint16(data, p.headPID)
			reply := append([]byte{5, 0, address, packet[3], 0xc0 | byte(6+len(data)), 2, op}, data...)
			p.queue = append(p.queue, reply)
			return nil
		}
		if address == 3 && p.exposeDisplay11 {
			data := make([]byte, 2)
			binary.LittleEndian.PutUint16(data, p.displayPID)
			reply := append([]byte{5, 0, address, packet[3], 0xc0 | byte(6+len(data)), 2, op}, data...)
			p.queue = append(p.queue, reply)
			return nil
		}
	}
	return p.engage75PreviewFinalPeer.Write(ctx, packet)
}
