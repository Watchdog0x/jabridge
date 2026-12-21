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
	sender := &mockSender{}
	ctrl := NewBusylightController(sender)

	// No-op when light is already off.
	ctrl.Shutdown()
	if len(sender.calls) != 0 {
		t.Fatalf("shutdown sent command while light was off: %v", sender.calls)
	}

	// Turns off when light is on.
	if err := ctrl.SetMode(BusylightOn); err != nil {
		t.Fatal(err)
	}
	ctrl.Shutdown()
	if ctrl.IsOn() {
		t.Fatal("light remained on after shutdown")
	}
	if len(sender.calls) != 2 || !sender.calls[0] || sender.calls[1] {
		t.Fatalf("sender calls = %v, want [true false]", sender.calls)
	}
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
	defer ctrl.Shutdown()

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

	// Brief call ends while the initial ON write is still in flight.
	ctrl.UpdateCallState(pipewire.CallState{InCall: false})
	close(sender.release)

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
