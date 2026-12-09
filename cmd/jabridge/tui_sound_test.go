package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

type fakeSoundRecoverer struct {
	fn func(ctx context.Context, target pipewire.SoundTarget) (pipewire.RecoveryResult, error)
}

func (f *fakeSoundRecoverer) RecoverSound(ctx context.Context, target pipewire.SoundTarget) (pipewire.RecoveryResult, error) {
	return f.fn(ctx, target)
}

func withSoundTUIState(t *testing.T) {
	t.Helper()
	withMenuState(t)
	withDeviceState(t, nil, -1, -1)
	oldState := currentSoundView()
	oldTarget := soundDetailTarget
	oldVolume := soundEditVolume
	oldToken := soundSelectionToken
	oldConfirm := soundMusicConfirm
	oldRecoverer := soundRecovererOverride
	oldBackend := currentTUIBackend()
	setTUIBackend(nil)
	soundRecovererOverride = nil
	soundMusicConfirm = false
	t.Cleanup(func() {
		updateSoundView(oldState)
		soundDetailTarget = oldTarget
		soundEditVolume = oldVolume
		soundSelectionToken = oldToken
		soundMusicConfirm = oldConfirm
		soundRecovererOverride = oldRecoverer
		setTUIBackend(oldBackend)
	})
}

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

func TestSoundListShowsAudioModeAboveLimitAndReadOnlyBadges(t *testing.T) {
	withSoundTUIState(t)
	token := strings.Repeat("a", 64)
	state := pipewire.SoundState{
		Available: true,
		Nodes: []pipewire.SoundNode{
			{
				Target:     pipewire.SoundTarget{ID: 41, Token: token},
				Name:       "Jabra Evolve2 65",
				Kind:       "output",
				Connection: "usb",
				Default:    true,
				Channels:   2,
				AudioMode:  "calls",
				Volume:     intPtr(72),
				Muted:      boolPtr(false),
				Editable:   true,
			},
			{
				Target:     pipewire.SoundTarget{ID: 42, Token: token},
				Name:       "Jabra Evolve2 30 SE",
				Kind:       "output",
				Connection: "usb",
				Channels:   2,
				AudioMode:  "music",
				Volume:     intPtr(100),
				AboveLimit: true,
				Muted:      boolPtr(false),
				Editable:   true,
			},
			{
				Target:     pipewire.SoundTarget{ID: 43, Token: ""},
				Name:       "Jabra audio",
				Kind:       "output",
				Connection: "bluetooth",
				AudioMode:  "unknown",
				Volume:     intPtr(40),
				Muted:      boolPtr(true),
				Editable:   false,
			},
		},
	}
	updateSoundView(state)

	if got := soundNodeRowValue(state.Nodes[0]); got != "72% default 2ch calls" {
		t.Fatalf("node 0 value = %q", got)
	}
	if got := soundNodeRowValue(state.Nodes[1]); got != ">100% 2ch music" {
		t.Fatalf("node 1 value = %q", got)
	}
	if got := soundNodeRowValue(state.Nodes[2]); got != "40% muted [read only]" {
		t.Fatalf("node 2 value = %q", got)
	}

	menuState = screenSound
	currentSelection = 0
	f := newRenderTarget(t, 100, 24)
	renderSound()

	row0 := rowText(f, 9)
	row1 := rowText(f, 10)
	row2 := rowText(f, 11)
	for _, want := range []string{"Jabra Evolve2 65", "72%", "default", "2ch", "calls"} {
		if !strings.Contains(row0, want) {
			t.Fatalf("row 0 %q missing %q", row0, want)
		}
	}
	for _, want := range []string{"Jabra Evolve2 30 SE", ">100%", "music"} {
		if !strings.Contains(row1, want) {
			t.Fatalf("row 1 %q missing %q", row1, want)
		}
	}
	for _, want := range []string{"Jabra audio", "40%", "muted", "[read only]"} {
		if !strings.Contains(row2, want) {
			t.Fatalf("row 2 %q missing %q", row2, want)
		}
	}
	if strings.Contains(row2, "unknown") {
		t.Fatalf("row 2 exposed unknown mode: %q", row2)
	}
}

func TestSoundDetailShowsNoteOn24RowTerminal(t *testing.T) {
	withSoundTUIState(t)
	token := strings.Repeat("b", 64)
	note := "Bluetooth audio only; headset settings need USB or Link"
	usbNote := "USB playback note visible on 24-row terminals"

	cases := []struct {
		name     string
		node     pipewire.SoundNode
		recover  bool
		width    int
		height   int
		wantNote string
	}{
		{
			name: "80x24 bluetooth note",
			node: pipewire.SoundNode{
				Target:     pipewire.SoundTarget{ID: 10, Token: token},
				Name:       "Jabra Evolve2 65",
				Kind:       "output",
				Connection: "bluetooth",
				AudioMode:  "unknown",
				Volume:     intPtr(55),
				Muted:      boolPtr(false),
				Editable:   true,
				Note:       note,
			},
			width:    80,
			height:   24,
			wantNote: "Bluetooth audio only",
		},
		{
			name: "80x24 full usb list with modes and recover",
			node: pipewire.SoundNode{
				Target:     pipewire.SoundTarget{ID: 11, Token: token},
				Name:       "Jabra Evolve2 30 SE",
				Kind:       "output",
				Connection: "usb",
				AudioMode:  "calls",
				Modes:      []string{"music", "calls"},
				Volume:     intPtr(60),
				Muted:      boolPtr(false),
				Editable:   true,
				Note:       usbNote,
			},
			recover:  true,
			width:    80,
			height:   24,
			wantNote: usbNote,
		},
		{
			name: "80x16 compact terminal keeps note inside panel",
			node: pipewire.SoundNode{
				Target:     pipewire.SoundTarget{ID: 12, Token: token},
				Name:       "Jabra Evolve2 30 SE",
				Kind:       "output",
				Connection: "usb",
				AudioMode:  "calls",
				Modes:      []string{"music", "calls"},
				Volume:     intPtr(60),
				Muted:      boolPtr(false),
				Editable:   true,
				Note:       usbNote,
			},
			recover:  true,
			width:    80,
			height:   16,
			wantNote: usbNote,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.recover {
				soundRecovererOverride = &fakeSoundRecoverer{
					fn: func(context.Context, pipewire.SoundTarget) (pipewire.RecoveryResult, error) {
						return pipewire.RecoveryResult{SequenceCompleted: true, CaptureStopped: true}, nil
					},
				}
			} else {
				soundRecovererOverride = nil
			}
			updateSoundView(pipewire.SoundState{Available: true, Nodes: []pipewire.SoundNode{tc.node}})
			soundDetailTarget = tc.node.Target
			menuState = screenSoundDetail
			currentSelection = 0

			f := newRenderTarget(t, tc.width, tc.height)
			renderSoundDetail()

			left, right, bottom := panelBounds()
			noteRow := -1
			for row := 5; row < bottom; row++ {
				if strings.Contains(rowText(f, row), tc.wantNote) {
					noteRow = row
					break
				}
			}
			if noteRow < 0 {
				var dump strings.Builder
				for row := 1; row <= tc.height; row++ {
					dump.WriteString(rowText(f, row) + "\n")
				}
				t.Fatalf("note %q hidden on %dx%d (bottom=%d):\n%s", tc.wantNote, tc.width, tc.height, bottom, dump.String())
			}
			if f.cells[(bottom-1)*f.width+left-1].ch != '┗' || f.cells[(bottom-1)*f.width+right-1].ch != '┛' {
				t.Fatalf("panel bottom border overwritten on %dx%d", tc.width, tc.height)
			}
			if tc.height >= 24 && !strings.Contains(rowText(f, 8), tc.node.Name) {
				t.Fatalf("info row overwritten: %q", rowText(f, 8))
			}
		})
	}
}

func TestSoundVolumeFivePercentAndOnePercentSteps(t *testing.T) {
	withSoundTUIState(t)
	token := strings.Repeat("c", 64)
	node := pipewire.SoundNode{
		Target:     pipewire.SoundTarget{ID: 7, Token: token},
		Name:       "Jabra Link 380",
		Kind:       "output",
		Connection: "usb",
		Volume:     intPtr(50),
		Muted:      boolPtr(false),
		Editable:   true,
	}
	updateSoundView(pipewire.SoundState{Available: true, Nodes: []pipewire.SoundNode{node}})
	soundDetailTarget = node.Target
	soundEditVolume = 50
	menuState = screenSoundVolume
	results := make(chan actionResult, 1)

	steps := []struct {
		event keyEvent
		want  int
	}{
		{keyUp, 51},
		{keyDown, 50},
		{keyFineUp, 55},
		{keyFineDown, 50},
		{keyRuneBase + '+', 55},
		{keyRuneBase + '=', 60},
		{keyRuneBase + '-', 55},
		{keyRuneBase + '_', 50},
	}
	for _, step := range steps {
		handleSoundVolumeKey(step.event, results)
		if soundEditVolume != step.want {
			t.Fatalf("after event %v volume = %d, want %d", step.event, soundEditVolume, step.want)
		}
	}

	soundEditVolume = 98
	handleSoundVolumeKey(keyFineUp, results)
	if soundEditVolume != 100 {
		t.Fatalf("upper clamp failed: got %d, want 100", soundEditVolume)
	}
	soundEditVolume = 3
	handleSoundVolumeKey(keyRuneBase+'-', results)
	if soundEditVolume != 0 {
		t.Fatalf("lower clamp failed: got %d, want 0", soundEditVolume)
	}

	f := newRenderTarget(t, 80, 24)
	renderSoundDetail()
	var frameText strings.Builder
	for row := 1; row <= 24; row++ {
		frameText.WriteString(rowText(f, row) + "\n")
	}
	if !strings.Contains(frameText.String(), "±5%") {
		t.Fatalf("volume editor missing 5%% step hint:\n%s", frameText.String())
	}
}

func TestSoundDetailRecoverEligibility(t *testing.T) {
	withSoundTUIState(t)
	token := strings.Repeat("d", 64)
	usbOutput := pipewire.SoundNode{
		Target:      pipewire.SoundTarget{ID: 10, Token: token},
		Name:        "Jabra Evolve2 30 SE",
		Kind:        "output",
		Connection:  "usb",
		Volume:      intPtr(50),
		Muted:       boolPtr(false),
		Editable:    true,
		Recoverable: true,
	}

	containsRecover := func(items []string) bool {
		for _, item := range items {
			if item == "Recover audio" {
				return true
			}
		}
		return false
	}

	if containsRecover(soundDetailItems(usbOutput)) {
		t.Fatal("Recover audio shown without a tuiSoundRecoverer backend")
	}

	soundRecovererOverride = &fakeSoundRecoverer{
		fn: func(context.Context, pipewire.SoundTarget) (pipewire.RecoveryResult, error) {
			return pipewire.RecoveryResult{SequenceCompleted: true, CaptureStopped: true}, nil
		},
	}

	if !containsRecover(soundDetailItems(usbOutput)) {
		t.Fatalf("Recover audio missing for eligible USB output: %v", soundDetailItems(usbOutput))
	}

	ineligible := []struct {
		name string
		node pipewire.SoundNode
	}{
		{
			name: "non-recoverable usb output",
			node: pipewire.SoundNode{Target: usbOutput.Target, Name: "Jabra Link 380", Kind: "output", Connection: "usb", Editable: true, Recoverable: false},
		},
		{
			name: "usb microphone",
			node: pipewire.SoundNode{Target: usbOutput.Target, Kind: "microphone", Connection: "usb", Editable: true, Recoverable: true},
		},
		{
			name: "bluetooth output",
			node: pipewire.SoundNode{Target: usbOutput.Target, Kind: "output", Connection: "bluetooth", Editable: true, Recoverable: true},
		},
		{
			name: "read-only usb output",
			node: pipewire.SoundNode{Target: usbOutput.Target, Kind: "output", Connection: "usb", Editable: false, Recoverable: true},
		},
		{
			name: "missing target token",
			node: pipewire.SoundNode{Target: pipewire.SoundTarget{ID: 10}, Kind: "output", Connection: "usb", Editable: true, Recoverable: true},
		},
	}
	for _, tc := range ineligible {
		if containsRecover(soundDetailItems(tc.node)) {
			t.Fatalf("Recover audio unexpectedly shown for %s", tc.name)
		}
	}
}

func TestSoundRecoverActionShowsBusyAndReportsResult(t *testing.T) {
	withSoundTUIState(t)
	token := strings.Repeat("e", 64)
	node := pipewire.SoundNode{
		Target:      pipewire.SoundTarget{ID: 21, Token: token},
		Name:        "Jabra Evolve2 30 SE",
		Kind:        "output",
		Connection:  "usb",
		Modes:       []string{"music", "calls"},
		Volume:      intPtr(50),
		Muted:       boolPtr(false),
		Editable:    true,
		Recoverable: true,
	}
	updateSoundView(pipewire.SoundState{Available: true, Nodes: []pipewire.SoundNode{node}})
	soundDetailTarget = node.Target
	menuState = screenSoundDetail

	started := make(chan pipewire.SoundTarget, 1)
	release := make(chan struct{})
	soundRecovererOverride = &fakeSoundRecoverer{
		fn: func(_ context.Context, target pipewire.SoundTarget) (pipewire.RecoveryResult, error) {
			started <- target
			<-release
			return pipewire.RecoveryResult{SequenceCompleted: true, CaptureStopped: true}, nil
		},
	}

	items := soundDetailItems(node)
	recoverIdx := -1
	for i, item := range items {
		if item == "Recover audio" {
			recoverIdx = i
			break
		}
	}
	if recoverIdx < 0 {
		t.Fatalf("Recover audio row not found in %v", items)
	}
	currentSelection = recoverIdx
	results := make(chan actionResult, 2)
	handleSoundEnter(results)

	select {
	case gotTarget := <-started:
		if gotTarget != node.Target {
			t.Fatalf("RecoverSound target = %#v, want %#v", gotTarget, node.Target)
		}
	case <-time.After(time.Second):
		t.Fatal("RecoverSound was not invoked")
	}

	if !uiBusy() {
		t.Fatal("expected uiBusy() while RecoverSound is running")
	}
	f := newRenderTarget(t, 90, 24)
	renderSoundDetail()
	renderActivityStatus()
	var busyFrame strings.Builder
	for row := 1; row <= 24; row++ {
		busyFrame.WriteString(rowText(f, row) + "\n")
	}
	if !strings.Contains(busyFrame.String(), "Recovering audio") || !strings.Contains(busyFrame.String(), "Working...") {
		t.Fatalf("busy state not shown during recovery:\n%s", busyFrame.String())
	}

	close(release)
	select {
	case res := <-results:
		applyActionResult(res, results)
	case <-time.After(time.Second):
		t.Fatal("recovery action result timed out")
	}

	if uiBusy() {
		t.Fatal("uiBusy() remained true after recovery finished")
	}
	statusMu.RLock()
	msg, isErr := statusMessage, statusIsError
	statusMu.RUnlock()
	if isErr || !strings.Contains(msg, "Recovery sequence finished") || !strings.Contains(msg, "Check whether you can hear") {
		t.Fatalf("unexpected recovery status: err=%v msg=%q", isErr, msg)
	}
}

func TestSoundRecoverActionReportsErrorsAndIncompleteResult(t *testing.T) {
	withSoundTUIState(t)
	token := strings.Repeat("f", 64)
	node := pipewire.SoundNode{
		Target:      pipewire.SoundTarget{ID: 22, Token: token},
		Name:        "Jabra Evolve2 30 SE",
		Kind:        "output",
		Connection:  "usb",
		Volume:      intPtr(50),
		Muted:       boolPtr(false),
		Editable:    true,
		Recoverable: true,
	}
	updateSoundView(pipewire.SoundState{Available: true, Nodes: []pipewire.SoundNode{node}})
	soundDetailTarget = node.Target
	menuState = screenSoundDetail

	cases := []struct {
		name    string
		result  pipewire.RecoveryResult
		err     error
		wantErr string
	}{
		{
			name:    "backend error",
			err:     errors.New("start audio playback on this headset before running recovery"),
			wantErr: "start audio playback",
		},
		{
			name:    "incomplete sequence",
			result:  pipewire.RecoveryResult{SequenceCompleted: false, CaptureStopped: true},
			wantErr: "audio recovery did not finish",
		},
		{
			name:    "capture not stopped",
			result:  pipewire.RecoveryResult{SequenceCompleted: true, CaptureStopped: false},
			wantErr: "audio recovery did not finish",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			soundRecovererOverride = &fakeSoundRecoverer{
				fn: func(context.Context, pipewire.SoundTarget) (pipewire.RecoveryResult, error) {
					return tc.result, tc.err
				},
			}
			results := make(chan actionResult, 1)
			soundRecoverAction(results)
			select {
			case res := <-results:
				applyActionResult(res, results)
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for recovery result")
			}
			statusMu.RLock()
			msg, isErr := statusMessage, statusIsError
			statusMu.RUnlock()
			if !isErr || !strings.Contains(msg, tc.wantErr) {
				t.Fatalf("status = (err=%v, %q), want error containing %q", isErr, msg, tc.wantErr)
			}
		})
	}
}
