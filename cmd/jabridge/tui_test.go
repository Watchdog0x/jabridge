package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
)

// withMenuState saves and restores the globals the menu and render tests poke.
func withMenuState(t *testing.T) {
	t.Helper()
	activityMu.Lock()
	oldActivities := activities
	activities = map[uint64]uiActivity{}
	activityMu.Unlock()
	oldState := menuState
	oldSelection := currentSelection
	oldSelectionID := startMenuSelectionID
	oldMenu := startMenu
	oldWidth, oldHeight := width, height
	oldScreen := screen
	oldResetConfirmUntil := resetConfirmUntil
	oldForgetConfirmUntil := forgetConfirmUntil
	oldForgetConfirmKey := forgetConfirmKey
	oldFirmwareTargetID := firmwareTargetID
	oldFirmwareTargetIndex := firmwareTargetIndex
	oldFirmwareTargetItems := firmwareTargetItems
	oldFilterQuery := settingsFilterQuery
	oldFilterActive := settingsFilterActive
	oldDongleLoading := dongleSettingsLoading
	oldDongleGen := dongleSettingsGeneration
	oldDongleLines := dongleSettingsLines
	oldDongleValues := dongleSettingsValues
	oldHeadsetLoading := headsetSettingsLoading
	oldHeadsetGen := headsetSettingsGeneration
	oldHeadsetScope := headsetSettingsScope
	oldHeadsetLines := headsetSettingsLines
	oldHeadsetValues := headsetSettingsValues
	oldButtonsView := buttonsView
	oldBusylightView := busylightView
	oldDiagnosticsView := diagnosticsView
	oldAppUpdateView := appUpdateView
	oldAppUpdateGen := appUpdateGeneration
	settingsFilterQuery = ""
	settingsFilterActive = false
	t.Cleanup(func() {
		activityMu.Lock()
		activities = oldActivities
		activityMu.Unlock()
		menuState = oldState
		currentSelection = oldSelection
		startMenuSelectionID = oldSelectionID
		startMenu = oldMenu
		width, height = oldWidth, oldHeight
		screen = oldScreen
		resetConfirmUntil = oldResetConfirmUntil
		forgetConfirmUntil = oldForgetConfirmUntil
		forgetConfirmKey = oldForgetConfirmKey
		firmwareTargetID = oldFirmwareTargetID
		firmwareTargetIndex = oldFirmwareTargetIndex
		firmwareTargetItems = oldFirmwareTargetItems
		settingsFilterQuery = oldFilterQuery
		settingsFilterActive = oldFilterActive
		dongleSettingsLoading = oldDongleLoading
		dongleSettingsGeneration = oldDongleGen
		dongleSettingsLines = oldDongleLines
		dongleSettingsValues = oldDongleValues
		headsetSettingsLoading = oldHeadsetLoading
		headsetSettingsGeneration = oldHeadsetGen
		headsetSettingsScope = oldHeadsetScope
		headsetSettingsLines = oldHeadsetLines
		headsetSettingsValues = oldHeadsetValues
		buttonsView = oldButtonsView
		busylightView = oldBusylightView
		diagnosticsView = oldDiagnosticsView
		appUpdateView = oldAppUpdateView
		appUpdateGeneration = oldAppUpdateGen
	})
}

// rowText returns the plain characters of a 1-based frame row.
func rowText(f *frame, row int) string {
	var b strings.Builder
	for col := 1; col <= f.width; col++ {
		b.WriteRune(f.cells[(row-1)*f.width+col-1].ch)
	}
	return b.String()
}

// The help row is reserved for the whole list so selection does not move it.
func TestSettingHelpKeepsListRowsStableAndScrollReachable(t *testing.T) {
	withMenuState(t)
	values := make([]deviceSettingValue, 25)
	for index := range values {
		values[index] = deviceSettingValue{Remote: &remoteSettingValue{Key: fmt.Sprintf("test%d", index), Label: fmt.Sprintf("Setting %d", index), Value: "On", Editable: true, Choices: []string{"Off", "On"}}}
	}
	values[0].Remote.Help = "Off uses tones. Some voice prompts may remain."
	for _, selected := range []int{0, 1, 24} {
		target := newRenderTarget(t, 100, 30)
		currentSelection = selected
		renderDeviceSettings([]menuItem{{label: "Device: Test"}}, values)
		_, _, bottom := panelBounds()
		if selected == 0 && !strings.Contains(rowText(target, bottom-1), "Some voice prompts") {
			t.Fatal("selected-setting help was not shown")
		}
		if selected == 24 && !strings.Contains(rowText(target, bottom-2), "Setting 24") {
			t.Fatal("last setting is not reachable above help row")
		}
	}
}

// textColumn returns the 1-based column where label starts on a frame row.
func textColumn(t *testing.T, f *frame, row int, label string) int {
	t.Helper()
	line := rowText(f, row)
	index := strings.Index(line, label)
	if index < 0 {
		t.Fatalf("row %d does not contain %q; row is %q", row, label, line)
	}
	return utf8.RuneCountInString(line[:index]) + 1
}

// newRenderTarget points the drawing code at a blank frame of a known size.
func newRenderTarget(t *testing.T, w, h int) *frame {
	t.Helper()
	width, height = w, h
	screen = newFrame(w, h)
	return screen
}

func TestStartMenuSelectionSurvivesAsyncInsertion(t *testing.T) {
	withMenuState(t)
	menuState = screenStartMenu
	startMenu = []menuItem{
		{id: 2, label: "Dongle settings"},
		{id: 4, label: "Firmware"},
		{id: 5, label: "Quit"},
	}
	currentSelection = 2
	rememberStartMenuSelection()

	// A background scan reports the dongle's pairing list, which inserts
	// "Remembered devices" above Quit and shifts every later index.
	startMenu = []menuItem{
		{id: 2, label: "Dongle settings"},
		{id: 4, label: "Firmware"},
		{id: 1, label: "Remembered devices (1)"},
		{id: 5, label: "Quit"},
	}
	syncStartMenuSelection()

	if currentSelection != 3 {
		t.Fatalf("selection index = %d, want 3", currentSelection)
	}
	if got := startMenu[currentSelection].id; got != 5 {
		t.Fatalf("insertion moved the highlight to item id %d, want Quit (id 5)", got)
	}
}

func TestStartMenuSelectionSurvivesAsyncRemoval(t *testing.T) {
	withMenuState(t)
	menuState = screenStartMenu
	startMenu = []menuItem{
		{id: 2, label: "Dongle settings"},
		{id: 1, label: "Remembered devices (1)"},
		{id: 4, label: "Firmware"},
		{id: 5, label: "Quit"},
	}
	currentSelection = 3
	rememberStartMenuSelection()

	// The pairing list disappears; Quit must keep the highlight.
	startMenu = []menuItem{
		{id: 2, label: "Dongle settings"},
		{id: 4, label: "Firmware"},
		{id: 5, label: "Quit"},
	}
	syncStartMenuSelection()

	if got := startMenu[currentSelection].id; got != 5 {
		t.Fatalf("removal moved the highlight to item id %d, want Quit (id 5)", got)
	}
}

func TestStartMenuSelectionFallsBackWhenItemDisappears(t *testing.T) {
	withMenuState(t)
	menuState = screenStartMenu
	startMenu = []menuItem{
		{id: 2, label: "Dongle settings"},
		{id: 4, label: "Firmware"},
		{id: 1, label: "Remembered devices (1)"},
		{id: 5, label: "Quit"},
	}
	currentSelection = 2
	rememberStartMenuSelection()

	startMenu = []menuItem{
		{id: 2, label: "Dongle settings"},
		{id: 4, label: "Firmware"},
		{id: 5, label: "Quit"},
	}
	syncStartMenuSelection()

	if currentSelection < 0 || currentSelection >= len(startMenu) {
		t.Fatalf("selection index %d is out of range for %d items", currentSelection, len(startMenu))
	}
	if startMenuSelectionID != startMenu[currentSelection].id {
		t.Fatalf("remembered id %d does not match the highlighted item id %d",
			startMenuSelectionID, startMenu[currentSelection].id)
	}
}

func TestStartMenuSyncLeavesOtherScreensAlone(t *testing.T) {
	withMenuState(t)
	menuState = screenPairedDevices
	startMenu = []menuItem{{id: 2, label: "Dongle settings"}, {id: 5, label: "Quit"}}
	currentSelection = 4
	startMenuSelectionID = 5

	syncStartMenuSelection()

	if currentSelection != 4 {
		t.Fatalf("home-menu sync changed the paired-device selection to %d", currentSelection)
	}
}

func TestSelectedRowKeepsTextColumn(t *testing.T) {
	withMenuState(t)
	const row = 11
	const label = "Firmware"

	f := newRenderTarget(t, 80, 24)
	drawCentered(row, label, false)
	plain := textColumn(t, f, row, label)

	f.resize(width, height)
	drawCentered(row, label, true)
	highlighted := textColumn(t, f, row, label)

	if plain != highlighted {
		t.Fatalf("selected label starts at column %d but unselected at column %d", highlighted, plain)
	}
}

func TestMenuColumnsAreStableAcrossSelection(t *testing.T) {
	withMenuState(t)
	labels := []string{"Dongle settings", "Firmware", "Remembered devices (1)", "Quit"}
	const startRow = 11

	f := newRenderTarget(t, 80, 24)
	for i, label := range labels {
		drawCentered(startRow+i, label, false)
	}
	want := make([]int, len(labels))
	for i, label := range labels {
		want[i] = textColumn(t, f, startRow+i, label)
	}

	for selected := range labels {
		f.resize(width, height)
		for i, label := range labels {
			drawCentered(startRow+i, label, i == selected)
		}
		for i, label := range labels {
			if got := textColumn(t, f, startRow+i, label); got != want[i] {
				t.Fatalf("with row %d selected, %q moved from column %d to %d",
					selected, label, want[i], got)
			}
		}
	}
}

func TestSelectionHighlightSurroundsLabel(t *testing.T) {
	withMenuState(t)
	const row = 11
	const label = "Firmware"

	f := newRenderTarget(t, 80, 24)
	drawCentered(row, label, true)
	col := textColumn(t, f, row, label)

	first := col - selectionPadding
	last := col + utf8.RuneCountInString(label) + selectionPadding - 1
	for c := first; c <= last; c++ {
		if got := f.cells[(row-1)*f.width+c-1].style; got != styleSelected {
			t.Fatalf("column %d has style %q, want the selection style %q", c, got, styleSelected)
		}
	}
	if got := f.cells[(row-1)*f.width+first-2].style; got == styleSelected {
		t.Fatalf("highlight leaks past its left edge at column %d", first-1)
	}
	if got := f.cells[(row-1)*f.width+last].style; got == styleSelected {
		t.Fatalf("highlight leaks past its right edge at column %d", last+1)
	}
}

func TestSelectionHighlightStaysInsidePanel(t *testing.T) {
	withMenuState(t)
	f := newRenderTarget(t, 34, 24)
	left, right, _ := panelBounds()

	// A label wider than the panel must still leave room for the highlight.
	drawCentered(11, strings.Repeat("X", 200), true)

	line := rowText(f, 11)
	firstStyled, lastStyled := -1, -1
	for col := 1; col <= f.width; col++ {
		if f.cells[(11-1)*f.width+col-1].style == styleSelected {
			if firstStyled < 0 {
				firstStyled = col
			}
			lastStyled = col
		}
	}
	if firstStyled <= left || lastStyled >= right {
		t.Fatalf("highlight spans columns %d..%d, outside panel borders %d..%d (row %q)",
			firstStyled, lastStyled, left, right, line)
	}
}

func TestHeaderHidesUnavailableBattery(t *testing.T) {
	withMenuState(t)
	withDeviceState(t, devices{
		2: {deviceID: 2, deviceName: "Engage 50 II", batteryStatus: nil},
	}, 2, -1)
	f := newRenderTarget(t, 80, 24)
	left, right, _ := panelBounds()
	drawHeadsetStatus(left, right)
	row := rowText(f, 3)
	if !strings.Contains(row, "Headset: Engage 50 II") {
		t.Fatalf("header is missing the headset name: %q", row)
	}
	if strings.Contains(strings.ToLower(row), "battery") || strings.Contains(strings.ToLower(row), "unavailable") {
		t.Fatalf("header showed a missing battery: %q", row)
	}
}

func TestFrameRenderAvoidsScreenClear(t *testing.T) {
	f := newFrame(20, 3)
	f.setText(1, 1, "hello", styleText)
	out := f.render()

	if strings.Contains(out, "\033[2J") {
		t.Fatalf("frame render clears the screen: %q", out)
	}
	if !strings.HasPrefix(out, "\033[H") {
		t.Fatalf("frame render does not home the cursor first: %q", out)
	}
	if got := strings.Count(out, "\033[K"); got != 3 {
		t.Fatalf("frame render erased %d row tails, want one per row (3): %q", got, out)
	}
	if !strings.Contains(out, "hello") {
		t.Fatalf("frame render dropped the painted text: %q", out)
	}
}

func TestFrameSetTextClipsToBounds(t *testing.T) {
	f := newFrame(6, 2)
	f.setText(1, 4, "abcdef", styleText) // runs off the right edge
	f.setText(2, -2, "wxyz", styleText)  // starts left of the frame
	f.setText(9, 1, "nope", styleText)   // below the frame

	if got := rowText(f, 1); got != "   abc" {
		t.Fatalf("row 1 = %q, want %q", got, "   abc")
	}
	if got := rowText(f, 2); got != "z     " {
		t.Fatalf("row 2 = %q, want %q", got, "z     ")
	}
}

func TestFrameResizeBlanksPreviousContent(t *testing.T) {
	f := newFrame(10, 2)
	f.setText(1, 1, "stale", styleSelected)
	f.resize(10, 2)
	if got := rowText(f, 1); got != strings.Repeat(" ", 10) {
		t.Fatalf("resize left stale content %q", got)
	}
	if got := f.cells[0].style; got != styleBase {
		t.Fatalf("resize left stale style %q", got)
	}
}

func TestFactoryResetRequiresTwoPressesInsideWindow(t *testing.T) {
	withMenuState(t)
	resetConfirmUntil = time.Time{}
	now := time.Unix(100, 0)

	if confirmFactoryReset(now) {
		t.Fatal("first factory-reset press confirmed the operation")
	}
	if resetConfirmUntil != now.Add(factoryResetConfirmWindow) {
		t.Fatalf("confirmation deadline = %v", resetConfirmUntil)
	}
	if !confirmFactoryReset(now.Add(time.Second)) {
		t.Fatal("second factory-reset press inside the window did not confirm")
	}
	if !resetConfirmUntil.IsZero() {
		t.Fatal("successful confirmation was not consumed")
	}
}

func TestFactoryResetConfirmationExpires(t *testing.T) {
	withMenuState(t)
	now := time.Unix(100, 0)
	resetConfirmUntil = now.Add(time.Second)

	if confirmFactoryReset(now.Add(2 * time.Second)) {
		t.Fatal("expired factory-reset confirmation was accepted")
	}
	if resetConfirmUntil != now.Add(2*time.Second).Add(factoryResetConfirmWindow) {
		t.Fatal("expired confirmation was not re-armed")
	}
}

func TestForgetRememberedDeviceRequiresSameDeviceTwice(t *testing.T) {
	withMenuState(t)
	now := time.Unix(200, 0)
	first := "0:First headset"
	second := "1:Second headset"
	if confirmForgetRememberedDevice(now, first) {
		t.Fatal("first forget press confirmed")
	}
	if confirmForgetRememberedDevice(now.Add(time.Second), second) {
		t.Fatal("different remembered device reused confirmation")
	}
	if !confirmForgetRememberedDevice(now.Add(2*time.Second), second) {
		t.Fatal("second press for the same remembered device did not confirm")
	}
}

func TestSplitActionBarPlacesActionsOnRight(t *testing.T) {
	withMenuState(t)
	f := newRenderTarget(t, 100, 24)
	drawSplitActionBar([]string{"Q Back"}, []string{"Move", "Enter Change"})
	_, _, bottom := panelBounds()
	row := rowText(f, bottom+4)
	back := strings.Index(row, "Q Back")
	move := strings.Index(row, "Move")
	enter := strings.Index(row, "Enter Change")
	if back < 0 || move < 0 || enter < 0 {
		t.Fatalf("action row is missing labels: %q", row)
	}
	if back >= move || move >= enter || move <= len(row)/2 {
		t.Fatalf("actions are not split left/right: %q", row)
	}
}

func TestDeviceSettingsScrollKeepsLargeListSelectionVisible(t *testing.T) {
	withMenuState(t)
	f := newRenderTarget(t, 80, 18)
	currentSelection = 24
	values := make([]deviceSettingValue, 0, 25)
	for index := 0; index < 25; index++ {
		value := boolSettingValue{
			Definition: boolSettingDefinition{Key: fmt.Sprintf("setting-%02d", index), Label: fmt.Sprintf("Setting %02d", index)},
			Value:      index%2 == 0,
			Editable:   true,
		}
		values = append(values, deviceSettingValue{Boolean: &value})
	}
	renderDeviceSettings([]menuItem{{id: -1, label: "Device: Test headset"}}, values)

	var rendered strings.Builder
	for row := 1; row <= f.height; row++ {
		rendered.WriteString(rowText(f, row))
	}
	if !strings.Contains(rendered.String(), "Setting 24") {
		t.Fatalf("selected setting was not kept visible: %q", rendered.String())
	}
	if strings.Contains(rendered.String(), "Setting 00") {
		t.Fatalf("large settings list did not scroll: %q", rendered.String())
	}
}

func TestFirmwareTargetCyclesBetweenDongleAndHeadset(t *testing.T) {
	withMenuState(t)
	firmwareTargetItems = []switchDeviceItem{
		{RegistryID: 4, Device: &jabra_DeviceInfo{deviceName: "Link 380", isDongle: true}},
		{RegistryID: 7, Device: &jabra_DeviceInfo{deviceName: "Headset"}},
	}
	firmwareTargetIndex = 0
	firmwareTargetID = 4

	if !advanceFirmwareTarget() || firmwareTargetIndex != 1 || firmwareTargetID != 7 {
		t.Fatalf("first target advance = index %d id %d", firmwareTargetIndex, firmwareTargetID)
	}
	if !advanceFirmwareTarget() || firmwareTargetIndex != 0 || firmwareTargetID != 4 {
		t.Fatalf("wrapped target advance = index %d id %d", firmwareTargetIndex, firmwareTargetID)
	}
}

func TestFirmwareInstallStatus(t *testing.T) {
	tests := []struct {
		name string
		view firmwareViewState
		want string
	}{
		{
			name: "already current",
			view: firmwareViewState{currentVersion: "1.16.0", latestVersion: "1.16.0"},
			want: "Not needed",
		},
		{
			name: "download first",
			view: firmwareViewState{currentVersion: "1.15.0", latestVersion: "1.16.0"},
			want: "Enter: download, check, then confirm",
		},
		{
			name: "needs recovery test",
			view: firmwareViewState{currentVersion: "1.15.0", latestVersion: "1.16.0", downloadedPath: "firmware.zip"},
			want: "Enter: open installer confirmation",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := firmwareInstallStatus(test.view); !strings.Contains(got, test.want) {
				t.Fatalf("firmwareInstallStatus() = %q, want substring %q", got, test.want)
			}
		})
	}
}

func TestRootQQuitsTUI(t *testing.T) {
	previous := menuState
	menuState = screenStartMenu
	t.Cleanup(func() { menuState = previous })

	if !handleKeyEvent(keyBack, make(chan actionResult, 1)) {
		t.Fatal("q on the home screen did not quit")
	}
}

func TestQReturnsFromDetails(t *testing.T) {
	withMenuState(t)
	width, height = 80, 24
	previousState := menuState
	previousSelection := currentSelection
	menuState = screenDongleSettings
	currentSelection = 3
	t.Cleanup(func() {
		menuState = previousState
		currentSelection = previousSelection
	})

	if handleKeyEvent(keyBack, make(chan actionResult, 1)) {
		t.Fatal("q on the details screen quit instead of going home")
	}
	if menuState != screenStartMenu || currentSelection != 0 {
		t.Fatalf("q returned to state=%d selection=%d", menuState, currentSelection)
	}
}

func TestParseBasicNavigationKeys(t *testing.T) {
	events := parseKeyEvents([]byte{'w', 's', '\r', 'q'})
	want := []keyEvent{keyUp, keyDown, keyEnter, keyBack}
	if len(events) != len(want) {
		t.Fatalf("got %d events, want %d", len(events), len(want))
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event %d = %v, want %v", i, events[i], want[i])
		}
	}
}

func TestKeyDecoderKeepsBatchedKeysAfterArrow(t *testing.T) {
	decoder := &keyDecoder{}
	got := decoder.feed([]byte{'\x1b', '[', 'B', '\r', 'q'})
	want := []keyEvent{keyDown, keyEnter, keyBack}
	if len(got) != len(want) {
		t.Fatalf("got %d events (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestKeyDecoderJoinsSplitArrowSequence(t *testing.T) {
	decoder := &keyDecoder{}
	if got := decoder.feed([]byte{'\x1b'}); len(got) != 0 {
		t.Fatalf("partial escape emitted events: %v", got)
	}
	if got := decoder.feed([]byte{'['}); len(got) != 0 {
		t.Fatalf("partial control sequence emitted events: %v", got)
	}
	got := decoder.feed([]byte{'A', 's'})
	want := []keyEvent{keyUp, keyDown}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("split sequence decoded as %v, want %v", got, want)
	}
}

func TestUIActionResultIsNotDropped(t *testing.T) {
	withMenuState(t)
	results := make(chan actionResult)
	runUIAction(results, "done", func() error { return nil })
	select {
	case result := <-results:
		if result.message != "done" || result.err != nil {
			t.Fatalf("unexpected result: %#v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("UI action result was dropped")
	}
}

func TestKeyDecoderPageHomeEndAndJKNavigation(t *testing.T) {
	decoder := &keyDecoder{}
	seq := []byte("\x1b[5~\x1b[6~\x1b[H\x1b[F\x1b[1~\x1b[4~\x1bOH\x1bOFjk/")
	got := decoder.feed(seq)
	want := []keyEvent{
		keyPageUp, keyPageDown,
		keyHome, keyEnd,
		keyHome, keyEnd,
		keyHome, keyEnd,
		keyDown, keyUp, keyFilter,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d events (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestLongSettingsListPageAndHomeEndNavigation(t *testing.T) {
	withMenuState(t)
	width, height = 80, 24
	menuState = screenHeadsetSettings
	headsetSettingsScope = settingScopeHeadset
	headsetSettingsValues = make([]deviceSettingValue, 66)
	for i := range headsetSettingsValues {
		headsetSettingsValues[i] = deviceSettingValue{Remote: &remoteSettingValue{
			Key: fmt.Sprintf("prop-%02d", i), Label: fmt.Sprintf("Property %02d", i), Value: "Off", Editable: true,
		}}
	}
	currentSelection = 0
	results := make(chan actionResult, 1)

	handleKeyEvent(keyRuneBase+'j', results)
	if currentSelection != 1 {
		t.Fatalf("j moved selection to %d, want 1", currentSelection)
	}
	handleKeyEvent(keyRuneBase+'k', results)
	if currentSelection != 0 {
		t.Fatalf("k moved selection to %d, want 0", currentSelection)
	}
	handleKeyEvent(keyPageDown, results)
	if currentSelection <= 1 {
		t.Fatalf("PageDown did not advance selection: %d", currentSelection)
	}
	afterDown := currentSelection
	handleKeyEvent(keyPageUp, results)
	if currentSelection != 0 {
		t.Fatalf("PageUp returned to %d from %d, want 0", currentSelection, afterDown)
	}
	handleKeyEvent(keyEnd, results)
	if currentSelection != 65 {
		t.Fatalf("End jumped to %d, want 65", currentSelection)
	}
	handleKeyEvent(keyHome, results)
	if currentSelection != 0 {
		t.Fatalf("Home jumped to %d, want 0", currentSelection)
	}
}

func TestSettingsLiveSearchFilterFlow(t *testing.T) {
	withMenuState(t)
	f := newRenderTarget(t, 80, 24)
	menuState = screenHeadsetSettings
	headsetSettingsScope = settingScopeHeadset
	headsetSettingsLines = []menuItem{{id: -1, label: infoLine("Device", "Jabra Engage 75 SE")}}
	headsetSettingsValues = []deviceSettingValue{
		{Remote: &remoteSettingValue{Key: "sidetone", Label: "Sidetone", Group: "Audio", Value: "On", Editable: true, Choices: []string{"Off", "On"}}},
		{Remote: &remoteSettingValue{Key: "jack-mode", Label: "Jack mode", Group: "Calls", Value: "Auto", Editable: true, Choices: []string{"Auto", "Manual"}}},
		{Remote: &remoteSettingValue{Key: "busy-light", Label: "Busylight", Group: "Indicators", Value: "Off", Editable: true, Choices: []string{"Off", "On"}}},
	}
	currentSelection = 0
	results := make(chan actionResult, 2)

	// Press '/' to enter live filter typing mode.
	handleKeyEvent(keyRuneBase+'/', results)
	if !settingsFilterActive {
		t.Fatal("/ did not activate live settings filter")
	}
	// Letters like j, k, q type into the query instead of navigating or quitting.
	for _, r := range "jack" {
		if handleKeyEvent(keyRuneBase+keyEvent(r), results) {
			t.Fatal("filter input quit TUI")
		}
	}
	if settingsFilterQuery != "jack" || currentMenuLength() != 1 {
		t.Fatalf("query=%q matches=%d, want jack / 1", settingsFilterQuery, currentMenuLength())
	}
	// Backspace trims last rune; Enter locks filter for navigation.
	handleKeyEvent(keyBackspace, results)
	if settingsFilterQuery != "jac" {
		t.Fatalf("after backspace query=%q, want jac", settingsFilterQuery)
	}
	handleKeyEvent(keyEnter, results)
	if settingsFilterActive || settingsFilterQuery != "jac" {
		t.Fatalf("after Enter active=%t query=%q", settingsFilterActive, settingsFilterQuery)
	}
	if sel, ok := selectedDeviceSetting(settingScopeHeadset); !ok || sel.key() != "jack-mode" {
		t.Fatalf("selected filtered setting = %+v, ok=%t", sel, ok)
	}

	// Render header pill while filter is active.
	renderHeadsetSettings()
	pillRow := rowText(f, 7)
	if !strings.Contains(pillRow, "Filter: jac") {
		t.Fatalf("header missing active filter pill: %q", pillRow)
	}

	// First Esc clears filter while staying on settings screen.
	handleKeyEvent(keyEscape, results)
	if menuState != screenHeadsetSettings || settingsFilterQuery != "" || currentMenuLength() != 3 {
		t.Fatalf("Esc did not clear filter in place: state=%d query=%q len=%d", menuState, settingsFilterQuery, currentMenuLength())
	}
	// Second Esc returns to Home.
	handleKeyEvent(keyEscape, results)
	if menuState != screenStartMenu {
		t.Fatalf("second Esc did not return home: state=%d", menuState)
	}
}

func TestSettingsInPlaceUpdateSkipsFullReload(t *testing.T) {
	withMenuState(t)
	menuState = screenHeadsetSettings
	headsetSettingsScope = settingScopeHeadset
	headsetSettingsLoading = false
	headsetSettingsValues = []deviceSettingValue{
		{Clock: &clockSettingValue{DeviceID: 0, Time: "2026-12-08 10:00:00", Weekday: "Tuesday", Remote: true}},
		{Remote: &remoteSettingValue{
			Device: "headset", Key: "sidetone", Label: "Sidetone", Value: "Off",
			Editable: true, Choices: []string{"Off", "On"},
			Target: &ipc.SettingTarget{ID: 1, Instance: strings.Repeat("a", 32)},
		}},
		{Remote: &remoteSettingValue{
			Device: "headset", Key: "device-name", Label: "Device name", Value: "Old",
			Editable: true, Kind: "text", MaxBytes: 32,
			Target: &ipc.SettingTarget{ID: 1, Instance: strings.Repeat("a", 32)},
		}},
	}
	results := make(chan actionResult, 4)

	// 1. Direct settings.set readback updates row in-place without triggering reload.
	applyActionResult(actionResult{
		message:                "Sidetone is now On",
		refreshHeadsetSettings: true,
		settingUpdate: &settingRowUpdate{
			scope:   settingScopeHeadset,
			key:     "sidetone",
			updated: ipc.SettingInfo{Device: "headset", Key: "sidetone", Value: "On"},
		},
	}, results)
	if headsetSettingsLoading {
		t.Fatal("in-place setting update triggered a full settings reload")
	}
	if got := headsetSettingsValues[1].valueName(); got != "On" {
		t.Fatalf("sidetone value = %q, want On", got)
	}
	if !headsetSettingsValues[1].editable() {
		t.Fatal("minimal readback cleared Editable flag")
	}

	// 2. Clock sync readback updates clock row in-place without triggering reload.
	applyActionResult(actionResult{
		message:                "Clock synced: 2026-12-09 01:05:00",
		refreshHeadsetSettings: true,
		clockUpdate: &clockSettingUpdate{
			scope:  settingScopeHeadset,
			remote: true,
			info:   ipc.ClockInfo{DeviceID: 0, Address: 3, Time: "2026-12-09 01:05:00", Weekday: "Wednesday"},
		},
	}, results)
	if headsetSettingsLoading {
		t.Fatal("in-place clock sync triggered a full settings reload")
	}
	if got := headsetSettingsValues[0].valueName(); got != "2026-12-09 01:05" {
		t.Fatalf("clock value = %q, want 2026-12-09 01:05", got)
	}

	// 3. Editor save via pending readback hook also updates in-place without reload.
	recordPendingSettingReadback(headsetSettingsValues[2], ipc.SettingInfo{Device: "headset", Key: "device-name", Value: "Studio"}, "Studio")
	applyActionResult(actionResult{
		message:                "Device name saved and read back from device",
		refreshHeadsetSettings: true,
	}, results)
	if headsetSettingsLoading {
		t.Fatal("pending readback from editor triggered a full settings reload")
	}
	if got := headsetSettingsValues[2].valueName(); got != "Studio" {
		t.Fatalf("device-name value = %q, want Studio", got)
	}
}

func TestOpeningDongleSettingsClearsStaleState(t *testing.T) {
	withMenuState(t)
	dongleSettingsLines = []menuItem{{id: -1, label: infoLine("Device", "Stale Link 380")}}
	dongleSettingsValues = []deviceSettingValue{{Remote: &remoteSettingValue{Key: "stale", Label: "Stale", Value: "On"}}}
	dongleSettingsLoading = true
	oldGen := dongleSettingsGeneration
	results := make(chan actionResult, 2)

	activateStartMenuItem(menuItem{id: 2, label: "Dongle settings"}, results)
	if menuState != screenDongleSettings {
		t.Fatalf("menuState = %d, want screenDongleSettings", menuState)
	}
	if len(dongleSettingsLines) != 0 || len(dongleSettingsValues) != 0 {
		t.Fatalf("stale dongle settings were not cleared: lines=%d values=%d", len(dongleSettingsLines), len(dongleSettingsValues))
	}
	// Stale result from previous generation must be ignored.
	applyActionResult(actionResult{
		settingsLoad: &settingsLoadResult{
			scope:      settingScopeDongle,
			generation: oldGen,
			lines:      []menuItem{{id: -1, label: "Stale"}},
			values:     []deviceSettingValue{{Remote: &remoteSettingValue{Key: "stale", Label: "Stale", Value: "Off"}}},
		},
	}, results)
	if len(dongleSettingsValues) != 0 {
		t.Fatal("stale dongle settings load overwrote fresh state")
	}
}

func TestDongleSettingsFactoryResetVisibleWhenListFillsViewport(t *testing.T) {
	withMenuState(t)
	dongle := &jabra_DeviceInfo{deviceID: 0, productID: 0x24c7, deviceName: "Jabra Link 380", isDongle: true}
	withDeviceState(t, devices{0: dongle}, -1, 0)
	f := newRenderTarget(t, 80, 24)
	menuState = screenDongleSettings
	dongleSettingsLines = []menuItem{
		{id: -1, label: infoLine("Device", dongle.deviceName)},
		{id: -1, label: infoLine("USB ID", "0b0e:24c7")},
		{id: -1, label: infoLine("Firmware", "1.16.0")},
		{id: -1, label: infoLine("Remembered devices", "1")},
	}
	dongleSettingsValues = make([]deviceSettingValue, 25)
	for i := range dongleSettingsValues {
		dongleSettingsValues[i] = deviceSettingValue{Remote: &remoteSettingValue{
			Key: fmt.Sprintf("d-%02d", i), Label: fmt.Sprintf("Dongle setting %02d", i),
			Value: "On", Editable: true, Help: "Setting help text.",
		}}
	}
	currentSelection = 0
	renderDongleSettings()
	var full strings.Builder
	for row := 1; row <= f.height; row++ {
		full.WriteString(rowText(f, row))
		full.WriteByte('\n')
	}
	if !strings.Contains(full.String(), "Factory reset: press 2 twice") {
		t.Fatalf("Factory reset hint disappeared when dongle list filled viewport:\n%s", full.String())
	}
	if !strings.Contains(full.String(), "Setting help text.") {
		t.Fatalf("Detail help line was overwritten by Factory reset hint:\n%s", full.String())
	}
}

func TestDECTChildBaseClockDetailNotesParentBase(t *testing.T) {
	withMenuState(t)
	base := &jabra_DeviceInfo{
		deviceID: 0, productID: 0x1142, deviceName: "Jabra Engage 75 SE",
		deviceConnection: deviceConnectionType_USB,
	}
	child := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x1149, deviceName: "Jabra Engage 75 SE Headset",
		deviceConnection: deviceConnectionType_BT, parentDeviceID: 0,
	}
	withDeviceState(t, devices{0: base, 1: child}, 1, -1)

	clock := deviceSettingValue{
		Clock: &clockSettingValue{DeviceID: 0, Time: "2026-12-08 23:41:00", Weekday: "Tuesday", Remote: true},
	}
	detail := settingDetailLine(clock)
	if !strings.Contains(detail, "Parent base (Jabra Engage 75 SE)") {
		t.Fatalf("DECT child Base clock detail missing parent base note: %q", detail)
	}
}

func TestDeviceKindTitlesOnHomeAndSettingsScreens(t *testing.T) {
	cases := []struct {
		name      string
		device    *jabra_DeviceInfo
		wantTitle string
	}{
		{"camera", &jabra_DeviceInfo{deviceID: 1, productID: 0x3020, deviceName: "Jabra PanaCast 50", deviceConnection: deviceConnectionType_USB}, "Camera settings"},
		{"base", &jabra_DeviceInfo{deviceID: 1, productID: 0x1142, deviceName: "Jabra Engage 75 SE", deviceConnection: deviceConnectionType_USB}, "Base settings"},
		{"speakerphone", &jabra_DeviceInfo{deviceID: 1, productID: 0x0428, deviceName: "Jabra Speak2 75", deviceConnection: deviceConnectionType_USB}, "Speakerphone settings"},
		{"headset", &jabra_DeviceInfo{deviceID: 1, productID: 0x24b9, deviceName: "Jabra Evolve2 85", deviceConnection: deviceConnectionType_USB}, "Headset settings"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withMenuState(t)
			withDeviceState(t, devices{1: tc.device}, 1, -1)
			updateSelectionState()
			foundHome := false
			for _, item := range startMenu {
				if item.id == 6 && item.label == tc.wantTitle {
					foundHome = true
				}
			}
			if !foundHome {
				t.Fatalf("Home menu missing %q: %#v", tc.wantTitle, startMenu)
			}
			f := newRenderTarget(t, 80, 24)
			menuState = screenHeadsetSettings
			headsetSettingsScope = settingScopeHeadset
			headsetSettingsLines = []menuItem{{id: -1, label: infoLine("Device", tc.device.deviceName)}}
			headsetSettingsValues = nil
			renderHeadsetSettings()
			if heading := rowText(f, 6); !strings.Contains(heading, tc.wantTitle) {
				t.Fatalf("Settings heading = %q, want %q", heading, tc.wantTitle)
			}
		})
	}
}
