package main

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/history"
)

func editorFixture(t *testing.T, text bool) deviceSettingValue {
	t.Helper()
	withMenuState(t)
	old := activeSettingEditor
	t.Cleanup(func() { activeSettingEditor = old })
	width, height = 100, 30
	remote := &remoteSettingValue{Device: "headset", Key: "headset-name", Label: "Headset name", Value: "Original", Editable: true, Kind: "text", MaxBytes: 32,
		Target: &ipc.SettingTarget{ID: 1, Instance: strings.Repeat("a", 32)}}
	if !text {
		remote.Kind = "choice"
		remote.Key = "call-button"
		remote.Value = "Mute"
		remote.Choices = []string{"Busylight", "Call handling", "Mute", "Push to talk", "Speed dial", "None"}
	}
	return deviceSettingValue{Remote: remote}
}

func TestEqualizerEditorUsesNearestStepAndFineNavigation(t *testing.T) {
	setting := editorFixture(t, false)
	definition := equalizerDefinitionForTest(t, 0)
	setting.Remote.Key, setting.Remote.Label, setting.Remote.Value = "equalizer-60hz", "Equalizer 60 Hz", "1.33 dB"
	setting.Remote.Choices = nil
	for _, choice := range definition.Choices {
		setting.Remote.Choices = append(setting.Remote.Choices, choice.Name)
	}
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	if activeSettingEditor.choices[activeSettingEditor.choice] != "1.5 dB" {
		t.Fatal("off-step current value jumped to an endpoint", activeSettingEditor.choice)
	}
	results := make(chan actionResult, 1)
	handleSettingEditorKey(keyUp, results)
	if activeSettingEditor.choices[activeSettingEditor.choice] != "2.5 dB" {
		t.Fatal("normal arrow did not move one dB")
	}
	for _, event := range (&keyDecoder{}).feed([]byte("\x1b[1;2A")) {
		handleSettingEditorKey(event, results)
	}
	if activeSettingEditor.choices[activeSettingEditor.choice] != "3 dB" {
		t.Fatal("shift arrow did not move half a dB")
	}
	handleSettingEditorKey(keyDown, results)
	if activeSettingEditor.choices[activeSettingEditor.choice] != "2 dB" {
		t.Fatal("down arrow did not decrease gain")
	}
	for _, event := range (&keyDecoder{}).feed([]byte("\x1b[1;2B")) {
		handleSettingEditorKey(event, results)
	}
	if activeSettingEditor.choices[activeSettingEditor.choice] != "1.5 dB" {
		t.Fatal("shift down did not move half a dB")
	}
	handleSettingEditorKey(keyEscape, results)
	if activeSettingEditor != nil || len(results) != 0 {
		t.Fatal("navigation or cancel sent a setting change")
	}
	if navigationKey(keyFineUp) != keyUp || navigationKey(keyFineDown) != keyDown {
		t.Fatal("modified arrows changed navigation outside the editor")
	}
}

func TestRestartingGainEditorKeepsCurrentValueAndKeysAtMinimumSize(t *testing.T) {
	setting := editorFixture(t, false)
	definition := equalizerDefinitionForTest(t, 0)
	setting.Remote.Key, setting.Remote.Label, setting.Remote.Value = "equalizer-60hz", "Equalizer 60 Hz", "0 dB"
	setting.Remote.RequiresRestart = restartFlag(true)
	setting.Remote.Choices = nil
	for _, choice := range definition.Choices {
		setting.Remote.Choices = append(setting.Remote.Choices, choice.Name)
	}
	f := newRenderTarget(t, 40, 20)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	renderSettingEditor()
	if !strings.Contains(rowText(f, 9), "Current: 0 dB") || !strings.Contains(rowText(f, 10), "Shift .5dB") || !strings.Contains(rowText(f, 11), "May restart (model).") {
		t.Fatal("restart warning collided with gain controls", rowText(f, 9), rowText(f, 10), rowText(f, 11))
	}
	var all strings.Builder
	for row := 1; row <= f.height; row++ {
		all.WriteString(rowText(f, row))
		all.WriteByte('\n')
	}
	if !strings.Contains(all.String(), "Cancel") || !strings.Contains(all.String(), "Save") || !strings.Contains(all.String(), "(current)") {
		t.Fatal("restart warning hid choices or key hints", all.String())
	}
}

func TestRestartingToggleOpensEditorBeforeAnyWrite(t *testing.T) {
	setting := editorFixture(t, false)
	setting.Remote.Kind, setting.Remote.Key, setting.Remote.Value = "boolean", "sidetone", "On"
	setting.Remote.Choices = []string{"Off", "On"}
	setting.Remote.RequiresRestart = restartFlag(true)
	withDeviceState(t, devices{1: {deviceID: 1, deviceName: "Test", deviceConnection: deviceConnectionType_USB}}, 1, -1)
	oldValues := headsetSettingsValues
	t.Cleanup(func() { headsetSettingsValues = oldValues })
	headsetSettingsValues = []deviceSettingValue{setting}
	currentSelection = 0
	results := make(chan actionResult, 1)
	toggleSelectedSetting(settingScopeHeadset, results)
	if activeSettingEditor == nil || len(results) != 0 {
		t.Fatal("restart toggle saved without showing an editor")
	}
	handleSettingEditorKey(keyEscape, results)
	if activeSettingEditor != nil || len(results) != 0 || setting.Remote.Value != "On" {
		t.Fatal("cancel changed restarting toggle")
	}
}

func TestEqualizerOffStepEnterWithoutMovementDoesNotWrite(t *testing.T) {
	setting := editorFixture(t, false)
	definition := equalizerDefinitionForTest(t, 0)
	setting.Remote.Key, setting.Remote.Value = "equalizer-60hz", "1.33 dB"
	setting.Remote.Choices = nil
	for _, choice := range definition.Choices {
		setting.Remote.Choices = append(setting.Remote.Choices, choice.Name)
	}
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	writes := 0
	activeSettingEditor.save = func(string) error { writes++; return nil }
	results := make(chan actionResult, 1)
	handleSettingEditorKey(keyEnter, results)
	if activeSettingEditor != nil || writes != 0 || len(results) != 0 {
		t.Fatal("unmoved off-step editor sent a setting change")
	}
	choices := []string{"7.5 dB", "3 dB", "0 dB", "-3 dB"}
	for _, bad := range []string{"Unavailable", "NaN", "Inf", ""} {
		if got := closestEqualizerChoice(choices, bad); got != 2 {
			t.Fatal("invalid current value defaulted away from zero", bad, got)
		}
	}
}

func TestEqualizerEditorKeepsCurrentValueAndSaveHintsVisible(t *testing.T) {
	for _, size := range [][2]int{{40, 20}, {80, 24}, {120, 40}} {
		setting := editorFixture(t, false)
		definition := equalizerDefinitionForTest(t, 0)
		setting.Remote.Key, setting.Remote.Label, setting.Remote.Value = "equalizer-60hz", "Equalizer 60 Hz", "0 dB"
		setting.Remote.Choices = nil
		for _, choice := range definition.Choices {
			setting.Remote.Choices = append(setting.Remote.Choices, choice.Name)
		}
		target := newRenderTarget(t, size[0], size[1])
		if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
			t.Fatal(err)
		}
		renderSettingEditor()
		if !strings.Contains(rowText(target, 9), "Current: 0 dB") || !strings.Contains(rowText(target, 10), "Shift .5dB") {
			t.Fatal("current value or step hint was hidden", size)
		}
		text := ""
		for row := 1; row <= size[1]; row++ {
			text += rowText(target, row) + "\n"
		}
		if !strings.Contains(text, "Cancel") || !strings.Contains(text, "Save") {
			t.Fatal("editor key hints disappeared", size, text)
		}
		closeSettingEditor()
	}
}

func feedEditor(t *testing.T, decoder *keyDecoder, text []byte, results chan<- actionResult) {
	t.Helper()
	for _, event := range decoder.feed(text) {
		if handleKeyEvent(event, results) {
			t.Fatal("editor input quit the TUI")
		}
	}
}

func TestTextEditorKeepsQDigitsUnicodeAndDoesNotWriteOnCancel(t *testing.T) {
	setting := editorFixture(t, true)
	results := make(chan actionResult, 1)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	decoder := &keyDecoder{rawText: true}
	feedEditor(t, decoder, []byte("Work q123 ws \xc3"), results)
	feedEditor(t, decoder, []byte("\xa6"), results)
	if activeSettingEditor.text != "Work q123 ws æ" {
		t.Fatal(activeSettingEditor.text)
	}
	handleKeyEvent(keyBackspace, results)
	if !strings.HasSuffix(activeSettingEditor.text, " ") {
		t.Fatal("UTF-8 backspace split a codepoint")
	}
	handleKeyEvent(keyEscape, results)
	if activeSettingEditor != nil || len(results) != 0 || setting.Remote.Value != "Original" {
		t.Fatal("cancel changed a setting")
	}
}

func TestTextSettingListPreservesCase(t *testing.T) {
	setting := editorFixture(t, true)
	setting.Remote.Value = "Office q123 æ"
	if got := formatDeviceSetting(setting); got != "Headset name: Office q123 æ" {
		t.Fatal(got)
	}
}

func TestTextEditorHistoryPrivacy(t *testing.T) {
	if os.Getenv("JABRIDGE_EDITOR_HISTORY_CHILD") != "1" {
		root := t.TempDir()
		command := exec.Command(os.Args[0], "-test.run=^TestTextEditorHistoryPrivacy$")
		command.Env = append(os.Environ(), "JABRIDGE_EDITOR_HISTORY_CHILD=1", "JABRIDGE_HISTORY=on", "STATE_DIRECTORY=", "XDG_STATE_HOME="+root)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatal(string(output), err)
		}
		files, _ := filepath.Glob(filepath.Join(root, "jabridge", "history", "events-*.jsonl"))
		if len(files) == 0 {
			t.Fatal("privacy test did not record its control event")
		}
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "Private Qw123") {
				t.Fatal("typed text leaked into history")
			}
		}
		return
	}
	history.Configure("1.0.0-rc.23")
	history.Record(history.Event{Component: "tui", Action: "connect", Phase: "observed"})
	setting := editorFixture(t, true)
	results := make(chan actionResult, 1)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{}); err != nil {
		t.Fatal(err)
	}
	feedEditor(t, &keyDecoder{rawText: true}, []byte("Private Qw123"), results)
	handleKeyEvent(keyEscape, results)
}

func TestTextEditorPasteCannotSubmitAndRespectsByteLimit(t *testing.T) {
	setting := editorFixture(t, true)
	setting.Remote.MaxBytes = 8
	results := make(chan actionResult, 1)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{}); err != nil {
		t.Fatal(err)
	}
	feedEditor(t, &keyDecoder{rawText: true}, []byte("\x1b[200~q123\nwsabcdefghijkl\x1b[201~"), results)
	if activeSettingEditor == nil || len(results) != 0 || len(activeSettingEditor.text) > 8 {
		t.Fatal("paste submitted or exceeded text limit")
	}
	for _, event := range (&keyDecoder{rawText: true}).feed([]byte("\x1b[200~22q\x1b[201~")) {
		if navigationKey(event) != keyNone {
			t.Fatal("paste became a menu action")
		}
	}
}

func TestChoicePickerOnlySavesOnEnter(t *testing.T) {
	setting := editorFixture(t, false)
	results := make(chan actionResult, 1)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{}); err != nil {
		t.Fatal(err)
	}
	saved := make(chan string, 1)
	activeSettingEditor.save = func(value string) error { saved <- value; return nil }
	handleKeyEvent(keyDown, results)
	if len(saved) != 0 || activeSettingEditor.choice != 3 {
		t.Fatal("moving selection wrote a value")
	}
	handleKeyEvent(keyEnter, results)
	select {
	case got := <-saved:
		if got != "Push to talk" {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("save did not run")
	}
	select {
	case result := <-results:
		if result.err != nil {
			t.Fatal(result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("no save result")
	}
	if activeSettingEditor != nil {
		t.Fatal("editor did not close")
	}
}

func TestEscapeAndModifiedCSISequencesDoNotLeakCharacters(t *testing.T) {
	d := &keyDecoder{rawText: true}
	if events := d.feed([]byte{27}); len(events) != 0 {
		t.Fatal(events)
	}
	if got := d.flushEscape(time.Now().Add(time.Second)); got != keyEscape {
		t.Fatal(got)
	}
	for _, event := range d.feed([]byte("\x1b[1;5A\x1b[31m")) {
		if event != keyUp {
			t.Fatal("CSI parameters became text", event)
		}
	}
	if events := d.feed([]byte("\x1b[113;1:3u")); len(events) != 0 {
		t.Fatal("key release repeated an action")
	}
}

func TestSettingTargetRejectsRecycledIDsAndServiceInstances(t *testing.T) {
	withDeviceState(t, make(devices), -1, -1)
	first := &jabra_DeviceInfo{productID: 0x24b7, deviceName: "Test"}
	addDevice(first)
	old := settingTarget(deviceForID(first.deviceID))
	deviceStateMu.Lock()
	delete(deviceManager, int(first.deviceID))
	deviceStateMu.Unlock()
	replacement := &jabra_DeviceInfo{productID: 0x24b7, deviceName: "Test"}
	addDevice(replacement)
	if first.deviceID != replacement.deviceID {
		t.Fatal("test did not reuse numeric ID")
	}
	if err := validateSettingTarget(deviceForID(replacement.deviceID), old); err == nil {
		t.Fatal("accepted a stale editor")
	}
	if err := validateSettingTarget(deviceForID(replacement.deviceID), settingTarget(replacement)); err != nil {
		t.Fatal(err)
	}
}

func TestPickerScrollAndTextHintRender(t *testing.T) {
	setting := editorFixture(t, false)
	setting.Remote.Choices = nil
	for i := range 30 {
		setting.Remote.Choices = append(setting.Remote.Choices, strings.Repeat("x", i+1))
	}
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{}); err != nil {
		t.Fatal(err)
	}
	f := newRenderTarget(t, 100, 30)
	activeSettingEditor.choice = 29
	renderSettingEditor()
	_, _, bottom := panelBounds()
	if !strings.Contains(rowText(f, bottom-2), strings.Repeat("x", 30)) {
		t.Fatal("last choice is not visible")
	}
}

func numericEditorFixture(t *testing.T, value string, hasBounds bool, minVal, maxVal int64, maxBytes int) deviceSettingValue {
	t.Helper()
	withMenuState(t)
	old := activeSettingEditor
	t.Cleanup(func() { activeSettingEditor = old })
	width, height = 100, 30
	return deviceSettingValue{Text: &textSettingValue{
		Catalog: settingCatalogMetadata{Group: "Audio"},
		Definition: textSettingDefinition{
			Key:       "ringer-volume",
			Label:     "Ringer volume",
			Help:      "Adjust ringtone level.",
			Writable:  true,
			Numeric:   true,
			HasBounds: hasBounds,
			Min:       minVal,
			Max:       maxVal,
			MaxBytes:  maxBytes,
		},
		Value:    value,
		Editable: true,
	}}
}

func TestTUINumericEditorStepperAndClamping(t *testing.T) {
	setting := numericEditorFixture(t, "5", true, 1, 10, 12)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	if !activeSettingEditor.numericMode || !activeSettingEditor.hasBounds || activeSettingEditor.minValue != 1 || activeSettingEditor.maxValue != 10 {
		t.Fatalf("unexpected numeric editor state: %+v", activeSettingEditor)
	}
	saved := make(chan string, 1)
	activeSettingEditor.save = func(value string) error { saved <- value; return nil }
	results := make(chan actionResult, 1)

	handleSettingEditorKey(keyUp, results)
	if activeSettingEditor.text != "6" {
		t.Fatalf("up arrow = %q, want 6", activeSettingEditor.text)
	}
	handleSettingEditorKey(keyDown, results)
	if activeSettingEditor.text != "5" {
		t.Fatalf("down arrow = %q, want 5", activeSettingEditor.text)
	}
	for _, event := range (&keyDecoder{rawText: true}).feed([]byte("\x1b[1;2A")) {
		handleSettingEditorKey(event, results)
	}
	if activeSettingEditor.text != "10" {
		t.Fatalf("shift+up = %q, want 10", activeSettingEditor.text)
	}
	handleSettingEditorKey(keyUp, results)
	if activeSettingEditor.text != "10" {
		t.Fatalf("up at max = %q, want 10", activeSettingEditor.text)
	}
	for _, event := range (&keyDecoder{rawText: true}).feed([]byte("\x1b[1;2B")) {
		handleSettingEditorKey(event, results)
	}
	if activeSettingEditor.text != "5" {
		t.Fatalf("shift+down = %q, want 5", activeSettingEditor.text)
	}
	for _, event := range (&keyDecoder{rawText: true}).feed([]byte("\x1b[1;2B")) {
		handleSettingEditorKey(event, results)
	}
	if activeSettingEditor.text != "1" {
		t.Fatalf("shift+down clamped = %q, want 1", activeSettingEditor.text)
	}
	handleSettingEditorKey(keyDown, results)
	if activeSettingEditor.text != "1" {
		t.Fatalf("down at min = %q, want 1", activeSettingEditor.text)
	}

	handleSettingEditorKey(keyEnter, results)
	select {
	case got := <-saved:
		if got != "1" {
			t.Fatalf("saved = %q, want 1", got)
		}
	case <-time.After(time.Second):
		t.Fatal("save did not run")
	}
	select {
	case result := <-results:
		if result.err != nil {
			t.Fatal(result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing save result")
	}
	if activeSettingEditor != nil {
		t.Fatal("editor did not close after valid numeric save")
	}
}

func TestTUINumericEditorNegativeAndUnboundedInputFiltering(t *testing.T) {
	// Non-negative range rejects '-' and non-digits without destroying initial value.
	nonNeg := numericEditorFixture(t, "2", true, 0, 3, 12)
	if err := openSettingEditor(settingScopeHeadset, nonNeg, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	results := make(chan actionResult, 1)
	decoder := &keyDecoder{rawText: true}
	feedEditor(t, decoder, []byte("-a+ \xc3\xa6"), results)
	if activeSettingEditor.text != "2" || !activeSettingEditor.replaceText || activeSettingEditor.validationErr == "" {
		t.Fatalf("invalid chars modified value or missed error: text=%q replace=%t err=%q", activeSettingEditor.text, activeSettingEditor.replaceText, activeSettingEditor.validationErr)
	}
	feedEditor(t, decoder, []byte("3"), results)
	if activeSettingEditor.text != "3" || activeSettingEditor.validationErr != "" {
		t.Fatalf("valid digit failed: text=%q err=%q", activeSettingEditor.text, activeSettingEditor.validationErr)
	}
	closeSettingEditor()

	// Negative bounds allow a single leading '-' only.
	neg := numericEditorFixture(t, "0", true, -6, 6, 12)
	if err := openSettingEditor(settingScopeHeadset, neg, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	saved := make(chan string, 1)
	activeSettingEditor.save = func(value string) error { saved <- value; return nil }
	feedEditor(t, decoder, []byte("--4-"), results)
	if activeSettingEditor.text != "-4" {
		t.Fatalf("negative filtering produced %q, want -4", activeSettingEditor.text)
	}
	handleSettingEditorKey(keyFineDown, results)
	if activeSettingEditor.text != "-6" || activeSettingEditor.validationErr != "" {
		t.Fatalf("shift+down on negative bounds = %q (err=%q), want -6", activeSettingEditor.text, activeSettingEditor.validationErr)
	}
	handleSettingEditorKey(keyEnter, results)
	select {
	case got := <-saved:
		if got != "-6" {
			t.Fatalf("saved = %q, want -6", got)
		}
	case <-time.After(time.Second):
		t.Fatal("negative save did not run")
	}
	<-results

	// Unbounded numeric accepts leading '-' and saturates without int64 wraparound even when MaxBytes == 0.
	unbounded := numericEditorFixture(t, "0", false, 0, 0, 0)
	if err := openSettingEditor(settingScopeHeadset, unbounded, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	feedEditor(t, decoder, []byte("-12"), results)
	if activeSettingEditor.text != "-12" {
		t.Fatalf("unbounded negative = %q, want -12", activeSettingEditor.text)
	}
	handleSettingEditorKey(keyDown, results)
	if activeSettingEditor.text != "-13" {
		t.Fatalf("unbounded down = %q, want -13", activeSettingEditor.text)
	}
	handleSettingEditorKey(keyFineUp, results)
	if activeSettingEditor.text != "-8" {
		t.Fatalf("unbounded shift+up = %q, want -8", activeSettingEditor.text)
	}
	activeSettingEditor.text = strconv.FormatInt(math.MaxInt64, 10)
	handleSettingEditorKey(keyFineUp, results)
	if activeSettingEditor.text != strconv.FormatInt(math.MaxInt64, 10) {
		t.Fatalf("max int64 wrapped to %q", activeSettingEditor.text)
	}
	closeSettingEditor()
}

func TestTUINumericEditorValidationBlocksBadSubmitsAndNormalizes(t *testing.T) {
	setting := numericEditorFixture(t, "5", true, 1, 10, 12)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	writes := 0
	saved := make(chan string, 2)
	activeSettingEditor.save = func(value string) error { writes++; saved <- value; return nil }
	results := make(chan actionResult, 2)
	decoder := &keyDecoder{rawText: true}

	// Empty input is blocked before backend submission.
	handleSettingEditorKey(keyClearText, results)
	handleSettingEditorKey(keyEnter, results)
	if activeSettingEditor == nil || activeSettingEditor.validationErr == "" || writes != 0 || len(results) != 0 {
		t.Fatalf("empty numeric submit was not blocked: editor=%v err=%q writes=%d", activeSettingEditor != nil, activeSettingEditor.validationErr, writes)
	}

	// Below minimum is blocked.
	feedEditor(t, decoder, []byte("0"), results)
	handleSettingEditorKey(keyEnter, results)
	if activeSettingEditor == nil || !strings.Contains(activeSettingEditor.validationErr, "1..10") || writes != 0 {
		t.Fatalf("below-min submit was not blocked: err=%q writes=%d", activeSettingEditor.validationErr, writes)
	}

	// Above maximum (including pasted mixed text) is blocked and never submits on newline.
	handleSettingEditorKey(keyClearText, results)
	feedEditor(t, decoder, []byte("\x1b[200~a9b9\n\x1b[201~"), results)
	if activeSettingEditor == nil || activeSettingEditor.text != "99" || writes != 0 {
		t.Fatalf("paste failed: text=%q writes=%d", activeSettingEditor.text, writes)
	}
	handleSettingEditorKey(keyEnter, results)
	if activeSettingEditor == nil || !strings.Contains(activeSettingEditor.validationErr, "1..10") || writes != 0 {
		t.Fatalf("above-max submit was not blocked: err=%q writes=%d", activeSettingEditor.validationErr, writes)
	}

	// Stepping down from out-of-range snaps cleanly to max and clears the error.
	handleSettingEditorKey(keyDown, results)
	if activeSettingEditor.text != "10" || activeSettingEditor.validationErr != "" {
		t.Fatalf("step down from out-of-range = %q err=%q", activeSettingEditor.text, activeSettingEditor.validationErr)
	}

	// Leading zeros equal to original value count as no-op and do not write.
	handleSettingEditorKey(keyClearText, results)
	feedEditor(t, decoder, []byte("05"), results)
	handleSettingEditorKey(keyEnter, results)
	if activeSettingEditor != nil || writes != 0 {
		t.Fatalf("canonical no-op unexpectedly wrote or stayed open: open=%t writes=%d", activeSettingEditor != nil, writes)
	}

	// Bare '-' on negative-bounded setting is rejected; '-0' normalizes to '0'.
	neg := numericEditorFixture(t, "2", true, -5, 5, 12)
	if err := openSettingEditor(settingScopeHeadset, neg, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	activeSettingEditor.save = func(value string) error { writes++; saved <- value; return nil }
	handleSettingEditorKey(keyClearText, results)
	feedEditor(t, decoder, []byte("-"), results)
	handleSettingEditorKey(keyEnter, results)
	if activeSettingEditor == nil || activeSettingEditor.validationErr == "" || writes != 0 {
		t.Fatalf("bare minus submit was not blocked: err=%q writes=%d", activeSettingEditor.validationErr, writes)
	}
	feedEditor(t, decoder, []byte("0"), results)
	handleSettingEditorKey(keyEnter, results)
	select {
	case got := <-saved:
		if got != "0" {
			t.Fatalf("-0 saved as %q, want 0", got)
		}
	case <-time.After(time.Second):
		t.Fatal("normalized save did not run")
	}
	<-results
}

func TestTUINumericAndTextEditorRenderRangeInlineErrorAndDetailLine(t *testing.T) {
	for _, size := range [][2]int{{40, 20}, {80, 24}, {100, 30}} {
		setting := numericEditorFixture(t, "5", true, 1, 10, 12)
		setting.Text.Catalog.Restart = restartFlag(true)
		f := newRenderTarget(t, size[0], size[1])
		if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
			t.Fatal(err)
		}
		// Trigger an out-of-range inline error before rendering.
		results := make(chan actionResult, 1)
		feedEditor(t, &keyDecoder{rawText: true}, []byte("99"), results)
		handleSettingEditorKey(keyEnter, results)
		renderSettingEditor()

		var all strings.Builder
		for row := 1; row <= size[1]; row++ {
			all.WriteString(rowText(f, row))
			all.WriteByte('\n')
		}
		rendered := all.String()
		if strings.Contains(rendered, "bytes") {
			t.Fatalf("numeric editor showed byte counter at %v:\n%s", size, rendered)
		}
		wantDetail := "Audio: Adjust ringtone level."
		if size[0] <= 40 {
			wantDetail = "Audio: Adjust rington..."
		}
		for _, want := range []string{"Range: 1..10", "99", "Out of range (1..10)", wantDetail, "Esc Cancel", "Enter Save"} {
			if !strings.Contains(rendered, want) {
				t.Fatalf("missing %q in numeric editor at %v:\n%s", want, size, rendered)
			}
		}
		closeSettingEditor()
	}

	// Unbounded numeric setting renders integer range hint without byte counter.
	unbounded := numericEditorFixture(t, "1033", false, 0, 0, 12)
	f := newRenderTarget(t, 80, 24)
	if err := openSettingEditor(settingScopeHeadset, unbounded, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
		t.Fatal(err)
	}
	renderSettingEditor()
	var unboundedRendered strings.Builder
	for row := 1; row <= 24; row++ {
		unboundedRendered.WriteString(rowText(f, row))
		unboundedRendered.WriteByte('\n')
	}
	if strings.Contains(unboundedRendered.String(), "bytes") || !strings.Contains(unboundedRendered.String(), "Range: integer") {
		t.Fatalf("unbounded numeric editor rendered unexpectedly:\n%s", unboundedRendered.String())
	}
	closeSettingEditor()

	// String text editor still renders byte count AND keeps detailLine() help text visible.
	textSetting := editorFixture(t, true)
	textSetting.Remote.Group = "General"
	textSetting.Remote.Help = "Name shown to other devices."
	for _, size := range [][2]int{{40, 20}, {80, 24}} {
		f := newRenderTarget(t, size[0], size[1])
		if err := openSettingEditor(settingScopeHeadset, textSetting, &jabra_DeviceInfo{deviceName: "Test"}); err != nil {
			t.Fatal(err)
		}
		renderSettingEditor()
		var all strings.Builder
		for row := 1; row <= size[1]; row++ {
			all.WriteString(rowText(f, row))
			all.WriteByte('\n')
		}
		rendered := all.String()
		for _, want := range []string{"Original", "8/32 bytes", "General: Name shown", "Esc Cancel", "Enter Save"} {
			if !strings.Contains(rendered, want) {
				t.Fatalf("missing %q in text editor at %v:\n%s", want, size, rendered)
			}
		}
		closeSettingEditor()
	}
}
