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
	nakOp0          int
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
					if f.nakOp0 > 0 {
						f.nakOp0--
						if peer, ok := f.next.(*sitelBootPeer); ok {
							peer.nextHost = (frame[1] + 1) & 15
							peer.haveLast = true
							peer.lastMessage = frame[4]
							peer.control(5, frame[4])
							peer.reply([]byte{0, 10, payload[2], 0xc6, 0xfe, 1})
							return nil
						}
					}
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
	nakN   int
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
	if b.dropN > 0 || b.nakN > 0 {
		b.flaky = &flakyChildBootIO{
			next:    conn.Root.link.io,
			dropOp0: b.dropN,
			nakOp0:  b.nakN,
			isBootingReturn: func() bool {
				return b.saved != nil && b.saved.Phase == "booting-runtime"
			},
		}
		conn.Root.link.io = b.flaky
		b.dropN = 0
		b.nakN = 0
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

func TestSitelDECTTimingDefaultsExceedLinkTimeout(t *testing.T) {
	if sitelDECTModeSwitchTimeout < 30*time.Second {
		t.Fatalf("sitelDECTModeSwitchTimeout = %v, want >= 30s", sitelDECTModeSwitchTimeout)
	}
	if sitelDECTModeSwitchSettle < time.Second {
		t.Fatalf("sitelDECTModeSwitchSettle = %v, want >= 1s", sitelDECTModeSwitchSettle)
	}
	if sitelDECTModeSwitchPollTimeout <= 2*time.Second {
		t.Fatalf("sitelDECTModeSwitchPollTimeout = %v, want > 2s sitelLink.timeout", sitelDECTModeSwitchPollTimeout)
	}
	if engage75BaseLoaderProbeTimeout < 10*time.Second {
		t.Fatalf("engage75BaseLoaderProbeTimeout = %v, want >= 10s", engage75BaseLoaderProbeTimeout)
	}
	if engage75HeadMainReturnTimeout < 30*time.Second || engage75HeadMainReturnSettle < time.Second || engage75HeadMainReturnPollTimeout <= 2*time.Second {
		t.Fatalf("unexpected headset return timings: timeout=%v settle=%v poll=%v", engage75HeadMainReturnTimeout, engage75HeadMainReturnSettle, engage75HeadMainReturnPollTimeout)
	}
	if engage75FinalRuntimeTimeout < 30*time.Second {
		t.Fatalf("engage75FinalRuntimeTimeout = %v, want >= 30s", engage75FinalRuntimeTimeout)
	}
}

func TestSitelDECTModeSwitchRetriesNAKAndTimeoutWithoutResendingOp5(t *testing.T) {
	oldTimeout, oldSettle, oldPoll, oldGap := sitelDECTModeSwitchTimeout, sitelDECTModeSwitchSettle, sitelDECTModeSwitchPollTimeout, sitelDECTModeSwitchPollGap
	sitelDECTModeSwitchTimeout = 2 * time.Second
	sitelDECTModeSwitchSettle = 7 * time.Millisecond
	sitelDECTModeSwitchPollTimeout = 25 * time.Millisecond
	sitelDECTModeSwitchPollGap = 2 * time.Millisecond
	t.Cleanup(func() {
		sitelDECTModeSwitchTimeout = oldTimeout
		sitelDECTModeSwitchSettle = oldSettle
		sitelDECTModeSwitchPollTimeout = oldPoll
		sitelDECTModeSwitchPollGap = oldGap
	})

	w := makeSitelDECTWorld(sitelDECTProfiles[1])
	w.head.applicationMode = true
	backend := &sleepRecordingDECTBackend{sitelDECTWorld: w, nakN: 1, dropN: 1}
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
		t.Fatalf("mode-switch retry failed despite transient child NAK + timeout: %v", err)
	}
	if backend.flaky == nil {
		t.Fatal("flaky child IO was not installed")
	}
	if backend.flaky.seenOp5Prepare != 1 || backend.flaky.seenOp5 != 2 {
		t.Fatalf("mode-switch op 0x05 prepare=%d total=%d, want prepare=1 total=2", backend.flaky.seenOp5Prepare, backend.flaky.seenOp5)
	}
	if backend.flaky.seenOp0After5 != 3 {
		t.Fatalf("post-switch op 0x00 polls = %d, want 3 (1 NAK + 1 timeout + 1 success)", backend.flaky.seenOp0After5)
	}

	// Pre-switch NAK (before op=5) must still fail immediately with zero retries.
	w2 := makeSitelDECTWorld(sitelDECTProfiles[1])
	conn, err := w2.boot(ctx, w2.base.device())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	baseLink := conn.Root.link
	preCalls := 0
	baseLink.io = &preSwitchNAKIO{next: baseLink.io, calls: &preCalls}
	_, err = prepareSitelDECTTransfer(ctx, &sleepRecordingDECTBackend{sitelDECTWorld: w2}, conn, w2.archive)
	if !errors.Is(err, errSitelRejected) || preCalls != 1 {
		t.Fatalf("pre-switch NAK got err=%v calls=%d, want immediate errSitelRejected on attempt 1", err, preCalls)
	}
}

type preSwitchNAKIO struct {
	next  csrStageIO
	calls *int
}

func (p *preSwitchNAKIO) Write(ctx context.Context, frame []byte) error {
	if len(frame) >= 11 && frame[1]>>4 == 3 {
		payload := frame[5:]
		if len(payload) >= 6 && payload[0] == 10 && payload[4] == 15 && payload[5] == 0 {
			*p.calls++
			if peer, ok := p.next.(*sitelBootPeer); ok {
				peer.nextHost = (frame[1] + 1) & 15
				peer.haveLast = true
				peer.lastMessage = frame[4]
				peer.control(5, frame[4])
				peer.reply([]byte{0, 10, payload[2], 0xc6, 0xfe, 1})
				return nil
			}
		}
	}
	return p.next.Write(ctx, frame)
}

func (p *preSwitchNAKIO) Read(ctx context.Context) ([]byte, error) { return p.next.Read(ctx) }

func TestEngage75PreviewStageBoundaryBaseProbeNoSPIMultiplication(t *testing.T) {
	enableEngage75PreviewTest(t)
	w := newEngage75PreviewWorld(syntheticEngage75PreviewArchive(), 0x35)
	if err := w.run(context.Background()); err != nil {
		t.Fatalf("preview run failed: %v", err)
	}
	if w.successfulSPIPackets < 20 {
		t.Fatalf("expected substantial SPI traffic, got %d", w.successfulSPIPackets)
	}
	// Count addr=1 op=0 packets between the first SPI packet (identifySitelInternalChip)
	// and the last SPI packet (end of target 24). Because connection.Validate is
	// local-only and verifyBaseLoader runs strictly at stage boundaries (targets 1, 28,
	// 23, 24), there must be exactly 4 stage-boundary probes across all 300+ SPI packets
	// rather than one per SPI read/write.
	firstSPI, lastSPI := -1, -1
	spiIndices := make([]int, 0, w.successfulSPIPackets)
	for i, pkt := range w.packets {
		if pkt[4] == 15 && pkt[5] >= 0x0b && pkt[5] <= 0x15 {
			if firstSPI == -1 {
				firstSPI = i
			}
			lastSPI = i
			spiIndices = append(spiIndices, i)
		}
	}
	baseOp0Span := 0
	for i := firstSPI; i <= lastSPI; i++ {
		pkt := w.packets[i]
		if pkt[0] == 1 && pkt[4] == 15 && pkt[5] == 0 {
			baseOp0Span++
		}
	}
	if baseOp0Span != 4 {
		t.Fatalf("found %d base op=0 probes across %d SPI packets (span %d..%d); want exactly 4 stage-boundary probes (targets 1, 28, 23, 24)", baseOp0Span, len(spiIndices), firstSPI, lastSPI)
	}
	// Also verify zero base op=0 probes occur inside target 23 or inside target 24
	// (only the single target-24 boundary probe sits between the radio flash SPI burst
	// and the radio settings SPI burst; identifySitelInternalChip is the first 2 reads).
	if len(spiIndices) < 10 {
		t.Fatalf("expected >= 10 SPI packets, got %d", len(spiIndices))
	}
	inRadioBurstStart := spiIndices[2]
	inRadioBurstBaseOp0 := 0
	for i := inRadioBurstStart; i <= lastSPI; i++ {
		pkt := w.packets[i]
		if pkt[0] == 1 && pkt[4] == 15 && pkt[5] == 0 {
			inRadioBurstBaseOp0++
		}
	}
	if inRadioBurstBaseOp0 != 1 {
		t.Fatalf("found %d base op=0 probes across target 23/24 SPI bursts (%d packets); want exactly 1 (target 24 stage boundary)", inRadioBurstBaseOp0, len(spiIndices)-2)
	}

	// Stage-boundary check must still catch base loader continuity loss before target 23 SPI.
	for _, fault := range []string{"base-left-loader", "base-wrong-id"} {
		t.Run(fault, func(t *testing.T) {
			w2 := newEngage75PreviewWorld(syntheticEngage75PreviewArchive(), 0x35)
			tripped := false
			w2.afterPacket = func(packet []byte) {
				// Trip right after the first headset write completes, before target 23 SPI starts.
				if !tripped && packet[0] == 10 && packet[4] == 15 && packet[5] == 3 {
					tripped = true
					if fault == "base-left-loader" {
						w2.base.applicationMode = true
					} else {
						w2.base.wrongImageID = true
					}
				}
			}
			err := w2.run(context.Background())
			if err == nil || !strings.Contains(err.Error(), "base loader continuity lost") {
				t.Fatalf("expected stage-boundary base continuity failure, got %v", err)
			}
			if w2.radio.cpu.programs != 0 || w2.settingsWrites != 0 || len(w2.returnRequests) != 0 {
				t.Fatalf("continued into radio/return after base loader continuity loss")
			}
		})
	}
}

type scriptedHeadMainPeer struct {
	replies []struct {
		body []byte
		err  error
	}
	ops []byte
}

func (p *scriptedHeadMainPeer) request(_ context.Context, op byte, _ []byte) ([]byte, error) {
	p.ops = append(p.ops, op)
	if len(p.replies) == 0 {
		return nil, context.DeadlineExceeded
	}
	next := p.replies[0]
	p.replies = p.replies[1:]
	return next.body, next.err
}

func makeSitelInfo20Byte5193(id uint32, mode byte) []byte {
	raw := make([]byte, 20)
	binary.LittleEndian.PutUint32(raw[0:4], id)
	binary.LittleEndian.PutUint32(raw[4:8], 0x100)
	binary.LittleEndian.PutUint32(raw[8:12], 4096)
	binary.LittleEndian.PutUint32(raw[12:16], 1014)
	raw[16] = mode
	raw[17], raw[18], raw[19] = 5, 19, 3
	return raw
}

func TestVerifyEngage75HeadMainPollsModeZeroNAKTimeoutAndAccepts20Byte5193(t *testing.T) {
	oldTimeout, oldSettle, oldPoll, oldGap := engage75HeadMainReturnTimeout, engage75HeadMainReturnSettle, engage75HeadMainReturnPollTimeout, engage75HeadMainReturnPollGap
	engage75HeadMainReturnTimeout = time.Second
	engage75HeadMainReturnSettle = 7 * time.Millisecond
	engage75HeadMainReturnPollTimeout = 20 * time.Millisecond
	engage75HeadMainReturnPollGap = 2 * time.Millisecond
	t.Cleanup(func() {
		engage75HeadMainReturnTimeout = oldTimeout
		engage75HeadMainReturnSettle = oldSettle
		engage75HeadMainReturnPollTimeout = oldPoll
		engage75HeadMainReturnPollGap = oldGap
	})

	peer := &scriptedHeadMainPeer{
		replies: []struct {
			body []byte
			err  error
		}{
			{body: makeSitelInfo20Byte5193(0x0b0e1116, 0)},
			{err: context.DeadlineExceeded},
			{err: &sitelFWURejected{opcode: 0}},
			{body: makeSitelInfo20Byte5193(0x0b0e1116, 1)},
		},
	}
	var sleeps []time.Duration
	err := verifyEngage75HeadMain(context.Background(), peer, func() error { return nil }, func(ctx context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return ctx.Err()
	})
	if err != nil {
		t.Fatalf("verifyEngage75HeadMain failed on transient mode0/timeout/NAK + 20-byte 5.19.3 reply: %v", err)
	}
	if !slices.Equal(peer.ops, []byte{0, 0, 0, 0}) {
		t.Fatalf("unexpected ops during headset return poll: %v, want [0 0 0 0] (never op=5)", peer.ops)
	}
	if len(sleeps) != 4 || sleeps[0] != engage75HeadMainReturnSettle {
		t.Fatalf("unexpected sleep sequence: %v, want settle %v then 3 gaps", sleeps, engage75HeadMainReturnSettle)
	}

	// Immediate rejections (zero retries): wrong ID, mode > 1, binding loss.
	for _, tc := range []struct {
		name     string
		body     []byte
		validate func() error
		wantOps  int
	}{
		{"wrong-id", makeSitelInfo20Byte5193(0x0b0e1117, 1), func() error { return nil }, 1},
		{"mode-2", makeSitelInfo20Byte5193(0x0b0e1116, 2), func() error { return nil }, 1},
		{"binding-lost", makeSitelInfo20Byte5193(0x0b0e1116, 1), func() error { return ErrDECTInspectionChanged }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &scriptedHeadMainPeer{replies: []struct {
				body []byte
				err  error
			}{{body: tc.body}, {body: makeSitelInfo20Byte5193(0x0b0e1116, 1)}}}
			err := verifyEngage75HeadMain(context.Background(), p, tc.validate, func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
			if err == nil {
				t.Fatalf("%s unexpectedly passed", tc.name)
			}
			if len(p.ops) != tc.wantOps {
				t.Fatalf("%s sent %d ops, want %d (must stop immediately)", tc.name, len(p.ops), tc.wantOps)
			}
		})
	}
}

type scriptedFinalVerifyPeer struct {
	*engage75PreviewFinalPeer
	use20ByteHeadInfo bool
	exposeHead11      bool
	exposeDisplay13   bool
	headPID           uint16
	failRadioNAK      bool
}

func (p *scriptedFinalVerifyPeer) Write(ctx context.Context, packet []byte) error {
	address, op := packet[1], packet[6]
	if packet[5] == 15 && address == 10 && op == 0 && p.use20ByteHeadInfo {
		p.imageRead = true
		body := makeSitelInfo20Byte5193(0x0b0e1116, 1)
		reply := []byte{5, 0, address, packet[3], 0xc0 | byte(6+len(body)), 15, 0}
		p.queue = append(p.queue, append(reply, body...))
		return nil
	}
	if packet[5] == 2 && address == 2 && op == 3 && p.failRadioNAK {
		p.queue = append(p.queue, []byte{5, 0, address, packet[3], 0xc5, 0xfe})
		return nil
	}
	if packet[5] == 2 && address == 10 && op == 0x11 && p.exposeHead11 {
		data := make([]byte, 2)
		binary.LittleEndian.PutUint16(data, p.headPID)
		reply := append([]byte{5, 0, address, packet[3], 0xc0 | byte(6+len(data)), 2, op}, data...)
		p.queue = append(p.queue, reply)
		return nil
	}
	if packet[5] == 2 && address == 3 && op == 0x13 && p.exposeDisplay13 {
		data := make([]byte, 2)
		binary.LittleEndian.PutUint16(data, 0x1117)
		reply := append([]byte{5, 0, address, packet[3], 0xc0 | byte(6+len(data)), 2, op}, data...)
		p.queue = append(p.queue, reply)
		return nil
	}
	return p.engage75PreviewFinalPeer.Write(ctx, packet)
}

func TestEngage75PreviewVerifyRuntimeRetryPermanentStopsAnd20Byte5193(t *testing.T) {
	enableEngage75PreviewTest(t)
	w := newEngage75PreviewWorld(syntheticEngage75PreviewArchive(), 0x35)
	if err := w.run(context.Background()); err != nil {
		t.Fatalf("baseline preview run failed: %v", err)
	}
	selected := w.pending.Selected
	runtimeDev := w.runtimeDevice

	// 1. Transient open error -> GetInfo timeout -> radio NAK -> 20-byte 5.19.3 success.
	attempts := 0
	err := retryEngage75PreviewVerifyRuntime(context.Background(), time.Second, time.Millisecond, func() error { return nil }, func(attemptCtx context.Context) error {
		attempts++
		switch attempts {
		case 1:
			return &engage75FinalRetryableError{cause: errors.New("selected USB device has no management interface")}
		case 2:
			base := &engage75PreviewFinalPeer{engage75ManagementPeer: &engage75ManagementPeer{world: w.engage75World}, fault: "final-image-timeout"}
			return (&sitelRuntime{io: base}).verifyEngage75SelectedRuntime(attemptCtx, runtimeDev, selected, w.archive, func() error { return nil })
		case 3:
			base := &engage75PreviewFinalPeer{engage75ManagementPeer: &engage75ManagementPeer{world: w.engage75World}}
			peer := &scriptedFinalVerifyPeer{engage75PreviewFinalPeer: base, use20ByteHeadInfo: true, failRadioNAK: true}
			return (&sitelRuntime{io: peer}).verifyEngage75SelectedRuntime(attemptCtx, runtimeDev, selected, w.archive, func() error { return nil })
		default:
			base := &engage75PreviewFinalPeer{engage75ManagementPeer: &engage75ManagementPeer{world: w.engage75World}}
			peer := &scriptedFinalVerifyPeer{engage75PreviewFinalPeer: base, use20ByteHeadInfo: true, exposeHead11: true, exposeDisplay13: true, headPID: 0x1116}
			return (&sitelRuntime{io: peer}).verifyEngage75SelectedRuntime(attemptCtx, runtimeDev, selected, w.archive, func() error { return nil })
		}
	}, func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	if err != nil || attempts != 4 {
		t.Fatalf("transient retry with 20-byte 5.19.3 reply got err=%v attempts=%d, want nil on attempt 4", err, attempts)
	}

	// 2. Permanent failures (binding loss, unexpected PID, wrong version/serial/image) stop on attempt 1.
	for _, tc := range []struct {
		name     string
		fault    string
		headPID  uint16
		expose11 bool
		binding  error
	}{
		{"binding-lost", "", 0, false, ErrDECTInspectionChanged},
		{"unexpected-head-pid", "", 0x1149, true, nil},
		{"wrong-final-version", "wrong-final-version", 0, false, nil},
		{"final-head-swap", "final-head-swap", 0, false, nil},
		{"wrong-new-dfu", "wrong-new-dfu", 0, false, nil},
		{"wrong-final-head-image", "wrong-final-head-image", 0, false, nil},
		{"wrong-final-head-mode", "wrong-final-head-mode", 0, false, nil},
	} {
		t.Run("permanent/"+tc.name, func(t *testing.T) {
			n := 0
			err := retryEngage75PreviewVerifyRuntime(context.Background(), time.Second, time.Millisecond, func() error { return tc.binding }, func(attemptCtx context.Context) error {
				n++
				base := &engage75PreviewFinalPeer{engage75ManagementPeer: &engage75ManagementPeer{world: w.engage75World}, fault: tc.fault}
				peer := &scriptedFinalVerifyPeer{engage75PreviewFinalPeer: base, exposeHead11: tc.expose11, headPID: tc.headPID}
				return (&sitelRuntime{io: peer}).verifyEngage75SelectedRuntime(attemptCtx, runtimeDev, selected, w.archive, func() error { return tc.binding })
			}, func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
			if err == nil {
				t.Fatalf("permanent failure %s unexpectedly passed", tc.name)
			}
			wantAttempts := 1
			if tc.binding != nil {
				wantAttempts = 0
			}
			if n != wantAttempts {
				t.Fatalf("permanent failure %s ran %d attempts, want %d", tc.name, n, wantAttempts)
			}
		})
	}

	// 3. Persistent transient timeout stops at budget and preserves wrapped DeadlineExceeded.
	err = retryEngage75PreviewVerifyRuntime(context.Background(), 20*time.Millisecond, 2*time.Millisecond, func() error { return nil }, func(attemptCtx context.Context) error {
		base := &engage75PreviewFinalPeer{engage75ManagementPeer: &engage75ManagementPeer{world: w.engage75World}, fault: "final-image-timeout"}
		return (&sitelRuntime{io: base}).verifyEngage75SelectedRuntime(attemptCtx, runtimeDev, selected, w.archive, func() error { return nil })
	}, waitDFU)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected wrapped DeadlineExceeded on retry exhaustion, got %v", err)
	}
}
