package daemon

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/buttons"
	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

func TestButtonEventsTravelThroughPrivateServiceIPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := DefaultConfig()
	cfg.SocketPath = filepath.Join(t.TempDir(), "buttons.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"
	cfg.DisablePipeWire = true
	observations := make(chan buttons.Observation, 2)
	source := buttons.Source{ID: "opaque-source", PID: 0x24c7, Connection: "usb", Ready: true}
	cfg.ButtonsMonitor = func(ctx context.Context, sources func([]buttons.Source), emit func(buttons.Observation)) {
		sources([]buttons.Source{source})
		for {
			select {
			case <-ctx.Done():
				return
			case event := <-observations:
				emit(event)
			}
		}
	}
	var actions atomic.Int32
	cfg.MediaPlayPause = func(context.Context) error { actions.Add(1); return nil }
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, &nilAPI{}) }()
	call, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	client, err := ipc.DialWithRetry(call, cfg.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("service failed to stop")
		}
	})
	var state buttons.Status
	if err := client.Call(call, "buttons.status", nil, &state); err != nil || state.Mode != "off" {
		t.Fatal(state, err)
	}
	if err := client.Subscribe(call); err != nil {
		t.Fatal(err)
	}
	if err := client.Call(call, "buttons.configure", map[string]string{"mode": "play-pause"}, &state); err != nil {
		t.Fatal(err)
	}
	observations <- buttons.Observation{Source: source, Edge: buttons.Edge{Control: buttons.Control{Name: "play-pause", MusicEligible: true, Constant: true, Report: 9, Usage: 0xb0}, Pressed: true}, At: time.Now()}
	foundButton, foundSuppression := false, false
	for !foundButton || !foundSuppression {
		select {
		case event := <-client.Notifications():
			if event.Method == "device.button" {
				data, err := json.Marshal(event.Params)
				if err != nil {
					t.Fatal(err)
				}
				var button buttons.Event
				if err := json.Unmarshal(data, &button); err != nil {
					t.Fatal(err)
				}
				if button.Sequence != 1 || button.Session != state.Session || button.Name != "play-pause" || !button.Pressed {
					t.Fatal(button)
				}
				foundButton = true
			}
			if event.Method == "media.action" {
				foundSuppression = true
			}
		case <-call.Done():
			t.Fatal("missing IPC events")
		}
	}
	if actions.Load() != 0 {
		t.Fatal("missing audio/selection guard did not block playback")
	}
}

func TestDongleOnlyPlayAfterQuietGuardExpires(t *testing.T) {
	t.Parallel()
	// A live, silent subscription must stay active while music buttons keep
	// the three-second microphone quiet guard fresh.
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	cfg := DefaultConfig()
	cfg.SocketPath = filepath.Join(dir, "music.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"
	source := buttons.Source{ID: "link", PID: 0x24c8, Connection: "usb", Ready: true}
	api := &identityLifecycleAPI{firstRead: make(chan struct{}), devices: []ipc.DeviceInfo{
		{PID: source.PID, Connection: "usb", IsDongle: true, Selected: true},
	}}
	press := make(chan struct{}, 1)
	cfg.ButtonsMonitor = func(ctx context.Context, publish func([]buttons.Source), emit func(buttons.Observation)) {
		publish([]buttons.Source{source})
		select {
		case <-ctx.Done():
			return
		case <-press:
			emit(buttons.Observation{Source: source, At: time.Now(), Edge: buttons.Edge{
				Control: buttons.Control{Name: "play-pause", MusicEligible: true}, Pressed: true,
			}})
		}
		<-ctx.Done()
	}
	var snapCalls atomic.Int32
	cfg.SoundBackend.Snapshot = func(context.Context) (*pipewire.Snapshot, error) {
		snapCalls.Add(1)
		return &pipewire.Snapshot{Nodes: []pipewire.Node{{ID: 1, State: "suspended", Props: pipewire.NodeProps{
			MediaClass: "Audio/Source", VendorID: "0x0b0e", DeviceBus: "usb", NodeDescription: "Jabra Link 380",
		}}}}, nil
	}
	cfg.SoundBackend.Command = func(context.Context, ...string) (string, error) { return "Volume: 0.50", nil }
	var watchActive atomic.Bool
	watchStarted := make(chan struct{})
	cfg.SoundBackend.Watch = func(ctx context.Context, _ func(), onState func(bool)) {
		watchActive.Store(true)
		onState(true)
		close(watchStarted)
		<-ctx.Done()
		watchActive.Store(false)
	}
	played := make(chan struct{}, 1)
	cfg.MediaPlayPause = func(context.Context) error { played <- struct{}{}; return nil }
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, api) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client, err := ipc.DialWithRetry(ctx, cfg.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Errorf("close button IPC client: %v", err)
		}
	}()
	select {
	case <-watchStarted:
	case <-ctx.Done():
		t.Fatal("sound watcher did not start")
	}
	var state buttons.Status
	if err := client.Call(ctx, "buttons.configure", map[string]string{"mode": "play-pause"}, &state); err != nil {
		t.Fatal(err)
	}
	beforeSleep := snapCalls.Load()
	time.Sleep(3500 * time.Millisecond)
	if !watchActive.Load() {
		t.Fatal("silent sound watch subscription did not stay active")
	}
	if snapCalls.Load() <= beforeSleep {
		t.Fatalf("sound snapshots did not refresh while play-pause was enabled (before=%d after=%d)", beforeSleep, snapCalls.Load())
	}
	press <- struct{}{}
	select {
	case <-played:
	case <-ctx.Done():
		t.Fatal("play/pause suppressed after idle with a selected Link 380 and quiet microphone")
	}
}

func TestEnableMusicButtonsFromIdleWorksImmediately(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	cfg := DefaultConfig()
	cfg.SocketPath = filepath.Join(dir, "music-immediate.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"
	source := buttons.Source{ID: "link", PID: 0x24c8, Connection: "usb", Ready: true}
	api := &identityLifecycleAPI{firstRead: make(chan struct{}), devices: []ipc.DeviceInfo{
		{PID: source.PID, Connection: "usb", IsDongle: true, Selected: true},
	}}
	press := make(chan struct{}, 1)
	cfg.ButtonsMonitor = func(ctx context.Context, publish func([]buttons.Source), emit func(buttons.Observation)) {
		publish([]buttons.Source{source})
		select {
		case <-ctx.Done():
			return
		case <-press:
			emit(buttons.Observation{Source: source, At: time.Now(), Edge: buttons.Edge{
				Control: buttons.Control{Name: "play-pause", MusicEligible: true}, Pressed: true,
			}})
		}
		<-ctx.Done()
	}
	var snapCalls atomic.Int32
	var firstSnapOnce sync.Once
	firstSnap := make(chan struct{})
	cfg.SoundBackend.Snapshot = func(context.Context) (*pipewire.Snapshot, error) {
		snapCalls.Add(1)
		firstSnapOnce.Do(func() { close(firstSnap) })
		return &pipewire.Snapshot{Nodes: []pipewire.Node{{ID: 1, State: "suspended", Props: pipewire.NodeProps{
			MediaClass: "Audio/Source", VendorID: "0x0b0e", DeviceBus: "usb", NodeDescription: "Jabra Link 380",
		}}}}, nil
	}
	cfg.SoundBackend.Command = func(context.Context, ...string) (string, error) { return "Volume: 0.50", nil }
	var watchActive atomic.Bool
	watchStarted := make(chan struct{})
	cfg.SoundBackend.Watch = func(ctx context.Context, _ func(), onState func(bool)) {
		watchActive.Store(true)
		onState(true)
		close(watchStarted)
		<-ctx.Done()
		watchActive.Store(false)
	}
	played := make(chan struct{}, 1)
	cfg.MediaPlayPause = func(context.Context) error { played <- struct{}{}; return nil }
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, api) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client, err := ipc.DialWithRetry(ctx, cfg.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Errorf("close button IPC client: %v", err)
		}
	}()
	if err := client.Subscribe(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ready := range []<-chan struct{}{watchStarted, firstSnap} {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("daemon sound watcher did not finish startup")
		}
	}
	// Let the initial 3s quiet guard expire while buttons are off and audio is idle.
	time.Sleep(3500 * time.Millisecond)
	if !watchActive.Load() {
		t.Fatal("sound watch subscription did not remain active during idle")
	}
	if got := snapCalls.Load(); got != 1 {
		t.Fatalf("idle daemon took %d snapshots before enabling buttons, want 1", got)
	}
	var state buttons.Status
	if err := client.Call(ctx, "buttons.configure", map[string]string{"mode": "play-pause"}, &state); err != nil {
		t.Fatal(err)
	}
	if got := snapCalls.Load(); got < 2 {
		t.Fatalf("enabling play-pause did not immediately refresh sound (snapshots=%d)", got)
	}
	// Press immediately with no delay; must succeed well before the 2s poll tick.
	press <- struct{}{}
	immediate := time.NewTimer(800 * time.Millisecond)
	defer immediate.Stop()
	for {
		select {
		case <-played:
			return
		case event := <-client.Notifications():
			if event.Method == "media.action" {
				data, err := json.Marshal(event.Params)
				if err != nil {
					t.Fatal(err)
				}
				var action buttons.ActionResult
				if err := json.Unmarshal(data, &action); err != nil {
					t.Fatal(err)
				}
				if action.Result != "sent" {
					t.Fatalf("play-pause immediately after enable was not sent: %+v", action)
				}
			}
		case <-immediate.C:
			t.Fatal("play-pause did not fire immediately after enabling from idle")
		case <-ctx.Done():
			t.Fatal("context expired waiting for play-pause")
		}
	}
}

func TestConfigureButtonsPlayPauseBoundsSlowSoundRefreshAndFailsClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	cfg := DefaultConfig()
	cfg.SocketPath = filepath.Join(dir, "music-slow-sound.sock")
	cfg.PIDPath = cfg.SocketPath + ".pid"
	source := buttons.Source{ID: "link", PID: 0x24c8, Connection: "usb", Ready: true}
	api := &identityLifecycleAPI{firstRead: make(chan struct{}), devices: []ipc.DeviceInfo{
		{PID: source.PID, Connection: "usb", IsDongle: true, Selected: true},
	}}
	press := make(chan struct{}, 1)
	cfg.ButtonsMonitor = func(ctx context.Context, publish func([]buttons.Source), emit func(buttons.Observation)) {
		publish([]buttons.Source{source})
		select {
		case <-ctx.Done():
			return
		case <-press:
			emit(buttons.Observation{Source: source, At: time.Now(), Edge: buttons.Edge{
				Control: buttons.Control{Name: "play-pause", MusicEligible: true}, Pressed: true,
			}})
		}
		<-ctx.Done()
	}
	var snapCalls atomic.Int32
	var sawDeadline atomic.Bool
	firstSnap := make(chan struct{})
	cfg.SoundBackend.Snapshot = func(snapCtx context.Context) (*pipewire.Snapshot, error) {
		if snapCalls.Add(1) == 1 {
			close(firstSnap)
			return &pipewire.Snapshot{Nodes: []pipewire.Node{{ID: 1, State: "suspended", Props: pipewire.NodeProps{
				MediaClass: "Audio/Source", VendorID: "0x0b0e", DeviceBus: "usb", NodeDescription: "Jabra Link 380",
			}}}}, nil
		}
		if _, ok := snapCtx.Deadline(); ok {
			sawDeadline.Store(true)
		}
		<-snapCtx.Done()
		return nil, snapCtx.Err()
	}
	cfg.SoundBackend.Command = func(context.Context, ...string) (string, error) { return "Volume: 0.50", nil }
	watchStarted := make(chan struct{})
	cfg.SoundBackend.Watch = func(ctx context.Context, _ func(), onState func(bool)) {
		onState(true)
		close(watchStarted)
		<-ctx.Done()
	}
	var playedCount atomic.Int32
	cfg.MediaPlayPause = func(context.Context) error { playedCount.Add(1); return nil }
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(ctx context.Context) { <-ctx.Done() }, api) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client, err := ipc.DialWithRetry(ctx, cfg.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Errorf("close button IPC client: %v", err)
		}
	}()
	if err := client.Subscribe(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ready := range []<-chan struct{}{watchStarted, firstSnap} {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("daemon sound watcher did not finish startup")
		}
	}
	// Match the 5s IPC client timeout used by `jabridge buttons on`.
	callCtx, stopCall := context.WithTimeout(ctx, 5*time.Second)
	defer stopCall()
	started := time.Now()
	var state buttons.Status
	if err := client.Call(callCtx, "buttons.configure", map[string]string{"mode": "play-pause"}, &state); err != nil {
		t.Fatalf("buttons.configure did not finish within 5s client timeout: %v", err)
	}
	elapsed := time.Since(started)
	if !sawDeadline.Load() {
		t.Fatal("ConfigureButtons did not pass a bounded deadline to sound.Refresh")
	}
	if elapsed >= 5*time.Second {
		t.Fatalf("ConfigureButtons took %s, want < 5s", elapsed)
	}
	if state.Mode != "play-pause" {
		t.Fatalf("mode = %q, want play-pause", state.Mode)
	}
	// Timed-out sound refresh must fail closed on musicQuietUntil.
	press <- struct{}{}
	suppressed := time.NewTimer(2 * time.Second)
	defer suppressed.Stop()
	for {
		select {
		case event := <-client.Notifications():
			if event.Method == "media.action" {
				data, err := json.Marshal(event.Params)
				if err != nil {
					t.Fatal(err)
				}
				var action buttons.ActionResult
				if err := json.Unmarshal(data, &action); err != nil {
					t.Fatal(err)
				}
				if action.Result != "suppressed" || action.Reason != "audio-or-device-policy" {
					t.Fatalf("unexpected media.action after failed sound refresh: %+v", action)
				}
				if playedCount.Load() != 0 {
					t.Fatal("media play-pause fired despite timed-out sound refresh")
				}
				return
			}
		case <-suppressed.C:
			t.Fatal("missing suppressed media.action notification")
		case <-ctx.Done():
			t.Fatal("context expired waiting for suppressed media.action")
		}
	}
}

func TestButtonMusicNeedsUniqueSelectedUSBAndQuietMicrophone(t *testing.T) {
	source := buttons.Source{PID: 0x24c7, Connection: "usb"}
	d := ipc.DeviceInfo{PID: 0x24c7, Connection: "usb", Selected: true}
	if !selectedButtonSource([]ipc.DeviceInfo{d}, source) || selectedButtonSource([]ipc.DeviceInfo{d, d}, source) {
		t.Fatal("USB ambiguity guard")
	}
	d.Selected = false
	if selectedButtonSource([]ipc.DeviceInfo{d}, source) {
		t.Fatal("unselected device controls music")
	}
	snapshot := &pipewire.Snapshot{Nodes: []pipewire.Node{{State: "idle", Props: pipewire.NodeProps{MediaClass: "Audio/Source", NodeDescription: "Jabra Link 380", VendorID: "0x0b0e"}}}}
	if !microphoneQuiet(snapshot) {
		t.Fatal("idle microphone was not recognized")
	}
	snapshot.Nodes[0].State = "running"
	if microphoneQuiet(snapshot) || microphoneQuiet(nil) || microphoneQuiet(&pipewire.Snapshot{}) {
		t.Fatal("active/unknown audio not blocked")
	}
	snapshot.Nodes[0].State = ""
	if microphoneQuiet(snapshot) {
		t.Fatal("missing microphone state treated as quiet")
	}
}
