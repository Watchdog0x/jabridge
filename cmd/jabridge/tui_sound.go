package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

type tuiSoundRecoverer interface {
	RecoverSound(ctx context.Context, target pipewire.SoundTarget) (pipewire.RecoveryResult, error)
}

var soundViewMu sync.RWMutex
var soundView = pipewire.SoundState{Error: "Checking PipeWire"}

// Selection, editor, and test-override fields are owned only by the UI event loop.
var soundSelectionToken string
var soundDetailTarget pipewire.SoundTarget
var soundEditVolume int
var soundMusicConfirm bool
var soundRecovererOverride tuiSoundRecoverer

type soundDetailActionKind int

const (
	soundDetailVolume soundDetailActionKind = iota
	soundDetailMute
	soundDetailDefault
	soundDetailModeMusic
	soundDetailModeCalls
	soundDetailRecover
	soundDetailBack
)

type soundDetailItem struct {
	label  string
	action soundDetailActionKind
}

func currentSoundRecoverer() (tuiSoundRecoverer, bool) {
	if soundRecovererOverride != nil {
		return soundRecovererOverride, true
	}
	backend := currentTUIBackend()
	if backend == nil {
		return nil, false
	}
	recoverer, ok := any(backend).(tuiSoundRecoverer)
	return recoverer, ok
}

func soundNodeCanRecover(node pipewire.SoundNode) bool {
	if _, ok := currentSoundRecoverer(); !ok {
		return false
	}
	return node.Recoverable && node.Kind == "output" && node.Connection == "usb" && node.Editable && node.Target.ID > 0 && node.Target.Token != ""
}

func soundNodeRowValue(node pipewire.SoundNode) string {
	value := "unavailable"
	if node.AboveLimit {
		value = ">100%"
	} else if node.Volume != nil {
		value = fmt.Sprintf("%d%%", *node.Volume)
	}
	if node.Muted != nil && *node.Muted {
		value += " muted"
	}
	if node.Default {
		value += " default"
	}
	if node.Channels > 0 {
		value += fmt.Sprintf(" %dch", node.Channels)
	}
	if node.AudioMode != "" && node.AudioMode != "unknown" {
		value += " " + node.AudioMode
	}
	if !node.Editable {
		value += " [read only]"
	}
	return value
}

func soundDetailEntries(node pipewire.SoundNode) []soundDetailItem {
	volume, mute := "unavailable", "unavailable"
	if node.AboveLimit {
		volume = ">100%"
	} else if node.Volume != nil {
		volume = fmt.Sprintf("%d%%", *node.Volume)
	}
	if node.Muted != nil {
		mute = onOff(*node.Muted)
	}
	items := []soundDetailItem{
		{label: "Volume: " + volume, action: soundDetailVolume},
		{label: "Mute: " + mute, action: soundDetailMute},
		{label: "Use as default " + node.Kind, action: soundDetailDefault},
	}
	if len(node.Modes) > 0 {
		items = append(items,
			soundDetailItem{label: "Music (headset mic off)", action: soundDetailModeMusic},
			soundDetailItem{label: "Calls (headset mic available)", action: soundDetailModeCalls},
		)
	}
	if soundNodeCanRecover(node) {
		items = append(items, soundDetailItem{label: "Recover audio", action: soundDetailRecover})
	}
	return append(items, soundDetailItem{label: "Back", action: soundDetailBack})
}

func soundDetailItems(node pipewire.SoundNode) []string {
	entries := soundDetailEntries(node)
	items := make([]string, len(entries))
	for i, entry := range entries {
		items[i] = entry.label
	}
	return items
}

func soundRecoverAction(results chan<- actionResult) {
	if uiBusy() {
		return
	}
	recoverer, ok := currentSoundRecoverer()
	if !ok {
		setStatus("Audio recovery unavailable; update and restart the service", true)
		return
	}
	target := soundDetailTarget
	node, ok := soundTargetNode(target)
	if !ok {
		setStatus("Audio device changed. Reopen Sound.", true)
		return
	}
	if !node.Recoverable || node.Kind != "output" || node.Connection != "usb" || !node.Editable || node.Target.ID <= 0 || node.Target.Token == "" {
		setStatus("Audio recovery is only available for supported USB outputs", true)
		return
	}
	setStatus("Recovering audio (briefly opens mic, audio discarded)...", false)
	runUIActionMessage(results, func() (string, error) {
		ctx, cancel := context.WithTimeout(currentUIResultContext(), 25*time.Second)
		defer cancel()
		result, err := recoverer.RecoverSound(ctx, target)
		if err != nil {
			return "", err
		}
		if !result.SequenceCompleted || !result.CaptureStopped {
			return "", errors.New("audio recovery did not finish")
		}
		if currentTUIBackend() != nil {
			var state pipewire.SoundState
			if err := tuiIPCCall("sound.list", nil, &state); err == nil {
				updateSoundView(state)
			}
		}
		return "Recovery sequence finished. Temporary capture stopped. Check whether you can hear playback now.", nil
	})
}

func soundVolumeStep(event keyEvent) (int, bool) {
	switch event {
	case keyFineUp, keyPageUp:
		return 5, true
	case keyFineDown, keyPageDown:
		return -5, true
	}
	if event >= keyRuneBase && event < keyPasteBase {
		switch rune(event - keyRuneBase) {
		case '+', '=':
			return 5, true
		case '-', '_':
			return -5, true
		}
	}
	switch navigationKey(event) {
	case keyUp:
		return 1, true
	case keyDown:
		return -1, true
	}
	return 0, false
}

func soundModeAction(results chan<- actionResult, mode string) {
	target := soundDetailTarget
	node, ok := soundTargetNode(target)
	if !ok {
		setStatus("Audio device changed; reopen Sound", true)
		return
	}
	if !node.Editable || !strings.Contains("|"+strings.Join(node.Modes, "|")+"|", "|"+mode+"|") {
		setStatus("This audio mode is not available", true)
		return
	}
	if mode == "music" && node.MicrophoneBusy && !soundMusicConfirm {
		soundMusicConfirm = true
		requestUIRedraw()
		return
	}
	soundMusicConfirm = false
	menuState = screenSound
	setStatus("Changing audio profile...", false)
	runUIAction(results, "Audio profile read back. Music disables the headset microphone; Calls restores it.", func() error {
		var state pipewire.SoundState
		if err := tuiIPCCall("sound.mode", map[string]any{"target": target, "mode": mode}, &state); err != nil {
			return err
		}
		updateSoundView(state)
		return nil
	})
}

func updateSoundView(state pipewire.SoundState) {
	soundViewMu.Lock()
	changed := !reflect.DeepEqual(soundView, state)
	soundView = state
	soundViewMu.Unlock()
	if changed {
		requestUIRedraw()
	}
}
func currentSoundView() pipewire.SoundState {
	soundViewMu.RLock()
	defer soundViewMu.RUnlock()
	return soundView
}
func soundTargetNode(target pipewire.SoundTarget) (pipewire.SoundNode, bool) {
	for _, node := range currentSoundView().Nodes {
		if node.Target == target {
			return node, true
		}
	}
	return pipewire.SoundNode{}, false
}
func rememberSoundSelection() {
	if menuState != screenSound {
		return
	}
	nodes := currentSoundView().Nodes
	if currentSelection >= 0 && currentSelection < len(nodes) {
		soundSelectionToken = nodes[currentSelection].Target.Token
	}
}
func syncSoundSelection() {
	if menuState != screenSound {
		return
	}
	nodes := currentSoundView().Nodes
	for i, node := range nodes {
		if node.Target.Token != "" && node.Target.Token == soundSelectionToken {
			currentSelection = i
			return
		}
	}
	currentSelection = clampSelection(currentSelection, len(nodes))
	rememberSoundSelection()
}
func soundAction(results chan<- actionResult, action string, percent int, mode string) {
	target := soundDetailTarget
	node, ok := soundTargetNode(target)
	if !ok {
		setStatus("Audio device changed. Reopen Sound.", true)
		return
	}
	if !node.Editable {
		setStatus("Audio identity is not verified. Controls are read only.", true)
		return
	}
	params := map[string]any{"target": target}
	if action == "volume" {
		params["percent"] = percent
	}
	if action == "mute" {
		params["mode"] = mode
	}
	message := "Sound change read back"

	runUIAction(results, message, func() error {
		var changed pipewire.SoundNode
		if err := tuiIPCCall("sound."+action, params, &changed); err != nil {
			return err
		}
		var state pipewire.SoundState
		if err := tuiIPCCall("sound.list", nil, &state); err != nil {
			return err
		}
		updateSoundView(state)
		return nil
	})
}
func handleSoundEnter(results chan<- actionResult) {
	if menuState == screenSound {
		nodes := currentSoundView().Nodes
		if currentSelection < 0 || currentSelection >= len(nodes) {
			return
		}
		soundDetailTarget = nodes[currentSelection].Target
		soundMusicConfirm = false
		menuState = screenSoundDetail
		currentSelection = 0
		return
	}
	node, ok := soundTargetNode(soundDetailTarget)
	if !ok {
		setStatus("Audio device changed. Go back and select it again.", true)
		return
	}
	entries := soundDetailEntries(node)
	if currentSelection < 0 || currentSelection >= len(entries) {
		return
	}
	switch entries[currentSelection].action {
	case soundDetailVolume:
		if !node.Editable || node.Volume == nil {
			setStatus("Volume is unavailable or read only", true)
			return
		}
		soundEditVolume = *node.Volume
		menuState = screenSoundVolume
	case soundDetailMute:
		soundAction(results, "mute", 0, "toggle")
	case soundDetailDefault:
		soundAction(results, "default", 0, "")
	case soundDetailModeMusic:
		soundModeAction(results, "music")
	case soundDetailModeCalls:
		soundModeAction(results, "calls")
	case soundDetailRecover:
		soundRecoverAction(results)
	case soundDetailBack:
		menuState = screenSound
		currentSelection = 0
		syncSoundSelection()
	}
}
func handleSoundVolumeKey(event keyEvent, results chan<- actionResult) {
	if delta, ok := soundVolumeStep(event); ok {
		soundEditVolume = min(100, max(0, soundEditVolume+delta))
		requestUIRedraw()
		return
	}
	switch navigationKey(event) {
	case keyEnter:
		menuState = screenSoundDetail
		currentSelection = 0
		soundAction(results, "volume", soundEditVolume, "")
	case keyBack, keyEscape:
		menuState = screenSoundDetail
		currentSelection = 0
		setStatus("Volume edit cancelled", false)
	}
	requestUIRedraw()
}

func renderSound() {
	drawingBox()
	state := currentSoundView()
	drawListHeading("Sound", currentSelection, len(state.Nodes))
	if !state.Available {
		drawCentered(9, trimToWidth(state.Error, max(12, width-18)), false)
		drawSplitActionBar([]string{"Q Back"}, nil)
		return
	}
	if len(state.Nodes) == 0 {
		drawCentered(9, "No Jabra audio detected", false)
		drawCentered(11, "Connect USB or use your desktop Bluetooth settings.", false)
	}
	_, _, bottom := panelBounds()
	visible := max(1, bottom-9)
	offset, end := listWindow(currentSelection, len(state.Nodes), visible)
	drawListWindowHint(8, offset, end, len(state.Nodes))
	for i := offset; i < end; i++ {
		node := state.Nodes[i]
		label := fmt.Sprintf("%s %d: %s (%s)", node.Kind, node.Target.ID, node.Name, node.Connection)
		drawLabelValue(9+i-offset, label, soundNodeRowValue(node), i == currentSelection)
	}
	drawSplitActionBar([]string{hintBack}, []string{hintMove, hintOpen})
}

func soundDetailInfoLine(node pipewire.SoundNode) string {
	info := fmt.Sprintf("%s: %s (%s)", node.Kind, node.Name, node.Connection)
	if node.AudioMode != "" && node.AudioMode != "unknown" {
		info = fmt.Sprintf("%s: %s (%s; mode %s)", node.Kind, node.Name, node.Connection, node.AudioMode)
	}
	if !node.Editable {
		info += " [read only]"
	}
	return info
}

func soundDetailNote(node pipewire.SoundNode, entries []soundDetailItem) string {
	if node.Note != "" {
		return node.Note
	}
	if currentSelection >= 0 && currentSelection < len(entries) && entries[currentSelection].action == soundDetailRecover {
		return "Briefly opens headset mic and restarts playback; captured audio is discarded."
	}
	return ""
}

func renderSoundDetail() {
	drawingBox()
	node, ok := soundTargetNode(soundDetailTarget)
	if !ok {
		drawCentered(9, "Audio device changed. Go back and select it again.", false)
		drawSplitActionBar([]string{"Q Back"}, nil)
		return
	}
	left, right, bottom := panelBounds()
	infoRow, startRow := 8, 10
	if height < 22 {
		infoRow, startRow = 7, 8
	}
	entries := soundDetailEntries(node)
	drawListHeading("Sound controls", currentSelection, len(entries))
	drawCentered(infoRow, soundDetailInfoLine(node), false)
	if soundMusicConfirm {
		drawCentered(min(startRow, bottom-2), "Music will disable this headset microphone.", false)
		drawCentered(min(startRow+2, bottom-1), "This can interrupt a call or recording.", false)
		drawSplitActionBar([]string{"Q Cancel"}, []string{"Enter Use music"})
		return
	}
	if menuState == screenSoundVolume {
		drawCenteredStyled(min(11, bottom-2), fmt.Sprintf("%d%%", soundEditVolume), styleTitle)
		if bottom-1 > 12 {
			drawCentered(min(13, bottom-2), "↑/↓ ±1%  ·  Shift+↑/↓ or +/- ±5%", false)
		}
		drawCentered(min(15, bottom-1), "Nothing changes until you press Enter.", false)
		drawSplitActionBar([]string{"Q/Esc Cancel"}, []string{"↑/↓ 1%", "+/- 5%", "Enter Save"})
		return
	}
	note := soundDetailNote(node, entries)
	listBottom := bottom
	if note != "" && bottom-startRow >= 2 {
		listBottom = bottom - 1
	}
	start, end := listWindow(currentSelection, len(entries), max(1, listBottom-startRow))
	if startRow-1 > infoRow {
		drawListWindowHint(startRow-1, start, end, len(entries))
	}
	for i := start; i < end; i++ {
		drawListItem(startRow+i-start, left+4, entries[i].label, i == currentSelection)
	}
	if note != "" {
		noteRow := startRow + (end - start)
		if noteRow+1 < bottom {
			noteRow++
		}
		if noteRow < bottom {
			drawListItem(noteRow, left+4, trimToWidth(note, max(12, right-left-8)), false)
		}
	}
	if uiBusy() {
		drawSplitActionBar([]string{"Q Back"}, []string{"Working..."})
		return
	}
	enterHint := "Enter Change"
	if currentSelection >= 0 && currentSelection < len(entries) && entries[currentSelection].action == soundDetailRecover {
		enterHint = "Enter Recover"
	}
	drawSplitActionBar([]string{"Q Back"}, []string{"Up/Down Select", enterHint})
}
