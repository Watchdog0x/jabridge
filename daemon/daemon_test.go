package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

// nilAPI is a minimal API implementation for lifecycle tests.
type nilAPI struct{}

func (n *nilAPI) ListDevices() []ipc.DeviceInfo          { return nil }
func (n *nilAPI) GetBattery() (*ipc.BatteryInfo, error)  { return nil, nil }
func (n *nilAPI) GetFirmware() string                    { return "" }
func (n *nilAPI) GetFeatures() ipc.FeatureInfo           { return ipc.FeatureInfo{} }
func (n *nilAPI) GetPairingList() []ipc.PairedDeviceInfo { return nil }
func (n *nilAPI) GetSearchList() []ipc.PairedDeviceInfo  { return nil }
func (n *nilAPI) SearchNewDevices() error                { return nil }
func (n *nilAPI) ConnectSearchDevice(int) error          { return nil }
func (n *nilAPI) ConnectRememberedDevice(int) error      { return nil }
func (n *nilAPI) DisconnectRememberedDevice(int) error   { return nil }
func (n *nilAPI) ForgetRememberedDevice(int) error       { return nil }
func (n *nilAPI) SetBTPairing(bool) error                { return nil }
func (n *nilAPI) GetAutoPairing() (bool, error)          { return false, nil }
func (n *nilAPI) SetAutoPairing(bool) error              { return nil }
func (n *nilAPI) FactoryReset() error                    { return nil }
func (n *nilAPI) SetBusylightMode(string) error          { return nil }
func (n *nilAPI) GetBusylightMode() string               { return "off" }
func (n *nilAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	return nil, nil
}
func (n *nilAPI) SetSetting(device, key, value string) (ipc.SettingInfo, error) {
	return ipc.SettingInfo{Device: device, Key: key, Value: value}, nil
}
func (n *nilAPI) SelectDevice(uint16) error { return nil }
func (n *nilAPI) Shutdown() error           { return nil }

type boundSettingTestAPI struct {
	nilAPI
	called   bool
	target   ipc.SettingTarget
	previous string
}

func (a *boundSettingTestAPI) SetSettingTarget(device, key, value string, target ipc.SettingTarget, previous string) (ipc.SettingInfo, error) {
	a.called = true
	a.target = target
	a.previous = previous
	return ipc.SettingInfo{Device: device, Key: key, Value: value}, nil
}

func TestServiceWrapperForwardsDeviceBoundSettings(t *testing.T) {
	inner := &boundSettingTestAPI{}
	var wrapped ipc.API = &busylightAPI{API: inner}
	bound, ok := wrapped.(ipc.TargetedSettingsAPI)
	if !ok {
		t.Fatal("service wrapper hid bound settings capability")
	}
	target := ipc.SettingTarget{ID: 7, Instance: "attachment"}
	result, err := bound.SetSettingTarget("headset", "device-name", "New", target, "Old")
	if err != nil || !inner.called || inner.target != target || inner.previous != "Old" || result.Value != "New" {
		t.Fatal(result, err, inner)
	}
	unsupported := &busylightAPI{API: &nilAPI{}}
	if _, err := unsupported.SetSettingTarget("headset", "device-name", "New", target, "Old"); err == nil {
		t.Fatal("bound edit fell back to unbound method")
	}
}

type clockWrapperTestAPI struct {
	nilAPI
	readCalls int
	syncCalls int
}

func (a *clockWrapperTestAPI) GetDeviceClock(*uint16) (ipc.ClockInfo, error) {
	a.readCalls++
	return ipc.ClockInfo{PID: 0x1142, Address: 3, Time: "2026-12-08 23:45:10", DayOfWeek: 2, Weekday: "Tuesday"}, nil
}

func (a *clockWrapperTestAPI) SyncDeviceClock(*uint16) (ipc.ClockSyncResult, error) {
	a.syncCalls++
	return ipc.ClockSyncResult{PID: 0x1142, Address: 3, Verified: true}, nil
}

func TestServiceWrapperForwardsClockAPI(t *testing.T) {
	inner := &clockWrapperTestAPI{}
	var wrapped ipc.API = &busylightAPI{API: inner}
	clockAPI, ok := wrapped.(ipc.ClockAPI)
	if !ok {
		t.Fatal("service wrapper hid ClockAPI capability")
	}
	info, err := clockAPI.GetDeviceClock(nil)
	if err != nil || inner.readCalls != 1 || info.Address != 3 {
		t.Fatalf("GetDeviceClock = %+v, err=%v, calls=%d", info, err, inner.readCalls)
	}
	result, err := clockAPI.SyncDeviceClock(nil)
	if err != nil || inner.syncCalls != 1 || !result.Verified {
		t.Fatalf("SyncDeviceClock = %+v, err=%v, calls=%d", result, err, inner.syncCalls)
	}
	unsupported := &busylightAPI{API: &nilAPI{}}
	if _, err := unsupported.GetDeviceClock(nil); err == nil {
		t.Fatal("clock read succeeded without inner ClockAPI")
	}
	if _, err := unsupported.SyncDeviceClock(nil); err == nil {
		t.Fatal("clock sync succeeded without inner ClockAPI")
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.SocketPath == "" {
		t.Fatal("SocketPath is empty")
	}
	if cfg.PIDPath == "" {
		t.Fatal("PIDPath is empty")
	}
	if !filepath.IsAbs(cfg.SocketPath) {
		t.Errorf("SocketPath not absolute: %s", cfg.SocketPath)
	}
}

func TestCheckExistingPID_NoPIDFile(t *testing.T) {
	err := checkExistingPID("/tmp/jabridge-test-nonexistent.pid")
	if err != nil {
		t.Fatalf("expected nil for missing PID file, got: %v", err)
	}
}

func TestCheckExistingPID_StalePID(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "test.pid")
	// Write a PID that doesn't exist (99999999)
	if err := os.WriteFile(pidFile, []byte("99999999"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := checkExistingPID(pidFile)
	if err != nil {
		t.Fatalf("expected nil for stale PID, got: %v", err)
	}
}

func TestCheckExistingPID_LivePID(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "test.pid")
	// Write our own PID — should detect as running
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	err := checkExistingPID(pidFile)
	if err == nil {
		t.Fatal("expected error for live PID, got nil")
	}
}

func TestConnectionResponse(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	_, stopPoll := context.WithCancel(context.Background())
	d := &Daemon{
		cfg:       Config{SocketPath: sockPath},
		listener:  ln,
		stopPoll:  stopPoll,
		done:      make(chan struct{}),
		api:       &nilAPI{},
		connSlots: make(chan struct{}, 4),
	}
	go d.acceptLoop()
	defer func() { _ = d.listener.Close() }()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	// Send a JSON-RPC request
	if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"version"}` + "\n")); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 512)
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	resp := string(buf[:n])
	if len(resp) == 0 {
		t.Fatal("empty response")
	}
	if resp[0] != '{' {
		t.Errorf("response not JSON: %q", resp)
	}
}

func TestCreatePIDFileIsPrivateAndExclusive(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "jabridge.pid")
	if err := createPIDFile(pidPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(pidPath) })
	info, err := os.Stat(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("PID mode = %o, want 600", got)
	}
	if err := createPIDFile(pidPath); err == nil {
		t.Fatal("second daemon acquired an active PID file")
	}
}

func TestCreatePIDFileRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	pidPath := filepath.Join(dir, "jabridge.pid")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, pidPath); err != nil {
		t.Fatal(err)
	}
	if err := createPIDFile(pidPath); err == nil {
		t.Fatal("PID symlink was accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep" {
		t.Fatalf("symlink target changed to %q", data)
	}
}

func TestRunCreatesPrivateSocketAndStopsWithContext(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		SocketPath:      filepath.Join(dir, "jabridge.sock"),
		PIDPath:         filepath.Join(dir, "jabridge.pid"),
		MaxConnections:  2,
		IdleTimeout:     time.Second,
		DisablePipeWire: true,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, cfg, func(pollContext context.Context) {
			<-pollContext.Done()
		}, &nilAPI{})
	}()

	deadline := time.Now().Add(time.Second)
	for {
		info, err := os.Stat(cfg.SocketPath)
		if err == nil {
			if got := info.Mode().Perm(); got != 0o600 {
				t.Fatalf("socket mode = %o, want 600", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("socket was not created: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("daemon did not stop after context cancellation")
	}
	if _, err := os.Stat(cfg.SocketPath); !os.IsNotExist(err) {
		t.Fatalf("socket remains after shutdown: %v", err)
	}
}

func TestConnectionLimitRejectsExcessClient(t *testing.T) {
	dir := t.TempDir()
	socketPath := filepath.Join(dir, "limited.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	_, stopPoll := context.WithCancel(context.Background())
	daemon := &Daemon{
		cfg:       Config{SocketPath: socketPath, IdleTimeout: time.Second},
		listener:  listener,
		stopPoll:  stopPoll,
		done:      make(chan struct{}),
		api:       &nilAPI{},
		connSlots: make(chan struct{}, 1),
	}
	go daemon.acceptLoop()
	first, err := net.Dial("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	deadline := time.Now().Add(time.Second)
	for len(daemon.connSlots) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("first client did not occupy a connection slot")
		}
		time.Sleep(time.Millisecond)
	}
	second, err := net.Dial("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if err := second.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 1)
	if _, err := second.Read(buffer); err == nil {
		t.Fatal("excess client was not closed")
	}
	_ = first.Close()
	daemon.Stop()
}

func TestPublishDeviceChangesEmitsAttachDetachAndBattery(t *testing.T) {
	bus := ipc.NewEventBus()
	events, cancel := bus.Subscribe()
	defer cancel()
	previous := map[uint16]ipc.DeviceInfo{
		1: {ID: 1, Name: "Old", PID: 1},
		2: {ID: 2, Name: "Battery", PID: 2, Battery: &ipc.BatteryInfo{Level: 40}},
	}
	current := map[uint16]ipc.DeviceInfo{
		2: {ID: 2, Name: "Battery", PID: 2, Battery: &ipc.BatteryInfo{Level: 41}},
		3: {ID: 3, Name: "New", PID: 3},
	}
	publishDeviceChanges(bus, previous, current)
	want := map[string]bool{
		"device.attached":       true,
		"device.detached":       true,
		"device.battery.update": true,
	}
	for range 3 {
		select {
		case event := <-events:
			delete(want, event.Method)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for state notification")
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing notifications: %v", want)
	}
}

func TestDaemonBusylightStatusAndShutdownTurnsLightOff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sender := &mockSender{}
	cfg := DefaultConfig()
	cfg.DisablePipeWire = true
	cfg.BusylightSender = sender
	cfg.SocketPath = filepath.Join(t.TempDir(), "busylight.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"

	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, &nilAPI{})
	}()

	dialCtx, stopDial := context.WithTimeout(context.Background(), 2*time.Second)
	client, err := ipc.DialWithRetry(dialCtx, cfg.SocketPath)
	stopDial()
	if err != nil {
		t.Fatalf("dial daemon: %v", err)
	}

	callCtx, stopCall := context.WithTimeout(context.Background(), 2*time.Second)
	var status ipc.BusylightStatus
	err = client.Call(callCtx, "device.busylight", map[string]string{"mode": "on"}, &status)
	stopCall()
	if err != nil {
		t.Fatalf("device.busylight on failed: %v", err)
	}
	if status.Mode != "on" || !status.Active || !status.On || status.InCall {
		t.Fatalf("unexpected busylight status: %+v", status)
	}
	_ = client.Close()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not shut down")
	}
	if len(sender.calls) != 2 || !sender.calls[0] || sender.calls[1] {
		t.Fatalf("busylight sender calls = %v, want [true false] (turn off on graceful shutdown)", sender.calls)
	}
}

func TestDaemonIdleAudioThrottlesWithConnectedHeadsetWhenButtonsOff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	api := &identityLifecycleAPI{
		firstRead: make(chan struct{}),
		devices: []ipc.DeviceInfo{
			{ID: 1, Instance: "hs-1", PID: 0x24b9, Name: "Jabra Evolve2 85", IsDongle: false, Connection: "usb", Selected: true},
		},
	}
	var snapCalls atomic.Int32
	firstSnap := make(chan struct{})
	var firstSnapOnce atomic.Bool
	watchReady := make(chan struct{})

	cfg := DefaultConfig()
	cfg.SocketPath = filepath.Join(t.TempDir(), "idle-headset.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"
	cfg.SoundBackend = pipewire.SoundBackend{
		Snapshot: func(context.Context) (*pipewire.Snapshot, error) {
			snapCalls.Add(1)
			if firstSnapOnce.CompareAndSwap(false, true) {
				close(firstSnap)
			}
			return &pipewire.Snapshot{Nodes: []pipewire.Node{{
				ID:    1,
				State: "suspended",
				Props: pipewire.NodeProps{
					MediaClass:      "Audio/Sink",
					VendorID:        "0x0b0e",
					DeviceBus:       "usb",
					NodeDescription: "Jabra Evolve2 85",
				},
			}}}, nil
		},
		Command: func(context.Context, ...string) (string, error) { return "Volume: 0.50", nil },
		Watch: func(ctx context.Context, _ func(), onState func(bool)) {
			onState(true)
			close(watchReady)
			<-ctx.Done()
		},
	}

	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, api) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	for _, ch := range []<-chan struct{}{firstSnap, watchReady} {
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("daemon sound watcher did not start")
		}
	}

	// Wait past two 2s ticks: with a connected headset and buttons off, idle audio
	// must stay throttled to 30s instead of polling every 2s.
	time.Sleep(4500 * time.Millisecond)
	if got := snapCalls.Load(); got != 1 {
		t.Fatalf("idle daemon with connected headset took %d snapshots over 4.5s, want 1", got)
	}
}

func TestDaemonBusylightResyncsOnHeadsetAttach(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	api := &identityLifecycleAPI{
		firstRead: make(chan struct{}),
		devices: []ipc.DeviceInfo{
			{ID: 1, Instance: "dongle-1", PID: 0x24c8, Name: "Jabra Link 380", IsDongle: true, Connection: "usb", Selected: true},
		},
	}
	sender := &mockSender{}
	cfg := DefaultConfig()
	cfg.DisablePipeWire = true
	cfg.BusylightSender = sender
	cfg.SocketPath = filepath.Join(t.TempDir(), "busylight-attach.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"

	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, api) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	dialCtx, stopDial := context.WithTimeout(ctx, 2*time.Second)
	client, err := ipc.DialWithRetry(dialCtx, cfg.SocketPath)
	stopDial()
	if err != nil {
		t.Fatalf("dial daemon: %v", err)
	}
	defer func() { _ = client.Close() }()

	select {
	case <-api.firstRead:
	case <-ctx.Done():
		t.Fatal("watchState did not read initial devices")
	}

	// Turn busylight ON manually.
	var status ipc.BusylightStatus
	if err := client.Call(ctx, "device.busylight", map[string]string{"mode": "on"}, &status); err != nil {
		t.Fatalf("set busylight on: %v", err)
	}
	if len(sender.snapshot()) != 1 {
		t.Fatalf("calls after manual on = %v, want [true]", sender.snapshot())
	}

	// Simulate wireless headset attaching behind the dongle: watchState must
	// trigger busylight re-apply automatically.
	api.mu.Lock()
	api.devices = append(api.devices, ipc.DeviceInfo{
		ID: 2, Instance: "hs-1", PID: 0x24b9, ParentID: 1, Name: "Jabra Evolve2 85",
		IsDongle: false, Connection: "dongle", Selected: true,
	})
	api.mu.Unlock()

	deadline := time.Now().Add(3 * time.Second)
	for len(sender.snapshot()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("busylight did not re-apply on headset attach: calls=%v", sender.snapshot())
		}
		time.Sleep(25 * time.Millisecond)
	}
	if calls := sender.snapshot(); !calls[1] {
		t.Fatalf("re-applied call was %v, want true", calls)
	}
}

func TestBusylightEffectiveTargetAndDetachPolicy(t *testing.T) {
	dongleA := ipc.DeviceInfo{ID: 1, Instance: "d-a", IsDongle: true, Selected: true}
	dongleB := ipc.DeviceInfo{ID: 2, Instance: "d-b", IsDongle: true, Selected: false}
	hsA := ipc.DeviceInfo{ID: 3, Instance: "h-a", IsDongle: false, Selected: true}
	hsB := ipc.DeviceInfo{ID: 4, Instance: "h-b", IsDongle: false, Selected: false}

	// Selected headset wins over unselected headset and dongles.
	devs := indexDevices([]ipc.DeviceInfo{dongleA, hsA, hsB})
	got, ok := effectiveBusylightTarget(devs)
	if !ok || got != (BusylightTarget{ID: 3, Instance: "h-a"}) {
		t.Fatalf("effective target = %+v, ok=%v, want h-a", got, ok)
	}

	// Switching dongle selection when only dongles are present counts as reattach.
	prevDongles := indexDevices([]ipc.DeviceInfo{dongleA, dongleB})
	prevDongleTarget, hasPrevDongle := effectiveBusylightTarget(prevDongles)
	dongleAOff := dongleA
	dongleAOff.Selected = false
	dongleBOn := dongleB
	dongleBOn.Selected = true
	currDongles := indexDevices([]ipc.DeviceInfo{dongleAOff, dongleBOn})
	currTarget, hasCurr := effectiveBusylightTarget(currDongles)
	if !hasCurr || currTarget.Instance != "d-b" {
		t.Fatalf("selected dongle target = %+v, want d-b", currTarget)
	}
	if !busylightTargetReattached(prevDongles, currDongles, prevDongleTarget, hasPrevDongle, currTarget, hasCurr, busylightReachableTargets(currDongles)) {
		t.Fatal("dongle selection switch was not detected as target change")
	}

	// Unrelated device attaching while effective headset stays unchanged must NOT count as reattach.
	withHS := indexDevices([]ipc.DeviceInfo{dongleA, hsA})
	withHSAndExtraDongle := indexDevices([]ipc.DeviceInfo{dongleA, dongleB, hsA})
	hsTarget, hasHS := effectiveBusylightTarget(withHS)
	hsTargetAfter, hasHSAfter := effectiveBusylightTarget(withHSAndExtraDongle)
	if busylightTargetReattached(withHS, withHSAndExtraDongle, hsTarget, hasHS, hsTargetAfter, hasHSAfter, busylightReachableTargets(withHSAndExtraDongle)) {
		t.Fatal("unrelated device attach falsely marked unchanged effective target as reattached")
	}

	// Headset detaching while its dongle remains must NOT trigger immediate reattach hammering.
	onlyDongle := indexDevices([]ipc.DeviceInfo{dongleA})
	fallbackTarget, hasFallback := effectiveBusylightTarget(onlyDongle)
	if !hasFallback || fallbackTarget.Instance != "d-a" {
		t.Fatalf("fallback target = %+v, want d-a", fallbackTarget)
	}
	if busylightTargetReattached(withHS, onlyDongle, hsTarget, hasHS, fallbackTarget, hasFallback, busylightReachableTargets(onlyDongle)) {
		t.Fatal("headset detach fallback onto already-present dongle triggered immediate reattach")
	}

	// Headset disappearing on the SAME tick a brand-new dongle attaches MUST count as reattach.
	onlyNewDongle := indexDevices([]ipc.DeviceInfo{dongleB})
	newDongleTarget, hasNewDongle := effectiveBusylightTarget(onlyNewDongle)
	if !busylightTargetReattached(withHS, onlyNewDongle, hsTarget, hasHS, newDongleTarget, hasNewDongle, busylightReachableTargets(onlyNewDongle)) {
		t.Fatal("newly attached dongle on headset-detach tick was misclassified as existing fallback")
	}

	// Zero devices remaining disables RetryDue once tracked.
	sender := &mockSender{}
	ctrl := NewBusylightController(sender)
	defer ctrl.Shutdown()
	ctrl.UpdateTargets(BusylightTarget{ID: 1, Instance: "d-a"}, true, busylightReachableTargets(onlyDongle), false)
	ctrl.UpdateCallState(pipewire.CallState{InCall: true, AppName: "Zoom"})
	ctrl.UpdateTargets(BusylightTarget{}, false, nil, false)
	if ctrl.RetryDue() {
		t.Fatal("RetryDue returned true with zero connected devices")
	}
}

type resolvingTargetedSender struct {
	mu        sync.Mutex
	active    BusylightTarget
	hasActive bool
	reachable map[BusylightTarget]bool
	calls     []targetedCall
}

func (s *resolvingTargetedSender) SetBusylight(on bool) error {
	return s.SetBusylightTarget(BusylightTarget{}, on)
}

func (s *resolvingTargetedSender) SetBusylightTarget(target BusylightTarget, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, targetedCall{target: target, on: on})
	return nil
}

func (s *resolvingTargetedSender) ResolveBusylightTargets() (BusylightTarget, bool, map[BusylightTarget]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[BusylightTarget]bool, len(s.reachable))
	for k, v := range s.reachable {
		out[k] = v
	}
	return s.active, s.hasActive, out
}

func (s *resolvingTargetedSender) snapshot() []targetedCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]targetedCall(nil), s.calls...)
}

func TestDaemonBusylightUsesTargetResolverAtStartup(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// API reports a selected BT-only headset (id=1) and a fallback USB headset (id=2);
	// resolver filters out id=1 and exposes id=2 as the sole eligible target.
	usbTarget := BusylightTarget{ID: 2, Instance: "usb-ok"}
	api := &identityLifecycleAPI{
		firstRead: make(chan struct{}),
		devices: []ipc.DeviceInfo{
			{ID: 1, Instance: "bt-only", Name: "BT Only", IsDongle: false, Selected: true},
			{ID: 2, Instance: "usb-ok", Name: "USB Headset", IsDongle: false, Selected: false},
		},
	}
	sender := &resolvingTargetedSender{
		active:    usbTarget,
		hasActive: true,
		reachable: map[BusylightTarget]bool{usbTarget: true},
	}
	cfg := DefaultConfig()
	cfg.DisablePipeWire = true
	cfg.BusylightSender = sender
	cfg.SocketPath = filepath.Join(t.TempDir(), "busylight-resolver.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"

	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, api) }()

	dialCtx, stopDial := context.WithTimeout(ctx, 2*time.Second)
	client, err := ipc.DialWithRetry(dialCtx, cfg.SocketPath)
	stopDial()
	if err != nil {
		cancel()
		<-done
		t.Fatalf("dial daemon: %v", err)
	}

	var status ipc.BusylightStatus
	if err := client.Call(ctx, "device.busylight", map[string]string{"mode": "on"}, &status); err != nil {
		_ = client.Close()
		cancel()
		<-done
		t.Fatalf("set busylight on: %v", err)
	}
	calls := sender.snapshot()
	if len(calls) != 1 || calls[0] != (targetedCall{target: usbTarget, on: true}) {
		_ = client.Close()
		cancel()
		<-done
		t.Fatalf("startup targeted write = %+v, want [%+v]", calls, targetedCall{target: usbTarget, on: true})
	}

	_ = client.Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("daemon run err = %v", err)
	}
	calls = sender.snapshot()
	if len(calls) != 2 || calls[1] != (targetedCall{target: usbTarget, on: false}) {
		t.Fatalf("shutdown targeted write = %+v, want off on %+v", calls, usbTarget)
	}
}
