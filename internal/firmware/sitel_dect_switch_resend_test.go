package firmware

import (
	"context"
	"testing"
	"time"
)

func TestSitelDECTModeSwitchResendBoundsAndLegacyScoping(t *testing.T) {
	if sitelDECTModeSwitchTimeout != 60*time.Second {
		t.Fatalf("sitelDECTModeSwitchTimeout = %v, want 60s", sitelDECTModeSwitchTimeout)
	}
	if sitelDECTModeSwitchRequestTimeout != 10*time.Second {
		t.Fatalf("sitelDECTModeSwitchRequestTimeout = %v, want 10s", sitelDECTModeSwitchRequestTimeout)
	}

	oldTimeout, oldReq, oldSettle, oldPoll, oldGap := sitelDECTModeSwitchTimeout, sitelDECTModeSwitchRequestTimeout, sitelDECTModeSwitchSettle, sitelDECTModeSwitchPollTimeout, sitelDECTModeSwitchPollGap
	sitelDECTModeSwitchTimeout = 2 * time.Second
	sitelDECTModeSwitchRequestTimeout = 30 * time.Millisecond
	sitelDECTModeSwitchSettle = 5 * time.Millisecond
	sitelDECTModeSwitchPollTimeout = 30 * time.Millisecond
	sitelDECTModeSwitchPollGap = 2 * time.Millisecond
	t.Cleanup(func() {
		sitelDECTModeSwitchTimeout = oldTimeout
		sitelDECTModeSwitchRequestTimeout = oldReq
		sitelDECTModeSwitchSettle = oldSettle
		sitelDECTModeSwitchPollTimeout = oldPoll
		sitelDECTModeSwitchPollGap = oldGap
	})

	previous := commandLineRiskAccepted.Swap(true)
	defer commandLineRiskAccepted.Store(previous)

	// 1. Engage 65 (non-legacy) headset that keeps reporting Main mode twice
	// triggers repeated op 0x05 switches and recovers cleanly.
	w := makeSitelDECTWorld(sitelDECTProfiles[1])
	w.head.applicationMode = true
	op5Seen := 0
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := w.boot(ctx, w.base.device())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	conn.Root.link.io = &repeatSwitchInterceptIO{
		next: conn.Root.link.io,
		onHeadsetOp5: func() {
			op5Seen++
			if op5Seen < 3 {
				w.head.applicationMode = true
			}
		},
	}
	if _, err := prepareSitelDECTTransfer(ctx, &sleepRecordingDECTBackend{sitelDECTWorld: w}, conn, w.archive); err != nil {
		t.Fatalf("Engage 65 resend-while-Main failed: %v", err)
	}
	if op5Seen != 3 {
		t.Fatalf("Engage 65 headset op 0x05 count = %d, want 3", op5Seen)
	}

	// 2. Legacy Pro 9450 stays single-send (does NOT re-send op 0x05).
	legacyProfile := sitelDECTProfiles[2]
	if !legacyProfile.Legacy {
		t.Fatal("expected sitelDECTProfiles[2] to be Legacy")
	}
	wLegacy := makeSitelDECTWorld(legacyProfile)
	wLegacy.head.applicationMode = true
	connLegacy, err := wLegacy.boot(ctx, wLegacy.base.device())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connLegacy.Close() }()
	legacyOp5 := 0
	legacyOp0After5 := 0
	connLegacy.Root.link.io = &repeatSwitchInterceptIO{
		next: connLegacy.Root.link.io,
		onHeadsetOp5: func() {
			legacyOp5++
			wLegacy.head.applicationMode = true
		},
		onHeadsetOp0: func() {
			if legacyOp5 > 0 {
				legacyOp0After5++
				if legacyOp0After5 >= 2 {
					wLegacy.head.applicationMode = false
				}
			}
		},
	}
	if _, err := prepareSitelDECTTransfer(ctx, &sleepRecordingDECTBackend{sitelDECTWorld: wLegacy}, connLegacy, wLegacy.archive); err != nil {
		t.Fatalf("legacy DECT single-send switch failed: %v", err)
	}
	if legacyOp5 != 1 {
		t.Fatalf("legacy DECT headset op 0x05 count = %d, want 1", legacyOp5)
	}
}

type repeatSwitchInterceptIO struct {
	next         csrStageIO
	onHeadsetOp5 func()
	onHeadsetOp0 func()
}

func (r *repeatSwitchInterceptIO) Write(ctx context.Context, frame []byte) error {
	if err := r.next.Write(ctx, frame); err != nil {
		return err
	}
	if len(frame) >= 11 && frame[1]>>4 == 3 {
		payload := frame[5:]
		if len(payload) >= 6 && payload[0] == dectHeadsetAddress && payload[4] == 15 {
			switch payload[5] {
			case 0:
				if r.onHeadsetOp0 != nil {
					r.onHeadsetOp0()
				}
			case 5:
				if r.onHeadsetOp5 != nil {
					r.onHeadsetOp5()
				}
			}
		}
	}
	return nil
}

func (r *repeatSwitchInterceptIO) Read(ctx context.Context) ([]byte, error) { return r.next.Read(ctx) }
