package daemon

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

type failingSender struct{}

func (failingSender) SetBusylight(bool) error { return errors.New("device rejected command") }

type mockSender struct {
	mu    sync.Mutex
	calls []bool // true=on, false=off
	err   error
}

func (m *mockSender) SetBusylight(on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, on)
	return m.err
}

func (m *mockSender) snapshot() []bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]bool(nil), m.calls...)
}

func (m *mockSender) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func TestBusylightAutoMode_CallStartsAndEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &mockSender{}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		// Start a call: turns ON immediately.
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Firefox", Since: time.Now()})
		if !ctrl.IsOn() {
			t.Fatal("light should be ON after call started")
		}
		if calls := sender.snapshot(); len(calls) != 1 || !calls[0] {
			t.Fatalf("sender calls = %v, want [true]", calls)
		}

		// End the call: stays ON during the 4s holdoff window.
		ctrl.OnCallStateChange(pipewire.CallState{InCall: false})
		time.Sleep(DefaultBusylightHoldoff - time.Second)
		synctest.Wait()
		if !ctrl.IsOn() {
			t.Fatal("light turned OFF before holdoff expired")
		}
		if calls := sender.snapshot(); len(calls) != 1 {
			t.Fatalf("sender calls during holdoff = %v, want [true]", calls)
		}

		// After holdoff expires, turns OFF cleanly.
		time.Sleep(time.Second)
		synctest.Wait()
		if ctrl.IsOn() {
			t.Fatal("light should be OFF after holdoff expired")
		}
		if calls := sender.snapshot(); len(calls) != 2 || calls[1] {
			t.Fatalf("sender calls = %v, want [true, false]", calls)
		}
	})
}

func TestBusylightAutoMode_NoDoubleToggle(t *testing.T) {
	sender := &mockSender{}
	ctrl := NewBusylightController(sender)

	// Two call-started events in a row
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})

	if len(sender.calls) != 1 {
		t.Fatalf("sender called %d times, want 1 (no double toggle)", len(sender.calls))
	}
}

func TestBusylightManualOn(t *testing.T) {
	sender := &mockSender{}
	ctrl := NewBusylightController(sender)
	if err := ctrl.SetMode(BusylightOn); err != nil {
		t.Fatal(err)
	}

	if !ctrl.IsOn() {
		t.Fatal("light should be ON in manual-on mode")
	}

	// Call state changes should be ignored
	ctrl.OnCallStateChange(pipewire.CallState{InCall: false})
	if !ctrl.IsOn() {
		t.Fatal("light should stay ON in manual-on mode even when call ends")
	}
}

func TestBusylightManualOff(t *testing.T) {
	sender := &mockSender{}
	ctrl := NewBusylightController(sender)

	// Start in auto, turn on via call
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Teams"})
	if !ctrl.IsOn() {
		t.Fatal("light should be ON")
	}

	// Switch to manual off
	if err := ctrl.SetMode(BusylightOff); err != nil {
		t.Fatal(err)
	}
	if ctrl.IsOn() {
		t.Fatal("light should be OFF after switching to off mode")
	}

	// Call state changes should be ignored
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Teams"})
	if ctrl.IsOn() {
		t.Fatal("light should stay OFF in off mode")
	}
}

func TestBusylightModeSwitch(t *testing.T) {
	sender := &mockSender{}
	ctrl := NewBusylightController(sender)

	if ctrl.Mode() != BusylightAuto {
		t.Errorf("default mode = %v, want auto", ctrl.Mode())
	}

	if err := ctrl.SetMode(BusylightOn); err != nil {
		t.Fatal(err)
	}
	if ctrl.Mode() != BusylightOn {
		t.Errorf("mode = %v, want on", ctrl.Mode())
	}
}

func TestBusylightModeRollsBackOnHardwareError(t *testing.T) {
	ctrl := NewBusylightController(failingSender{})
	if err := ctrl.SetMode(BusylightOn); err == nil {
		t.Fatal("hardware error was swallowed")
	}
	if ctrl.Mode() != BusylightAuto || ctrl.IsOn() {
		t.Fatal("controller state changed after failed hardware write")
	}
}

func TestParseBusylightMode(t *testing.T) {
	cases := []struct {
		input string
		want  BusylightMode
		err   bool
	}{
		{"auto", BusylightAuto, false},
		{"on", BusylightOn, false},
		{"off", BusylightOff, false},
		{"invalid", BusylightOff, true},
	}
	for _, c := range cases {
		got, err := ParseBusylightMode(c.input)
		if (err != nil) != c.err {
			t.Errorf("ParseBusylightMode(%q) error = %v, want err=%v", c.input, err, c.err)
		}
		if got != c.want {
			t.Errorf("ParseBusylightMode(%q) = %v, want %v", c.input, got, c.want)
		}
	}
}

func TestBusylightAutoSyncsImmediatelyToCallState(t *testing.T) {
	sender := &mockSender{}
	ctrl := NewBusylightController(sender)

	// Start in manual off, then a call begins while in manual off.
	if err := ctrl.SetMode(BusylightOff); err != nil {
		t.Fatal(err)
	}
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Vesktop"})
	if ctrl.IsOn() {
		t.Fatal("light turned on while in manual off mode")
	}
	status := ctrl.Status()
	if status.Mode != "off" || status.Active || status.On || !status.InCall || status.App != "Vesktop" {
		t.Fatalf("unexpected status during manual off call: %+v", status)
	}

	// Switching back to auto must immediately turn the light ON.
	if err := ctrl.SetMode(BusylightAuto); err != nil {
		t.Fatal(err)
	}
	if !ctrl.IsOn() {
		t.Fatal("light did not turn ON immediately when switching to auto during an active call")
	}
	status = ctrl.Status()
	if status.Mode != "auto" || !status.Active || !status.On || !status.InCall || status.App != "Vesktop" {
		t.Fatalf("unexpected status after auto sync on: %+v", status)
	}

	// Switch to manual on, end call while in manual on, then switch to auto -> must turn OFF immediately.
	if err := ctrl.SetMode(BusylightOn); err != nil {
		t.Fatal(err)
	}
	ctrl.OnCallStateChange(pipewire.CallState{InCall: false})
	if !ctrl.IsOn() {
		t.Fatal("manual on turned off when call ended")
	}
	if err := ctrl.SetMode(BusylightAuto); err != nil {
		t.Fatal(err)
	}
	if ctrl.IsOn() {
		t.Fatal("light did not turn OFF immediately when switching from manual on to auto with no call")
	}
	status = ctrl.Status()
	if status.Mode != "auto" || status.Active || status.On || status.InCall || status.App != "" {
		t.Fatalf("unexpected status after auto sync off: %+v", status)
	}
}

func TestBusylightAutoSyncRollsBackOnHardwareError(t *testing.T) {
	ctrl := NewBusylightController(failingSender{})
	// Record active call while controller is in off mode (set mode directly to avoid failingSender on off).
	ctrl.mu.Lock()
	ctrl.mode = BusylightOff
	ctrl.mu.Unlock()
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})

	if err := ctrl.SetMode(BusylightAuto); err == nil {
		t.Fatal("expected hardware error when syncing auto mode to active call")
	}
	if ctrl.Mode() != BusylightOff || ctrl.IsOn() {
		t.Fatalf("mode/state did not roll back: mode=%v on=%v", ctrl.Mode(), ctrl.IsOn())
	}
}

func TestBusylightShutdownTurnsOffActiveLight(t *testing.T) {
	t.Run("noop-when-off-and-terminal", func(t *testing.T) {
		sender := &mockSender{}
		ctrl := NewBusylightController(sender)

		ctrl.Shutdown()
		ctrl.Shutdown() // idempotent
		if calls := sender.snapshot(); len(calls) != 0 {
			t.Fatalf("shutdown sent command while light was off: %v", calls)
		}
		if err := ctrl.SetMode(BusylightOn); !errors.Is(err, errBusylightClosed) {
			t.Fatalf("SetMode after Shutdown = %v, want errBusylightClosed", err)
		}
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})
		ctrl.OnDeviceAttached()
		ctrl.Sync()
		if calls := sender.snapshot(); len(calls) != 0 {
			t.Fatalf("post-shutdown calls sent HID commands: %v", calls)
		}
	})

	t.Run("turns-off-active-light", func(t *testing.T) {
		sender := &mockSender{}
		ctrl := NewBusylightController(sender)

		if err := ctrl.SetMode(BusylightOn); err != nil {
			t.Fatal(err)
		}
		ctrl.Shutdown()
		if ctrl.IsOn() {
			t.Fatal("light remained on after shutdown")
		}
		if calls := sender.snapshot(); len(calls) != 2 || !calls[0] || calls[1] {
			t.Fatalf("sender calls = %v, want [true false]", calls)
		}
	})
}

func TestBusylightHoldoffCancelledOnReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &mockSender{}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})
		ctrl.OnCallStateChange(pipewire.CallState{InCall: false})

		// Reconnect within holdoff cancels the pending turn-off with zero extra writes.
		time.Sleep(2 * time.Second)
		synctest.Wait()
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})

		time.Sleep(5 * time.Second)
		synctest.Wait()
		if !ctrl.IsOn() {
			t.Fatal("light turned OFF despite call resuming during holdoff")
		}
		if calls := sender.snapshot(); len(calls) != 1 || !calls[0] {
			t.Fatalf("sender calls = %v, want [true]", calls)
		}

		// Ending again turns OFF once holdoff finishes.
		ctrl.OnCallStateChange(pipewire.CallState{InCall: false})
		time.Sleep(DefaultBusylightHoldoff)
		synctest.Wait()
		if ctrl.IsOn() {
			t.Fatal("light stayed ON after final holdoff")
		}
		if calls := sender.snapshot(); len(calls) != 2 || calls[1] {
			t.Fatalf("sender calls = %v, want [true false]", calls)
		}
	})
}

func TestBusylightManualOffAndShutdownSkipHoldoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &mockSender{}
		ctrl := NewBusylightController(sender)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Teams"})
		ctrl.OnCallStateChange(pipewire.CallState{InCall: false})

		// Manual off during holdoff applies immediately and cancels timer.
		if err := ctrl.SetMode(BusylightOff); err != nil {
			t.Fatal(err)
		}
		if ctrl.IsOn() {
			t.Fatal("manual off did not turn light off immediately during holdoff")
		}
		time.Sleep(DefaultBusylightHoldoff + time.Second)
		synctest.Wait()
		if calls := sender.snapshot(); len(calls) != 2 || !calls[0] || calls[1] {
			t.Fatalf("sender calls after manual off = %v, want [true false]", calls)
		}
		ctrl.Shutdown()
	})

	synctest.Test(t, func(t *testing.T) {
		sender := &mockSender{}
		ctrl := NewBusylightController(sender)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Teams"})
		ctrl.OnCallStateChange(pipewire.CallState{InCall: false})

		// Shutdown during holdoff turns off immediately and stops timer cleanly.
		ctrl.Shutdown()
		if ctrl.IsOn() {
			t.Fatal("shutdown did not turn off active holdoff light")
		}
		time.Sleep(DefaultBusylightHoldoff + time.Second)
		synctest.Wait()
		if calls := sender.snapshot(); len(calls) != 2 || !calls[0] || calls[1] {
			t.Fatalf("sender calls after shutdown = %v, want [true false]", calls)
		}
	})
}

func TestBusylightFailedWriteBackoffAndAttachResync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &mockSender{err: errors.New("headset disconnected")}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		// Idle attach must perform zero HID writes.
		ctrl.OnDeviceAttached()
		if calls := sender.snapshot(); len(calls) != 0 {
			t.Fatalf("idle attach sent HID writes: %v", calls)
		}

		// Call starts while HID write fails: lightOn remains false, backoff armed (2s).
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Discord"})
		if ctrl.IsOn() {
			t.Fatal("lightOn became true after failed HID write")
		}
		if status := ctrl.Status(); !status.InCall || status.On || status.Active {
			t.Fatalf("unexpected status after failed write: %+v", status)
		}
		if len(sender.snapshot()) != 1 {
			t.Fatalf("calls = %d, want 1", len(sender.snapshot()))
		}

		// Sync before 2s backoff expires must not spam HID.
		time.Sleep(time.Second)
		ctrl.Sync()
		if len(sender.snapshot()) != 1 {
			t.Fatalf("Sync spammed HID during 2s backoff: %v", sender.snapshot())
		}

		// At 2s backoff, Sync retries and backs off to 5s on second failure.
		time.Sleep(time.Second)
		if !ctrl.RetryDue() {
			t.Fatal("expected RetryDue after 2s backoff")
		}
		ctrl.Sync()
		if len(sender.snapshot()) != 2 {
			t.Fatalf("calls after first retry = %d, want 2", len(sender.snapshot()))
		}
		time.Sleep(4 * time.Second)
		ctrl.Sync()
		if len(sender.snapshot()) != 2 {
			t.Fatalf("Sync spammed HID during 5s backoff: %v", sender.snapshot())
		}

		// Headset attaches mid-backoff: OnDeviceAttached resets backoff and lights up immediately.
		sender.setErr(nil)
		ctrl.OnDeviceAttached()
		if !ctrl.IsOn() {
			t.Fatal("OnDeviceAttached did not turn light ON")
		}
		if calls := sender.snapshot(); len(calls) != 3 || !calls[2] {
			t.Fatalf("calls after attach = %v, want 3 ending in true", calls)
		}

		// Headset power cycles while call is still active: OnDeviceAttached re-applies true.
		ctrl.OnDeviceAttached()
		if calls := sender.snapshot(); len(calls) != 4 || !calls[3] {
			t.Fatalf("calls after power-cycle reattach = %v, want 4 ending in true", calls)
		}

		// Manual ON persists across detach/reattach.
		if err := ctrl.SetMode(BusylightOn); err != nil {
			t.Fatal(err)
		}
		ctrl.MarkHeadsetsDetached()
		if ctrl.IsOn() {
			t.Fatal("MarkHeadsetsDetached did not clear physical lightOn")
		}
		ctrl.OnDeviceAttached()
		if !ctrl.IsOn() {
			t.Fatal("manual ON light did not re-apply on attach")
		}
	})
}

type blockingBusylightSender struct {
	started chan bool
	release chan struct{}
	mu      sync.Mutex
	calls   []bool
}

func (b *blockingBusylightSender) SetBusylight(on bool) error {
	b.mu.Lock()
	b.calls = append(b.calls, on)
	first := len(b.calls) == 1
	b.mu.Unlock()
	if first {
		b.started <- on
		<-b.release
	}
	return nil
}

func (b *blockingBusylightSender) snapshot() []bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bool(nil), b.calls...)
}

func TestBusylightStatusNeverBlocksDuringSlowHIDAndReconcilesBriefCall(t *testing.T) {
	sender := &blockingBusylightSender{
		started: make(chan bool, 1),
		release: make(chan struct{}),
	}
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 4 * time.Second})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(sender.release) }) }
	defer ctrl.Shutdown()
	defer release()

	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Slack"})
	}()

	select {
	case on := <-sender.started:
		if !on {
			t.Fatal("expected initial SetBusylight(true)")
		}
	case <-time.After(time.Second):
		t.Fatal("SetBusylight did not start")
	}

	// Status, Mode, IsOn, and UpdateCallState must all return immediately while HID write blocks.
	statusDone := make(chan ipc.BusylightStatus, 1)
	go func() { statusDone <- ctrl.Status() }()
	select {
	case st := <-statusDone:
		if !st.InCall || st.On || st.App != "Slack" {
			t.Fatalf("unexpected status during in-flight write: %+v", st)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Status() blocked on in-flight HID write")
	}

	// Brief call ends while the initial ON write is still in flight; UpdateCallState must not block.
	updateDone := make(chan bool, 1)
	go func() { updateDone <- ctrl.UpdateCallState(pipewire.CallState{InCall: false}) }()
	select {
	case <-updateDone:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("UpdateCallState() blocked on in-flight HID write")
	}
	release()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnCallStateChange did not complete after release")
	}

	// Controller must reconcile and turn the light right back OFF instead of leaving it orphaned ON.
	if ctrl.IsOn() {
		t.Fatal("light remained ON after brief call ended during in-flight ON write")
	}
	if calls := sender.snapshot(); len(calls) != 2 || !calls[0] || calls[1] {
		t.Fatalf("sender calls = %v, want [true false]", calls)
	}
}

func TestBusylightFailedForcedOnPreservesLightOnAndStillTurnsOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &mockSender{}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})
		if !ctrl.IsOn() {
			t.Fatal("light should be ON")
		}

		// A failed forced re-apply on attach must NOT corrupt lightOn to false.
		sender.setErr(errors.New("transient hid error"))
		ctrl.OnDeviceAttached()
		if !ctrl.IsOn() {
			t.Fatal("failed forced ON corrupted confirmed lightOn to false")
		}
		// Backoff retries the dirty ON sync once backoff elapses.
		time.Sleep(2 * time.Second)
		if !ctrl.RetryDue() {
			t.Fatal("expected RetryDue after failed forced ON")
		}

		// When the call ends, OFF must still be sent so the LED is never orphaned ON.
		sender.setErr(nil)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: false})
		time.Sleep(DefaultBusylightHoldoff)
		synctest.Wait()
		if ctrl.IsOn() {
			t.Fatal("light was not turned OFF after call ended following failed forced ON")
		}
		calls := sender.snapshot()
		if len(calls) != 3 || !calls[0] || !calls[1] || calls[2] {
			t.Fatalf("calls = %v, want [true true false]", calls)
		}
	})
}

type targetedCall struct {
	target BusylightTarget
	on     bool
}

type targetedMockSender struct {
	mu    sync.Mutex
	calls []targetedCall
	err   error
}

func (m *targetedMockSender) SetBusylight(on bool) error {
	return m.SetBusylightTarget(BusylightTarget{}, on)
}

func (m *targetedMockSender) SetBusylightTarget(target BusylightTarget, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, targetedCall{target: target, on: on})
	return m.err
}

func (m *targetedMockSender) snapshot() []targetedCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]targetedCall(nil), m.calls...)
}

func TestBusylightTargetedSelectionSwitchTurnsOffPreviousHeadset(t *testing.T) {
	sender := &targetedMockSender{}
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})

	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	hsB := BusylightTarget{ID: 5, Instance: "hs-b"}
	both := map[BusylightTarget]bool{hsA: true, hsB: true}

	ctrl.UpdateTargets(hsA, true, both, false)
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Discord"})
	if !ctrl.IsOn() {
		t.Fatal("headset A should be ON")
	}

	// User switches selected headset from A to B while A is still connected.
	if !ctrl.UpdateTargets(hsB, true, both, true) {
		t.Fatal("expected immediate sync when switching selected headset")
	}
	ctrl.Sync()

	calls := sender.snapshot()
	if len(calls) != 3 {
		t.Fatalf("calls = %+v, want [A:on A:off B:on]", calls)
	}
	if calls[0] != (targetedCall{hsA, true}) || calls[1] != (targetedCall{hsA, false}) || calls[2] != (targetedCall{hsB, true}) {
		t.Fatalf("calls = %+v, want [A:on A:off B:on]", calls)
	}

	// Shutdown turns B off cleanly.
	ctrl.Shutdown()
	calls = sender.snapshot()
	if len(calls) != 4 || calls[3] != (targetedCall{hsB, false}) {
		t.Fatalf("calls after shutdown = %+v, want B:off", calls)
	}
}

func TestBusylightInFlightWriteDoesNotOverwriteDetach(t *testing.T) {
	sender := &blockingBusylightSender{
		started: make(chan bool, 1),
		release: make(chan struct{}),
	}
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 4 * time.Second})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(sender.release) }) }
	defer ctrl.Shutdown()
	defer release()

	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Teams"})
	}()

	select {
	case <-sender.started:
	case <-time.After(time.Second):
		t.Fatal("write did not start")
	}

	// Detach while ON write is in flight.
	ctrl.MarkHeadsetsDetached()
	release()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnCallStateChange did not return")
	}
	if ctrl.IsOn() {
		t.Fatal("stale pre-detach ON completion overwrote detached lightOn state")
	}
}

type scriptedSender struct {
	mu      sync.Mutex
	results []error
	calls   []bool
	onCall  func(idx int, on bool)
}

func (s *scriptedSender) SetBusylight(on bool) error {
	s.mu.Lock()
	idx := len(s.calls)
	s.calls = append(s.calls, on)
	var err error
	if idx < len(s.results) {
		err = s.results[idx]
	}
	hook := s.onCall
	s.mu.Unlock()
	if hook != nil {
		hook(idx, on)
	}
	return err
}

func TestBusylightSetModeAutoReturnsReconcileError(t *testing.T) {
	var ctrl *BusylightController
	reconcileErr := errors.New("reconcile HID failure")
	sender := &scriptedSender{
		results: []error{nil, reconcileErr},
		onCall: func(idx int, _ bool) {
			if idx == 0 {
				// Call ends mid-write while SetMode(BusylightAuto) is turning ON.
				ctrl.UpdateCallState(pipewire.CallState{InCall: false})
			}
		},
	}
	ctrl = NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
	defer ctrl.Shutdown()

	if err := ctrl.SetMode(BusylightOff); err != nil {
		t.Fatal(err)
	}
	// Reset scripted results for SetMode(BusylightAuto): ON succeeds, reconcile OFF fails.
	sender.mu.Lock()
	sender.calls = nil
	sender.results = []error{nil, reconcileErr}
	sender.mu.Unlock()
	ctrl.UpdateCallState(pipewire.CallState{InCall: true, AppName: "Zoom"})

	err := ctrl.SetMode(BusylightAuto)
	if !errors.Is(err, reconcileErr) {
		t.Fatalf("SetMode(Auto) reconcile err = %v, want %v", err, reconcileErr)
	}
	if ctrl.Mode() != BusylightAuto {
		t.Fatalf("mode = %v, want auto", ctrl.Mode())
	}
}

func TestBusylightRapidCallFlipDuringInFlightOffDoesNotPulseOn(t *testing.T) {
	startedOff := make(chan struct{}, 1)
	releaseOff := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseOff) }) }

	var callsMu sync.Mutex
	var calls []bool
	sender := busylightTestFunc(func(on bool) error {
		callsMu.Lock()
		calls = append(calls, on)
		callsMu.Unlock()
		if !on {
			select {
			case startedOff <- struct{}{}:
			default:
			}
			<-releaseOff
		}
		return nil
	})
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 4 * time.Second})
	defer ctrl.Shutdown()
	defer release()

	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})

	// Start turning OFF (via holdoff=0 or explicit SetMode(Auto) after call ends).
	ctrl.mu.Lock()
	ctrl.holdoff = 0
	ctrl.mu.Unlock()

	offDone := make(chan struct{})
	go func() {
		defer close(offDone)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: false})
	}()

	select {
	case <-startedOff:
	case <-time.After(time.Second):
		t.Fatal("OFF write did not start")
	}

	// Restore 4s holdoff, then simulate a brief call start + end while OFF is still in flight.
	ctrl.mu.Lock()
	ctrl.holdoff = 4 * time.Second
	ctrl.mu.Unlock()
	ctrl.UpdateCallState(pipewire.CallState{InCall: true, AppName: "Zoom"})
	ctrl.UpdateCallState(pipewire.CallState{InCall: false})
	release()

	select {
	case <-offDone:
	case <-time.After(time.Second):
		t.Fatal("OFF write did not finish")
	}

	if ctrl.IsOn() {
		t.Fatal("brief call during in-flight OFF pulsed light back ON")
	}
	callsMu.Lock()
	got := append([]bool(nil), calls...)
	callsMu.Unlock()
	if len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("calls = %v, want [true false] (no extra ON pulse)", got)
	}
}

type busylightTestFunc func(on bool) error

func (f busylightTestFunc) SetBusylight(on bool) error { return f(on) }

type perTargetMockSender struct {
	mu              sync.Mutex
	calls           []targetedCall
	untargeted      []bool
	errByTarget     map[BusylightTarget]error
	blockTarget     BusylightTarget
	blockOff        bool
	blockUntargeted bool
	blockStarted    chan struct{}
	blockRelease    chan struct{}
	blockedOnce     bool
}

func (m *perTargetMockSender) SetBusylight(on bool) error {
	m.mu.Lock()
	m.untargeted = append(m.untargeted, on)
	shouldBlock := m.blockUntargeted && !m.blockedOnce && m.blockRelease != nil && on
	if shouldBlock {
		m.blockedOnce = true
	}
	m.mu.Unlock()
	if shouldBlock {
		m.blockStarted <- struct{}{}
		<-m.blockRelease
	}
	return nil
}

func (m *perTargetMockSender) SetBusylightTarget(target BusylightTarget, on bool) error {
	m.mu.Lock()
	m.calls = append(m.calls, targetedCall{target: target, on: on})
	matchDir := on
	if m.blockOff {
		matchDir = !on
	}
	shouldBlock := !m.blockedOnce && m.blockRelease != nil && target == m.blockTarget && matchDir
	if shouldBlock {
		m.blockedOnce = true
	}
	m.mu.Unlock()
	if shouldBlock {
		m.blockStarted <- struct{}{}
		<-m.blockRelease
	}
	m.mu.Lock()
	err := m.errByTarget[target]
	m.mu.Unlock()
	return err
}

func (m *perTargetMockSender) snapshot() ([]targetedCall, []bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]targetedCall(nil), m.calls...), append([]bool(nil), m.untargeted...)
}

func TestBusylightStaleCleanupFailureDoesNotStarveActiveOrBypassBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
		hsB := BusylightTarget{ID: 5, Instance: "hs-b"}
		both := map[BusylightTarget]bool{hsA: true, hsB: true}

		sender := &perTargetMockSender{errByTarget: map[BusylightTarget]error{}}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		ctrl.UpdateTargets(hsA, true, both, false)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Discord"})

		// Fail A:OFF while switching selection to B: B:ON must still execute immediately!
		sender.mu.Lock()
		sender.errByTarget[hsA] = errors.New("headset A busy")
		sender.mu.Unlock()
		if !ctrl.UpdateTargets(hsB, true, both, true) {
			t.Fatal("expected immediate sync on target switch")
		}
		ctrl.Sync()

		if !ctrl.IsOn() {
			t.Fatal("active headset B was starved by failing stale headset A cleanup")
		}
		calls, _ := sender.snapshot()
		if len(calls) != 3 || calls[1] != (targetedCall{hsA, false}) || calls[2] != (targetedCall{hsB, true}) {
			t.Fatalf("calls = %+v, want [A:on A:off(fail) B:on]", calls)
		}

		// Repeated unchanged 500ms watchState ticks must NOT reset stale backoff or hammer A:OFF.
		time.Sleep(500 * time.Millisecond)
		if ctrl.UpdateTargets(hsB, true, both, false) {
			t.Fatal("unchanged UpdateTargets tick bypassed stale cleanup backoff")
		}
		if ctrl.RetryDue() {
			t.Fatal("RetryDue returned true during stale cleanup backoff")
		}
		ctrl.Sync()
		calls, _ = sender.snapshot()
		if len(calls) != 3 {
			t.Fatalf("stale headset A was hammered during backoff: %+v", calls)
		}

		// Once the 2s stale backoff elapses, A:OFF retries and succeeds.
		sender.mu.Lock()
		delete(sender.errByTarget, hsA)
		sender.mu.Unlock()
		time.Sleep(1500 * time.Millisecond)
		if !ctrl.RetryDue() {
			t.Fatal("expected RetryDue after 2s stale backoff")
		}
		ctrl.Sync()
		calls, _ = sender.snapshot()
		if len(calls) != 4 || calls[3] != (targetedCall{hsA, false}) {
			t.Fatalf("calls after stale backoff = %+v, want A:off", calls)
		}
	})
}

func TestBusylightStaleGenCompletionForCurrentTargetDoesNotOrphanLED(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	onlyA := map[BusylightTarget]bool{hsA: true}

	sender := &perTargetMockSender{
		errByTarget:  map[BusylightTarget]error{},
		blockTarget:  hsA,
		blockStarted: make(chan struct{}, 1),
		blockRelease: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(sender.blockRelease) }) }
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
	defer ctrl.Shutdown()
	defer release()

	ctrl.UpdateTargets(hsA, true, onlyA, false)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})
	}()

	select {
	case <-sender.blockStarted:
	case <-time.After(time.Second):
		t.Fatal("A:ON write did not start")
	}

	// Simulate targetGen bump on A while A:ON is in flight, followed by call ending before A:ON returns.
	ctrl.UpdateTargets(hsA, true, onlyA, true)
	ctrl.UpdateCallState(pipewire.CallState{InCall: false})
	release()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnCallStateChange did not finish")
	}

	if ctrl.IsOn() {
		t.Fatal("headset A remained lit after call ended during targetGen-bumped A:ON")
	}
	calls, _ := sender.snapshot()
	if len(calls) != 2 || calls[0] != (targetedCall{hsA, true}) || calls[1] != (targetedCall{hsA, false}) {
		t.Fatalf("calls = %+v, want [A:on A:off]", calls)
	}
}

func TestBusylightUntargetedStartupWriteCleanedUpOnShutdown(t *testing.T) {
	t.Run("shutdown-clears-untargeted-write", func(t *testing.T) {
		sender := &perTargetMockSender{errByTarget: map[BusylightTarget]error{}}
		ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})

		// Untargeted ON write succeeds before UpdateTargets ever runs.
		if err := ctrl.SetMode(BusylightOn); err != nil {
			t.Fatal(err)
		}
		ctrl.Shutdown()

		_, untargeted := sender.snapshot()
		if len(untargeted) != 2 || !untargeted[0] || untargeted[1] {
			t.Fatalf("untargeted calls = %v, want [true false] (shutdown must clear untargeted ON)", untargeted)
		}
	})

	t.Run("first-update-targets-preserves-lit-obligation-without-backoff", func(t *testing.T) {
		sender := &perTargetMockSender{errByTarget: map[BusylightTarget]error{}}
		ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
		defer ctrl.Shutdown()

		if err := ctrl.SetMode(BusylightOn); err != nil {
			t.Fatal(err)
		}
		hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
		if !ctrl.UpdateTargets(hsA, true, map[BusylightTarget]bool{hsA: true}, false) {
			t.Fatal("first UpdateTargets did not schedule immediate target binding without 2s delay")
		}
		if !ctrl.IsOn() {
			t.Fatal("first UpdateTargets overwrote untargeted lightOn=true with false")
		}
		ctrl.Sync()
		calls, _ := sender.snapshot()
		if len(calls) != 1 || calls[0] != (targetedCall{hsA, true}) {
			t.Fatalf("targeted calls = %+v, want [hs-a:on]", calls)
		}
		ctrl.Shutdown()
		calls, _ = sender.snapshot()
		if len(calls) != 2 || calls[1] != (targetedCall{hsA, false}) {
			t.Fatalf("calls after shutdown = %+v, want [hs-a:on hs-a:off]", calls)
		}
	})
}

func TestBusylightSetModeMidWriteDetachPreservesDetachedState(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	onlyA := map[BusylightTarget]bool{hsA: true}

	sender := &perTargetMockSender{
		errByTarget:  map[BusylightTarget]error{},
		blockTarget:  hsA,
		blockStarted: make(chan struct{}, 1),
		blockRelease: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(sender.blockRelease) }) }
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
	defer ctrl.Shutdown()
	defer release()

	ctrl.UpdateTargets(hsA, true, onlyA, false)
	done := make(chan error, 1)
	go func() {
		done <- ctrl.SetMode(BusylightOn)
	}()

	select {
	case <-sender.blockStarted:
	case <-time.After(time.Second):
		t.Fatal("SetMode A:ON did not start")
	}

	// All headsets detach while SetMode(BusylightOn) write is in flight.
	ctrl.MarkHeadsetsDetached()
	release()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SetMode err = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SetMode did not finish")
	}

	if ctrl.IsOn() {
		t.Fatal("SetMode completion on mismatched targetGen overwrote detached lightOn state")
	}
	if ctrl.RetryDue() {
		t.Fatal("SetMode completion cleared detached flag on targetGen mismatch")
	}
	calls, untargeted := sender.snapshot()
	if len(calls) != 1 || len(untargeted) != 0 {
		t.Fatalf("unexpected extra HID writes after detach: targeted=%+v untargeted=%v", calls, untargeted)
	}
}

func TestBusylightStaleWriteCompletionPreservesDetachFallbackBackoff(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	dongle := BusylightTarget{ID: 1, Instance: "dongle-1"}
	both := map[BusylightTarget]bool{hsA: true, dongle: true}
	onlyDongle := map[BusylightTarget]bool{dongle: true}

	sender := &perTargetMockSender{
		errByTarget:  map[BusylightTarget]error{},
		blockTarget:  hsA,
		blockStarted: make(chan struct{}, 1),
		blockRelease: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(sender.blockRelease) }) }
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
	defer ctrl.Shutdown()
	defer release()

	ctrl.UpdateTargets(hsA, true, both, false)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Slack"})
	}()

	select {
	case <-sender.blockStarted:
	case <-time.After(time.Second):
		t.Fatal("A:ON did not start")
	}

	// Headset A detaches mid-write leaving fallback dongle with 2s backoff.
	ctrl.UpdateTargets(dongle, true, onlyDongle, false)
	release()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnCallStateChange did not finish")
	}

	// Stale A:ON completion must NOT erase the 2s detach fallback delay or hammer dongle immediately.
	calls, _ := sender.snapshot()
	if len(calls) != 1 || calls[0] != (targetedCall{hsA, true}) {
		t.Fatalf("calls = %+v, want only stale [A:on] without immediate dongle write", calls)
	}
	if ctrl.RetryDue() {
		t.Fatal("RetryDue bypassed detach fallback delay after stale completion")
	}
}

func TestBusylightStaleGenWriteFailureDoesNotPenalizeNewActiveTarget(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	hsB := BusylightTarget{ID: 5, Instance: "hs-b"}
	onlyA := map[BusylightTarget]bool{hsA: true}
	onlyB := map[BusylightTarget]bool{hsB: true}

	sender := &perTargetMockSender{
		errByTarget:  map[BusylightTarget]error{hsA: errors.New("headset A detached")},
		blockTarget:  hsA,
		blockStarted: make(chan struct{}, 1),
		blockRelease: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(sender.blockRelease) }) }
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
	defer ctrl.Shutdown()
	defer release()

	ctrl.UpdateTargets(hsA, true, onlyA, false)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})
	}()

	select {
	case <-sender.blockStarted:
	case <-time.After(time.Second):
		t.Fatal("A:ON did not start")
	}

	// Headset A detaches and headset B attaches while A:ON is in flight and about to fail.
	ctrl.UpdateTargets(hsB, true, onlyB, true)
	release()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnCallStateChange did not finish")
	}

	if !ctrl.IsOn() {
		t.Fatal("new active headset B was penalized by stale A:ON failure")
	}
	calls, _ := sender.snapshot()
	if len(calls) != 2 || calls[0] != (targetedCall{hsA, true}) || calls[1] != (targetedCall{hsB, true}) {
		t.Fatalf("calls = %+v, want [A:on(fail) B:on]", calls)
	}
}

func TestBusylightPerTargetStaleBackoffDoesNotStarveOtherStaleTargets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hsA := BusylightTarget{ID: 1, Instance: "hs-a"}
		hsB := BusylightTarget{ID: 2, Instance: "hs-b"}
		hsC := BusylightTarget{ID: 3, Instance: "hs-c"}
		all := map[BusylightTarget]bool{hsA: true, hsB: true, hsC: true}

		sender := &perTargetMockSender{errByTarget: map[BusylightTarget]error{}}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		// Light A, then switch A -> B while A permanently fails OFF.
		ctrl.UpdateTargets(hsA, true, all, false)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Discord"})
		sender.mu.Lock()
		sender.errByTarget[hsA] = errors.New("headset A wedged")
		sender.mu.Unlock()
		ctrl.UpdateTargets(hsB, true, all, true)
		ctrl.Sync()

		// 500ms later (A is still in 2s backoff), switch B -> C:
		// B:OFF must still run immediately and C:ON must succeed without hammering A.
		time.Sleep(500 * time.Millisecond)
		if !ctrl.UpdateTargets(hsC, true, all, true) {
			t.Fatal("expected immediate sync when switching B -> C")
		}
		ctrl.Sync()

		calls, _ := sender.snapshot()
		want := []targetedCall{
			{hsA, true},
			{hsA, false}, // failed once -> backed off for 2s
			{hsB, true},
			{hsB, false}, // cleaned up despite A being backed off
			{hsC, true},
		}
		if len(calls) != len(want) {
			t.Fatalf("calls = %+v, want %+v", calls, want)
		}
		for i := range want {
			if calls[i] != want[i] {
				t.Fatalf("calls[%d] = %+v, want %+v (all=%+v)", i, calls[i], want[i], calls)
			}
		}
	})
}

func TestBusylightUntargetedWriteDuringEmptyResolverDiscoveryPreservedAndCleared(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}

	t.Run("shutdown-clears-untargeted-write-after-empty-init", func(t *testing.T) {
		sender := &perTargetMockSender{errByTarget: map[BusylightTarget]error{}}
		ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})

		// Resolver initialized with 0 devices (hasTargetTrack=true, hasTarget=false, detached=true).
		ctrl.UpdateTargets(BusylightTarget{}, false, nil, false)
		if err := ctrl.SetMode(BusylightOn); err != nil {
			t.Fatal(err)
		}
		ctrl.Shutdown()

		_, untargeted := sender.snapshot()
		if len(untargeted) != 2 || !untargeted[0] || untargeted[1] {
			t.Fatalf("untargeted calls = %v, want [true false]", untargeted)
		}
	})

	t.Run("first-discovered-target-preserves-untargeted-light", func(t *testing.T) {
		sender := &perTargetMockSender{errByTarget: map[BusylightTarget]error{}}
		ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
		defer ctrl.Shutdown()

		ctrl.UpdateTargets(BusylightTarget{}, false, nil, false)
		if err := ctrl.SetMode(BusylightOn); err != nil {
			t.Fatal(err)
		}
		if !ctrl.UpdateTargets(hsA, true, map[BusylightTarget]bool{hsA: true}, false) {
			t.Fatal("first active target after empty init did not bind untargeted ON immediately")
		}
		if !ctrl.IsOn() {
			t.Fatal("lightOn was wiped to false when first target appeared after empty init")
		}
		ctrl.Sync()
		calls, _ := sender.snapshot()
		if len(calls) != 1 || calls[0] != (targetedCall{hsA, true}) {
			t.Fatalf("targeted calls = %+v, want [hs-a:on]", calls)
		}
	})
}

func TestBusylightInFlightStaleCleanupDoesNotCancelActiveHoldoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hsA := BusylightTarget{ID: 1, Instance: "hs-a"}
		hsB := BusylightTarget{ID: 2, Instance: "hs-b"}
		both := map[BusylightTarget]bool{hsA: true, hsB: true}

		sender := &perTargetMockSender{
			errByTarget:  map[BusylightTarget]error{},
			blockTarget:  hsA,
			blockOff:     true,
			blockStarted: make(chan struct{}, 1),
		}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		// Light A, switch to B (A:OFF fails once -> B:ON succeeds,
		// then after 2s retry A:OFF starts and blocks while B is lit).
		ctrl.UpdateTargets(hsA, true, both, false)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Slack"})
		sender.mu.Lock()
		sender.errByTarget[hsA] = errors.New("temporary busy")
		sender.mu.Unlock()
		ctrl.UpdateTargets(hsB, true, both, true)
		ctrl.Sync()
		if !ctrl.IsOn() {
			t.Fatal("headset B should be ON")
		}

		// Arm blocking on the second A:OFF attempt after 2s backoff.
		blockRelease := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(blockRelease) }) }
		defer release()
		sender.mu.Lock()
		delete(sender.errByTarget, hsA)
		sender.blockedOnce = false
		sender.blockRelease = blockRelease
		sender.mu.Unlock()

		time.Sleep(2 * time.Second)
		syncDone := make(chan struct{})
		go func() {
			defer close(syncDone)
			ctrl.Sync()
		}()
		<-sender.blockStarted

		// Call ends on active headset B while stale A:OFF is in flight:
		// must arm the 4s holdoff instead of immediately turning B off!
		if ctrl.UpdateCallState(pipewire.CallState{InCall: false}) {
			t.Fatal("stale A:OFF in flight cancelled active headset B call-end holdoff")
		}
		release()
		<-syncDone

		time.Sleep(DefaultBusylightHoldoff - time.Second)
		synctest.Wait()
		if !ctrl.IsOn() {
			t.Fatal("headset B turned OFF before 4s holdoff expired")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if ctrl.IsOn() {
			t.Fatal("headset B did not turn OFF after 4s holdoff expired")
		}
	})
}

func TestBusylightManualOnMidWriteDetachPreservesFallbackBackoff(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	dongle := BusylightTarget{ID: 1, Instance: "dongle-1"}
	both := map[BusylightTarget]bool{hsA: true, dongle: true}
	onlyDongle := map[BusylightTarget]bool{dongle: true}

	sender := &perTargetMockSender{
		errByTarget:  map[BusylightTarget]error{},
		blockTarget:  hsA,
		blockStarted: make(chan struct{}, 1),
		blockRelease: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(sender.blockRelease) }) }
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
	defer ctrl.Shutdown()
	defer release()

	// Start idle (desiredOn=false) with hsA + dongle, then invoke manual SetMode(On).
	ctrl.UpdateTargets(hsA, true, both, false)
	done := make(chan error, 1)
	go func() {
		done <- ctrl.SetMode(BusylightOn)
	}()

	select {
	case <-sender.blockStarted:
	case <-time.After(time.Second):
		t.Fatal("SetMode A:ON did not start")
	}

	// Headset A detaches mid-write leaving already-present fallback dongle.
	ctrl.UpdateTargets(dongle, true, onlyDongle, false)
	release()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SetMode err = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SetMode did not finish")
	}

	calls, _ := sender.snapshot()
	if len(calls) != 1 || calls[0] != (targetedCall{hsA, true}) {
		t.Fatalf("calls = %+v, want only [A:on] without bypassing 2s fallback backoff", calls)
	}
	if ctrl.RetryDue() {
		t.Fatal("manual ON bypassed 2s detach fallback backoff")
	}
}

func TestBusylightStaleOffCompletingAfterFallbackClearsLightOnAndReconciles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dongle := BusylightTarget{ID: 1, Instance: "dongle-1"}
		hsH := BusylightTarget{ID: 2, Instance: "hs-h"}
		onlyDongle := map[BusylightTarget]bool{dongle: true}
		both := map[BusylightTarget]bool{dongle: true, hsH: true}

		sender := &perTargetMockSender{
			errByTarget:  map[BusylightTarget]error{},
			blockTarget:  dongle,
			blockOff:     true,
			blockStarted: make(chan struct{}, 1),
		}
		ctrl := NewBusylightController(sender)
		defer ctrl.Shutdown()

		// Dongle D is lit during active call.
		ctrl.UpdateTargets(dongle, true, onlyDongle, false)
		ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Zoom"})
		if !ctrl.IsOn() {
			t.Fatal("dongle D should be ON")
		}

		// Headset H attaches: D:OFF fails once (backed off 2s), H:ON succeeds.
		sender.mu.Lock()
		sender.errByTarget[dongle] = errors.New("dongle busy")
		sender.mu.Unlock()
		ctrl.UpdateTargets(hsH, true, both, true)
		ctrl.Sync()

		// Arm blocking on the D:OFF retry at 2s.
		blockRelease := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(blockRelease) }) }
		defer release()
		sender.mu.Lock()
		delete(sender.errByTarget, dongle)
		sender.blockedOnce = false
		sender.blockRelease = blockRelease
		sender.mu.Unlock()

		time.Sleep(2 * time.Second)
		syncDone := make(chan struct{})
		go func() {
			defer close(syncDone)
			ctrl.Sync()
		}()
		<-sender.blockStarted

		// While D:OFF is in flight, headset H detaches so D becomes the active fallback.
		// UpdateTargets restores lightOn = litTargets[D] (true); then D:OFF completes.
		ctrl.UpdateTargets(dongle, true, onlyDongle, false)
		release()
		<-syncDone

		// D:OFF completion must have cleared lightOn and immediately reconciled D:ON
		// so dongle D is physically ON instead of stuck physically OFF while reporting ON.
		if !ctrl.IsOn() {
			t.Fatal("active fallback dongle D did not reconcile back ON after in-flight D:OFF completed")
		}
		calls, _ := sender.snapshot()
		want := []targetedCall{
			{dongle, true},
			{dongle, false}, // failed once
			{hsH, true},
			{dongle, false}, // stale retry completed after H detached
			{dongle, true},  // reconciled back ON!
		}
		if len(calls) != len(want) {
			t.Fatalf("calls = %+v, want %+v", calls, want)
		}
		for i := range want {
			if calls[i] != want[i] {
				t.Fatalf("calls[%d] = %+v, want %+v (all=%+v)", i, calls[i], want[i], calls)
			}
		}
	})
}

func TestBusylightUntargetedOnDuringFirstDiscoveryStillTurnsOffWhenCallEnds(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	onlyA := map[BusylightTarget]bool{hsA: true}

	blockRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(blockRelease) }) }
	sender := &perTargetMockSender{
		errByTarget:     map[BusylightTarget]error{},
		blockUntargeted: true,
		blockStarted:    make(chan struct{}, 1),
		blockRelease:    blockRelease,
	}
	ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
	defer ctrl.Shutdown()
	defer release()

	// Empty BusylightTargetResolver init (hasTargetTrack=true, hasTarget=false, detached=true),
	// manual Off mode, and an active call.
	ctrl.UpdateTargets(BusylightTarget{}, false, nil, false)
	if err := ctrl.SetMode(BusylightOff); err != nil {
		t.Fatal(err)
	}
	ctrl.UpdateCallState(pipewire.CallState{InCall: true, AppName: "Teams"})

	// Switch to Auto: starts untargeted SetBusylight(true) which lights newly plugged-in A.
	done := make(chan error, 1)
	go func() {
		done <- ctrl.SetMode(BusylightAuto)
	}()

	select {
	case <-sender.blockStarted:
	case <-time.After(time.Second):
		t.Fatal("untargeted SetBusylight(true) did not start")
	}

	// Before untargeted ON returns, watchState discovers A (bumping targetGen) and the call ends.
	ctrl.UpdateTargets(hsA, true, onlyA, true)
	ctrl.UpdateCallState(pipewire.CallState{InCall: false})
	release()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SetMode(Auto) err = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SetMode(Auto) did not finish")
	}

	if ctrl.IsOn() {
		t.Fatal("light remained ON after call ended during first-discovery untargeted ON")
	}
	calls, untargeted := sender.snapshot()
	if len(untargeted) != 2 || untargeted[0] || !untargeted[1] {
		t.Fatalf("untargeted calls = %v, want [false(manual-off) true(auto-on)]", untargeted)
	}
	if len(calls) != 1 || calls[0] != (targetedCall{hsA, false}) {
		t.Fatalf("targeted calls = %+v, want [hs-a:off] cleanup", calls)
	}
}

func TestBusylightUntargetedFirstDiscoveryTracksLitTargetAcrossSwitchAfterTransientOffFailure(t *testing.T) {
	hsA := BusylightTarget{ID: 2, Instance: "hs-a"}
	hsB := BusylightTarget{ID: 5, Instance: "hs-b"}
	onlyA := map[BusylightTarget]bool{hsA: true}
	both := map[BusylightTarget]bool{hsA: true, hsB: true}

	t.Run("mid-write-discovery", func(t *testing.T) {
		blockRelease := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(blockRelease) }) }
		sender := &perTargetMockSender{
			errByTarget:     map[BusylightTarget]error{hsA: errors.New("transient A busy")},
			blockUntargeted: true,
			blockStarted:    make(chan struct{}, 1),
			blockRelease:    blockRelease,
		}
		ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
		defer ctrl.Shutdown()
		defer release()

		ctrl.UpdateTargets(BusylightTarget{}, false, nil, false)
		if err := ctrl.SetMode(BusylightOff); err != nil {
			t.Fatal(err)
		}
		ctrl.UpdateCallState(pipewire.CallState{InCall: true, AppName: "Teams"})

		done := make(chan error, 1)
		go func() {
			done <- ctrl.SetMode(BusylightAuto)
		}()
		<-sender.blockStarted

		// Discover A and end call before untargeted ON returns; A:OFF transiently fails.
		ctrl.UpdateTargets(hsA, true, onlyA, true)
		ctrl.UpdateCallState(pipewire.CallState{InCall: false})
		release()
		if err := <-done; err == nil {
			t.Fatal("expected transient A:OFF reconcile error")
		}

		// User switches to B while A recovers: stale cleanup must still send A:OFF.
		sender.mu.Lock()
		delete(sender.errByTarget, hsA)
		sender.mu.Unlock()
		if !ctrl.UpdateTargets(hsB, true, both, true) {
			t.Fatal("expected immediate stale cleanup sync for A when switching to B")
		}
		ctrl.Sync()

		calls, _ := sender.snapshot()
		if len(calls) != 2 || calls[0] != (targetedCall{hsA, false}) || calls[1] != (targetedCall{hsA, false}) {
			t.Fatalf("calls = %+v, want [hs-a:off(fail) hs-a:off(cleanup)]", calls)
		}
	})

	t.Run("post-write-update-targets", func(t *testing.T) {
		sender := &perTargetMockSender{
			errByTarget: map[BusylightTarget]error{hsA: errors.New("transient A busy")},
		}
		ctrl := NewBusylightControllerWithOptions(sender, BusylightOptions{Holdoff: 0})
		defer ctrl.Shutdown()

		// Untargeted ON succeeds before discovery, then call ends and A is discovered.
		ctrl.UpdateTargets(BusylightTarget{}, false, nil, false)
		if err := ctrl.SetMode(BusylightOn); err != nil {
			t.Fatal(err)
		}
		ctrl.mu.Lock()
		ctrl.mode = BusylightAuto
		ctrl.desiredOn = false
		ctrl.mu.Unlock()

		if !ctrl.UpdateTargets(hsA, true, onlyA, false) {
			t.Fatal("expected immediate sync to turn off preserved untargeted light on A")
		}
		ctrl.Sync() // A:OFF fails transiently

		// Switch to B while A recovers: A must remain tracked in litTargets and get turned OFF.
		sender.mu.Lock()
		delete(sender.errByTarget, hsA)
		sender.mu.Unlock()
		if !ctrl.UpdateTargets(hsB, true, both, true) {
			t.Fatal("expected stale cleanup sync for A after switching to B")
		}
		ctrl.Sync()

		calls, _ := sender.snapshot()
		if len(calls) != 2 || calls[0] != (targetedCall{hsA, false}) || calls[1] != (targetedCall{hsA, false}) {
			t.Fatalf("calls = %+v, want [hs-a:off(fail) hs-a:off(cleanup)]", calls)
		}
	})
}
