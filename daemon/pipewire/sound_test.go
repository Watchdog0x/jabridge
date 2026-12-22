package pipewire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type soundFixture struct {
	mu           sync.Mutex
	snap         Snapshot
	volumes      map[int]SoundVolume
	writes       [][]string
	down         bool
	snapCalls    int
	snapTimes    []time.Time
	recycleAt    int
	ignoreWrites bool
}

func newSoundFixture() *soundFixture {
	return &soundFixture{snap: Snapshot{Cookie: "123", DefaultSink: "PRIVATE_SINK", DefaultSource: "PRIVATE_MIC", Nodes: []Node{
		{ID: 1, Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "PRIVATE_SINK", NodeDescription: "Jabra Link 380 PRIVATE_SERIAL", DeviceAPI: "alsa", DeviceBus: "usb", VendorID: "0x0b0e", ObjectSerial: "11"}},
		{ID: 2, Props: NodeProps{MediaClass: "Audio/Source", NodeName: "PRIVATE_MIC", NodeDescription: "Jabra Link 380", DeviceAPI: "alsa", DeviceBus: "usb", VendorID: "0x0b0e", ObjectSerial: "12"}},
		{ID: 3, Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "bluez_output.PRIVATE_MAC", NodeDescription: "Jabra Evolve2 65", DeviceAPI: "bluez5", ObjectSerial: "13"}},
		{ID: 4, Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "unrelated", NodeDescription: "Other vendor", VendorID: "0x1022", ObjectSerial: "14"}},
	}}, volumes: map[int]SoundVolume{1: {Percent: 40}, 2: {Percent: 60}, 3: {Percent: 50}}}
}
func (f *soundFixture) snapshot(ctx context.Context) (*Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.down {
		return nil, errors.New("PRIVATE_BACKEND_ERROR")
	}
	f.snapCalls++
	f.snapTimes = append(f.snapTimes, time.Now())
	if f.snapCalls == f.recycleAt {
		f.snap.Nodes[0].Props.ObjectSerial = "999"
	}
	copy := f.snap
	copy.Nodes = append([]Node(nil), f.snap.Nodes...)
	return &copy, nil
}
func (f *soundFixture) command(ctx context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(args) < 2 {
		return "", errors.New("missing args")
	}
	id, err := strconv.Atoi(args[1])
	if err != nil {
		return "", err
	}
	v, ok := f.volumes[id]
	if !ok {
		return "", errors.New("unknown ID")
	}
	if args[0] == "get-volume" {
		mute := ""
		if v.Muted {
			mute = " [MUTED]"
		}
		return fmt.Sprintf("Volume: %.2f%s", float64(v.Percent)/100, mute), nil
	}
	f.writes = append(f.writes, append([]string(nil), args...))
	if f.ignoreWrites {
		return "", nil
	}
	switch args[0] {
	case "set-volume":
		v.Percent, err = strconv.Atoi(strings.TrimSuffix(args[2], "%"))
		if err != nil {
			return "", err
		}
	case "set-mute":
		v.Muted = args[2] == "1"
	case "set-default":
		for _, node := range f.snap.Nodes {
			if node.ID == id {
				if node.Props.MediaClass == "Audio/Sink" {
					f.snap.DefaultSink = node.Props.NodeName
				} else {
					f.snap.DefaultSource = node.Props.NodeName
				}
			}
		}
	default:
		return "", errors.New("unexpected command")
	}
	f.volumes[id] = v
	return "", nil
}
func fixtureController(f *soundFixture, changed func(SoundState)) *SoundController {
	return NewSoundController(SoundBackend{Snapshot: f.snapshot, Command: f.command}, changed, nil)
}

func TestIdleAudioResumesForEventsHeadsetAndSubscriptionLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSoundFixture()
		f.snap.Nodes = f.snap.Nodes[:2]
		f.snap.Nodes[0].State = "suspended"
		f.snap.Nodes[1].State = "suspended"
		events := make(chan struct{}, 1)
		stopWatch := make(chan struct{})
		c := NewSoundController(SoundBackend{
			Snapshot: f.snapshot,
			Command:  f.command,
			Watch: func(ctx context.Context, onChange func(), onState func(bool)) {
				onState(true)
				for {
					select {
					case <-ctx.Done():
						return
					case <-stopWatch:
						return
					case <-events:
						onChange()
					}
				}
			},
		}, nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var connected atomic.Bool
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(ctx, connected.Load)
		}()
		synctest.Wait()
		check := func(elapsed time.Duration, want int) {
			t.Helper()
			time.Sleep(elapsed)
			synctest.Wait()
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.snapCalls != want {
				t.Fatalf("got %d graph snapshots, want %d", f.snapCalls, want)
			}
		}
		check(28*time.Second, 1)
		check(2*time.Second, 2)
		events <- struct{}{}
		check(2*time.Second, 3)
		connected.Store(true)
		check(2*time.Second, 4)
		connected.Store(false)
		f.mu.Lock()
		f.snap.Nodes[1].State = "running"
		f.mu.Unlock()
		events <- struct{}{}
		check(4*time.Second, 6)
		f.mu.Lock()
		f.snap.Nodes[1].State = "suspended"
		f.mu.Unlock()
		check(4*time.Second, 7)
		close(stopWatch)
		synctest.Wait()
		check(4*time.Second, 9)
		cancel()
		<-done
	})
}

func TestIdleAudioWakesImmediatelyOnWatchEventAndCoalescesBursts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSoundFixture()
		f.snap.Nodes = f.snap.Nodes[:2]
		f.snap.Nodes[0].State = "suspended"
		f.snap.Nodes[1].State = "suspended"
		events := make(chan struct{}, 16)
		c := NewSoundController(SoundBackend{
			Snapshot: f.snapshot,
			Command:  f.command,
			Watch: func(ctx context.Context, onChange func(), onState func(bool)) {
				onState(true)
				for {
					select {
					case <-ctx.Done():
						return
					case <-events:
						onChange()
					}
				}
			},
		}, nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(ctx, nil)
		}()
		synctest.Wait()

		snapshots := func() int {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.snapCalls
		}
		if got := snapshots(); got != 1 {
			t.Fatalf("initial snapshots = %d, want 1", got)
		}

		// Stay quiet for 5s, then emit a burst of 10 events: must coalesce into
		// exactly one refresh within <100ms instead of waiting up to 2s.
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := snapshots(); got != 1 {
			t.Fatalf("idle snapshots after 5s = %d, want 1", got)
		}
		burstAt := time.Now()
		for range 10 {
			events <- struct{}{}
		}
		time.Sleep(80 * time.Millisecond)
		synctest.Wait()
		if got := snapshots(); got != 2 {
			t.Fatalf("snapshots 80ms after burst = %d, want 2", got)
		}
		f.mu.Lock()
		wakeDelay := f.snapTimes[1].Sub(burstAt)
		f.mu.Unlock()
		if wakeDelay <= 0 || wakeDelay >= 100*time.Millisecond {
			t.Fatalf("event wakeup delay = %v, want (0, 100ms)", wakeDelay)
		}

		// Sustained event flood over 1s must stay rate-limited (>=200ms spacing).
		beforeFlood := snapshots()
		for range 50 {
			events <- struct{}{}
			time.Sleep(20 * time.Millisecond)
			synctest.Wait()
		}
		time.Sleep(250 * time.Millisecond)
		synctest.Wait()
		f.mu.Lock()
		floodTimes := append([]time.Time(nil), f.snapTimes[beforeFlood:]...)
		f.mu.Unlock()
		if len(floodTimes) < 4 || len(floodTimes) > 8 {
			t.Fatalf("flood snapshots = %d over 1s, want between 4 and 8", len(floodTimes))
		}
		for i := 1; i < len(floodTimes); i++ {
			gap := floodTimes[i].Sub(floodTimes[i-1])
			if gap < soundMinEventRefreshGap {
				t.Fatalf("flood refresh gap[%d] = %v, want >= %v", i, gap, soundMinEventRefreshGap)
			}
		}

		cancel()
		<-done
	})
}

func TestSoundControllerReconcilesWhenWatchConnectsAfterInitialRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSoundFixture()
		f.snap.Nodes = f.snap.Nodes[:2]
		f.snap.Nodes[0].State = "suspended"
		f.snap.Nodes[1].State = "suspended"
		c := NewSoundController(SoundBackend{
			Snapshot: f.snapshot,
			Command:  f.command,
			Watch: func(ctx context.Context, _ func(), onState func(bool)) {
				// Simulate pactl taking 300ms to finish subscribing after Run starts.
				time.Sleep(300 * time.Millisecond)
				onState(true)
				<-ctx.Done()
			},
		}, nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(ctx, nil)
		}()

		// At 150ms, startup wait expired and initial snapshot ran.
		time.Sleep(150 * time.Millisecond)
		synctest.Wait()
		f.mu.Lock()
		firstCount := f.snapCalls
		f.mu.Unlock()
		if firstCount != 1 {
			t.Fatalf("initial snapshots at 150ms = %d, want 1", firstCount)
		}

		// Once watch connects at 300ms, a reconcile snapshot must run promptly (~350ms)
		// instead of waiting 30s.
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()
		f.mu.Lock()
		reconciledCount := f.snapCalls
		f.mu.Unlock()
		if reconciledCount != 2 {
			t.Fatalf("snapshots after delayed initial watch connect = %d, want 2", reconciledCount)
		}

		cancel()
		<-done
	})
}

func TestSoundControllerNotifiesGraphBeforeSlowVolumeReads(t *testing.T) {
	f := newSoundFixture()
	graphSeen := make(chan struct{}, 1)
	releaseVolume := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseVolume) }) }
	defer release()

	c := NewSoundController(SoundBackend{
		Snapshot: f.snapshot,
		Command: func(ctx context.Context, args ...string) (string, error) {
			select {
			case <-releaseVolume:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			return f.command(ctx, args...)
		},
	}, nil, func(*Snapshot) {
		select {
		case graphSeen <- struct{}{}:
		default:
		}
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Refresh(context.Background())
	}()

	select {
	case <-graphSeen:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("graph callback waited for slow get-volume commands")
	}
	release()
	<-done
}

func TestSoundControllerRunAllowsNilNeedsFastRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSoundFixture()
		f.snap.Nodes = f.snap.Nodes[:2]
		f.snap.Nodes[0].State = "suspended"
		f.snap.Nodes[1].State = "suspended"
		c := NewSoundController(SoundBackend{
			Snapshot: f.snapshot,
			Command:  f.command,
			Watch: func(ctx context.Context, _ func(), onState func(bool)) {
				onState(true)
				<-ctx.Done()
			},
		}, nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(ctx, nil)
		}()
		synctest.Wait()
		time.Sleep(28 * time.Second)
		synctest.Wait()
		f.mu.Lock()
		got := f.snapCalls
		f.mu.Unlock()
		if got != 1 {
			t.Fatalf("got %d graph snapshots while idle, want 1", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		f.mu.Lock()
		got = f.snapCalls
		f.mu.Unlock()
		if got != 2 {
			t.Fatalf("got %d graph snapshots at 30s, want 2", got)
		}
		cancel()
		<-done
	})
}

func TestSoundControllerWatchDisconnectFallbackAndReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSoundFixture()
		f.snap.Nodes = f.snap.Nodes[:2]
		f.snap.Nodes[0].State = "suspended"
		f.snap.Nodes[1].State = "suspended"
		watchState := make(chan bool)
		c := NewSoundController(SoundBackend{
			Snapshot: f.snapshot,
			Command:  f.command,
			Watch: func(ctx context.Context, _ func(), onState func(bool)) {
				onState(true)
				for {
					select {
					case <-ctx.Done():
						return
					case connected := <-watchState:
						onState(connected)
					}
				}
			},
		}, nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(ctx, nil)
		}()
		synctest.Wait()
		check := func(elapsed time.Duration, want int) {
			t.Helper()
			time.Sleep(elapsed)
			synctest.Wait()
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.snapCalls != want {
				t.Fatalf("got %d graph snapshots, want %d", f.snapCalls, want)
			}
		}
		// Connected: stays idle for 10s with only the initial snapshot.
		check(10*time.Second, 1)
		// Disconnect: falls back to 2s polling (2 ticks -> 2 more snapshots).
		watchState <- false
		synctest.Wait()
		check(4*time.Second, 3)
		// Reconnect: wakes once on the next 2s tick, then resumes 30s idle throttling.
		watchState <- true
		synctest.Wait()
		check(2*time.Second, 4)
		check(28*time.Second, 4)
		check(2*time.Second, 5)
		cancel()
		<-done
	})
}

func TestAudioIdleChecksStateBranches(t *testing.T) {
	c := NewSoundController(SoundBackend{}, nil, nil)
	cases := []struct {
		name  string
		state SoundState
		want  bool
	}{
		{
			name:  "idle USB nodes",
			state: SoundState{Available: true, Nodes: []SoundNode{{Connection: "usb"}}},
			want:  true,
		},
		{
			name:  "error unavailable state",
			state: SoundState{Available: false, Error: "PipeWire unavailable"},
			want:  false,
		},
		{
			name:  "in call",
			state: SoundState{Available: true, InCall: true},
			want:  false,
		},
		{
			name:  "omitted nodes",
			state: SoundState{Available: true, Omitted: 1, Nodes: []SoundNode{{Connection: "usb"}}},
			want:  false,
		},
		{
			name:  "bluetooth node",
			state: SoundState{Available: true, Nodes: []SoundNode{{Connection: "bluetooth"}}},
			want:  false,
		},
		{
			name:  "active node",
			state: SoundState{Available: true, Nodes: []SoundNode{{Connection: "usb", Active: true}}},
			want:  false,
		},
		{
			name:  "busy microphone",
			state: SoundState{Available: true, Nodes: []SoundNode{{Connection: "usb", MicrophoneBusy: true}}},
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c.store(tc.state)
			if got := c.audioIdle(); got != tc.want {
				t.Fatalf("audioIdle() = %v, want %v (state=%+v)", got, tc.want, tc.state)
			}
		})
	}

	// Verify Refresh sets Omitted > 0 above 16 Jabra nodes and disables audioIdle.
	f := newSoundFixture()
	f.snap.Nodes = nil
	for id := 1; id <= 17; id++ {
		f.snap.Nodes = append(f.snap.Nodes, Node{
			ID:    id,
			State: "suspended",
			Props: NodeProps{
				MediaClass:      "Audio/Sink",
				NodeName:        fmt.Sprintf("node-%d", id),
				NodeDescription: "Jabra Link 380",
				DeviceAPI:       "alsa",
				DeviceBus:       "usb",
				VendorID:        "0x0b0e",
				ObjectSerial:    json.Number(strconv.Itoa(id)),
			},
		})
		f.volumes[id] = SoundVolume{Percent: 50}
	}
	ctrl := fixtureController(f, nil)
	ctrl.Refresh(context.Background())
	if ctrl.State().Omitted != 1 {
		t.Fatalf("Omitted = %d, want 1", ctrl.State().Omitted)
	}
	if ctrl.audioIdle() {
		t.Fatal("audioIdle() returned true with omitted nodes")
	}
}

func TestNewWatchAudioCmdConfiguresLocaleAndPdeathsig(t *testing.T) {
	cmd := newWatchAudioCmd(context.Background())
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("SysProcAttr = %#v, want Pdeathsig SIGKILL", cmd.SysProcAttr)
	}
	hasLocale := false
	for _, entry := range cmd.Env {
		if entry == "LC_ALL=C" {
			hasLocale = true
			break
		}
	}
	if !hasLocale {
		t.Fatalf("cmd.Env missing LC_ALL=C: %v", cmd.Env)
	}
}

func TestWatchAudioLineFilter(t *testing.T) {
	cases := []struct {
		line       string
		wantIgnore bool
	}{
		{"Event 'new' on client #42", true},
		{"Event 'change' on client #42", true},
		{"Event 'remove' on client #42", true},
		{"Event 'change' on sink #10", false},
		{"Event 'change' on source #11", false},
		{"Event 'new' on sink-input #99", false},
		{"Event 'remove' on source-output #77", false},
	}
	for _, tc := range cases {
		if got := shouldIgnoreWatchAudioLine(tc.line); got != tc.wantIgnore {
			t.Errorf("shouldIgnoreWatchAudioLine(%q) = %v, want %v", tc.line, got, tc.wantIgnore)
		}
	}
}

func TestWatchAudioExitsPermanentlyWhenPactlMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var connected atomic.Bool
	connected.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchAudio(ctx, func() { t.Error("unexpected audio change event") }, connected.Store)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watchAudio did not stop immediately when pactl is missing")
	}
	if connected.Load() {
		t.Fatal("missing pactl left watch state connected")
	}
}

func TestWatchAudioHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_WATCH_AUDIO_HELPER") != "1" {
		return
	}
	switch os.Getenv("WATCH_AUDIO_MODE") {
	case "fail":
		os.Exit(1)
	case "clients":
		fmt.Println("Event 'new' on client #41")
		fmt.Println("Event 'change' on client #41")
		fmt.Println("Event 'remove' on client #41")
		os.Exit(0)
	case "events":
		fmt.Println("Event 'new' on client #42")
		fmt.Println("Event 'change' on sink #10")
		fmt.Println("Event 'change' on source #11")
		fmt.Println("Event 'new' on sink-input #99")
		fmt.Println("Event 'remove' on source-output #77")
		fmt.Println("Event 'remove' on client #42")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "oversized":
		fmt.Println("Event 'change' on sink #10")
		fmt.Println(strings.Repeat("x", 80*1024))
		time.Sleep(30 * time.Second)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func TestWatchAudioOnceKillsChildAndDisconnectsOnScanError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var (
		changes atomic.Int32
		states  []bool
		mu      sync.Mutex
	)
	done := make(chan bool, 1)
	go func() {
		fatal := runWatchAudioOnce(ctx, func() {
			changes.Add(1)
		}, func(connected bool) {
			mu.Lock()
			states = append(states, connected)
			mu.Unlock()
		}, func(cmdCtx context.Context) *exec.Cmd {
			cmd := exec.CommandContext(cmdCtx, os.Args[0], "-test.run=^TestWatchAudioHelperProcess$")
			cmd.Env = append(os.Environ(), "GO_WANT_WATCH_AUDIO_HELPER=1", "WATCH_AUDIO_MODE=oversized")
			return cmd
		})
		done <- fatal
	}()

	select {
	case fatal := <-done:
		if fatal {
			t.Fatal("scan error reported fatal instead of retryable")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runWatchAudioOnce hung on child after scanner error")
	}
	if got := changes.Load(); got != 1 {
		t.Fatalf("changes before scan error = %d, want 1", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(states) != 2 || !states[0] || states[1] {
		t.Fatalf("watch states = %v, want [true false]", states)
	}
}

func TestWatchAudioFiltersClientEventsAndReconnects(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var attempts atomic.Int32
	var changes atomic.Int32
	var connected atomic.Bool
	eventCh := make(chan struct{}, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchAudioLoop(ctx, func() {
			changes.Add(1)
			eventCh <- struct{}{}
		}, connected.Store, 15*time.Millisecond, func(ctx context.Context) *exec.Cmd {
			mode := "events"
			switch attempts.Add(1) {
			case 1:
				mode = "fail"
			case 2:
				mode = "clients"
			}
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWatchAudioHelperProcess$")
			cmd.Env = append(os.Environ(), "GO_WANT_WATCH_AUDIO_HELPER=1", "WATCH_AUDIO_MODE="+mode)
			return cmd
		})
	}()
	for range 4 {
		select {
		case <-eventCh:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for 4 audio events; got %d after %d attempts", changes.Load(), attempts.Load())
		}
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d, want 3 (fail -> clients -> events)", attempts.Load())
	}
	if !connected.Load() {
		t.Fatal("watchAudioLoop was not marked connected while streaming events")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchAudioLoop did not exit after cancel")
	}
	if connected.Load() {
		t.Fatal("watchAudioLoop remained connected after exit")
	}
	if got := changes.Load(); got != 4 {
		t.Fatalf("got %d change notifications, want 4 (client lines must be ignored)", got)
	}
}

func TestWatchAudioLoopExitsImmediatelyWhenCanceledDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var attempts atomic.Int32
	disconnected := make(chan struct{}, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchAudioLoop(ctx, nil, func(connected bool) {
			if !connected {
				select {
				case disconnected <- struct{}{}:
				default:
				}
			}
		}, watchAudioRetryDelay, func(ctx context.Context) *exec.Cmd {
			attempts.Add(1)
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWatchAudioHelperProcess$")
			cmd.Env = append(os.Environ(), "GO_WANT_WATCH_AUDIO_HELPER=1", "WATCH_AUDIO_MODE=fail")
			return cmd
		})
	}()
	select {
	case <-disconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("first failed watch attempt did not report disconnect")
	}
	// Allow watchAudioLoop to enter the 30s backoff select before canceling.
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watchAudioLoop did not exit promptly when canceled during 30s retry backoff")
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}

func TestSoundListsOutputMicrophoneAndBluetoothWithoutPrivateNames(t *testing.T) {
	f := newSoundFixture()
	c := fixtureController(f, nil)
	c.Refresh(context.Background())
	state := c.State()
	if !state.Available || len(state.Nodes) != 3 {
		t.Fatal(state)
	}
	if !state.Nodes[0].Editable || state.Nodes[1].Kind != "microphone" || !state.Nodes[1].Default {
		t.Fatal(state)
	}
	bt := state.Nodes[2]
	if bt.Connection != "bluetooth" || bt.Editable || !strings.Contains(bt.Note, "Bluetooth audio only") {
		t.Fatal(bt)
	}
	data, err := json.Marshal(state)
	if err != nil || strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "bluez_output") {
		t.Fatal(string(data), err)
	}
	*state.Nodes[0].Volume = 0
	if *c.State().Nodes[0].Volume != 40 {
		t.Fatal("caller changed cached state")
	}
}

func TestSoundWritesAreBoundValidatedAndReadBack(t *testing.T) {
	f := newSoundFixture()
	c := fixtureController(f, nil)
	c.Refresh(context.Background())
	state := c.State()
	output, mic := state.Nodes[0].Target, state.Nodes[1].Target
	changed, err := c.Change(context.Background(), output, "volume", 39, "")
	if err != nil || changed.Volume == nil || *changed.Volume != 39 {
		t.Fatal(changed, err)
	}
	if got := strings.Join(f.writes[0], " "); got != "set-volume 1 39% --limit 1.0" {
		t.Fatal(got)
	}
	changed, err = c.Change(context.Background(), mic, "mute", 0, "toggle")
	if err != nil || changed.Muted == nil || !*changed.Muted {
		t.Fatal(changed, err)
	}
	if _, err = c.Change(context.Background(), mic, "default", 0, ""); err != nil {
		t.Fatal(err)
	}
	count := len(f.writes)
	for _, p := range []int{-1, 101} {
		if _, err := c.Change(context.Background(), output, "volume", p, ""); err == nil {
			t.Fatal("invalid volume accepted")
		}
	}
	if _, err := c.Change(context.Background(), state.Nodes[2].Target, "mute", 0, "on"); err == nil {
		t.Fatal("unverified Bluetooth identity written")
	}
	if len(f.writes) != count {
		t.Fatal("invalid requests wrote hardware")
	}
}

func TestSoundRejectsRecycledIDBeforeMutation(t *testing.T) {
	f := newSoundFixture()
	c := fixtureController(f, nil)
	c.Refresh(context.Background())
	target := c.State().Nodes[0].Target
	f.recycleAt = f.snapCalls + 2
	if _, err := c.Change(context.Background(), target, "volume", 10, ""); err == nil {
		t.Fatal("recycled node accepted")
	}
	if len(f.writes) != 0 {
		t.Fatal(f.writes)
	}
}

func TestSoundGraphLossAndServerRestartInvalidateTargets(t *testing.T) {
	f := newSoundFixture()
	var events []SoundState
	c := fixtureController(f, func(s SoundState) { events = append(events, s) })
	c.Refresh(context.Background())
	target := c.State().Nodes[0].Target
	c.Refresh(context.Background())
	if len(events) != 1 {
		t.Fatal("unchanged state emitted event")
	}
	f.down = true
	c.Refresh(context.Background())
	if c.State().Available || len(c.State().Nodes) != 0 {
		t.Fatal("stale nodes after graph loss")
	}
	f.down = false
	c.Refresh(context.Background())
	if !c.State().Available || len(events) != 3 {
		t.Fatal(events)
	}
	if _, err := c.Change(context.Background(), target, "mute", 0, "on"); err == nil {
		t.Fatal("old token survived disconnect")
	}
	target = c.State().Nodes[0].Target
	f.snap.Cookie = "456"
	if _, err := c.Change(context.Background(), target, "volume", 0, ""); err == nil {
		t.Fatal("old server cookie survived restart")
	}
	if len(f.writes) != 0 {
		t.Fatal(f.writes)
	}
}

func TestSoundFailureCannotClaimSuccess(t *testing.T) {
	f := newSoundFixture()
	c := fixtureController(f, nil)
	c.Refresh(context.Background())
	f.ignoreWrites = true
	if _, err := c.Change(context.Background(), c.State().Nodes[0].Target, "volume", 10, ""); err == nil {
		t.Fatal("unmatched readback accepted")
	}
	if len(f.writes) != 1 {
		t.Fatal("write was blindly retried", f.writes)
	}
}

func TestSoundClampingDoesNotHideFailedGainLimit(t *testing.T) {
	f := newSoundFixture()
	f.volumes[1] = SoundVolume{Percent: 150}
	f.ignoreWrites = true
	c := fixtureController(f, nil)
	c.Refresh(context.Background())
	node := c.State().Nodes[0]
	if !node.AboveLimit || *node.Volume != 100 {
		t.Fatal(node)
	}
	if _, err := c.Change(context.Background(), node.Target, "volume", 100, ""); err == nil {
		t.Fatal("amplified volume falsely verified as 100 percent")
	}
}
func TestSoundDefaultNoopDoesNotRewriteDesktopPreference(t *testing.T) {
	f := newSoundFixture()
	c := fixtureController(f, nil)
	c.Refresh(context.Background())
	target := c.State().Nodes[0].Target
	if _, err := c.Change(context.Background(), target, "default", 0, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.writes) != 0 {
		t.Fatal("already selected default rewritten")
	}
	f.snap.DefaultSink = "another-output"
	if _, err := c.Change(context.Background(), target, "default", 0, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.writes) != 1 || f.writes[0][0] != "set-default" {
		t.Fatal(f.writes)
	}
}

func TestSoundRejectsMissingIdentityAndNonAudioObjects(t *testing.T) {
	f := newSoundFixture()
	f.snap.Cookie = ""
	f.snap.Nodes = append(f.snap.Nodes, Node{ID: 99, Props: NodeProps{MediaClass: "Stream/Output/Audio", NodeDescription: "Jabra fake stream", VendorID: "0b0e"}})
	c := fixtureController(f, nil)
	c.Refresh(context.Background())
	if len(c.State().Nodes) != 3 {
		t.Fatal("stream included")
	}
	for _, node := range c.State().Nodes {
		if node.Editable || node.Target.Token != "" {
			t.Fatal(node)
		}
	}
}

func TestSoundVolumeParserRejectsInvalidNumbers(t *testing.T) {
	for _, text := range []string{"Volume: NaN", "Volume: +Inf", "Volume: -0.1", "no volume"} {
		if _, err := ParseSoundVolume(text); err == nil {
			t.Fatal(text)
		}
	}
	v, err := ParseSoundVolume("Volume: 1.50 [MUTED]")
	if err != nil || v.Percent != 100 || !v.Muted {
		t.Fatal(v, err)
	}
}

func TestAudioSnapshotUsesParentIdentityAndPrivateDefaultMetadata(t *testing.T) {
	raw := `[
{"id":0,"type":"PipeWire:Interface:Core","info":{"cookie":42}},
{"id":20,"type":"PipeWire:Interface:Device","info":{"props":{"device.api":"alsa","device.bus":"usb","device.vendor.id":"0x0b0e","device.description":"Jabra Link 380"}}},
{"id":10,"type":"PipeWire:Interface:Node","info":{"props":{"device.id":20,"object.serial":"11","media.class":"Audio/Sink","node.name":"PRIVATE_NAME"}}},
{"id":30,"type":"PipeWire:Interface:Metadata","props":{"metadata.name":"default"},"metadata":[{"subject":0,"key":"default.audio.sink","value":{"name":"PRIVATE_NAME"}}]}
]`
	snap, err := ParseSnapshot([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := NewSoundController(SoundBackend{}, nil, nil)
	node := c.describe(snap, snap.Nodes[0])
	if !node.Editable || !node.Default || node.Name != "Jabra Link 380" || node.Connection != "usb" {
		t.Fatal(node)
	}
	data, _ := json.Marshal(node)
	if strings.Contains(string(data), "PRIVATE") {
		t.Fatal(string(data))
	}
}
