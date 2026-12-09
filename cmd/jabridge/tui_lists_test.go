package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestListWindowShowsExactRemainingCounts(t *testing.T) {
	for _, test := range []struct{ selected, count, rows, start, end int }{{0, 24, 7, 0, 7}, {7, 24, 7, 2, 9}, {23, 24, 7, 17, 24}, {0, 3, 9, 0, 3}, {4, 5, 1, 4, 5}} {
		start, end := listWindow(test.selected, test.count, test.rows)
		if start != test.start || end != test.end {
			t.Fatal(test, start, end)
		}
		if test.count > test.rows {
			hint := listWindowHint(start, end, test.count, 80)
			if end < test.count && !strings.Contains(hint, fmt.Sprintf("%d more below", test.count-end)) {
				t.Fatal(hint)
			}
			if start > 0 && !strings.Contains(hint, fmt.Sprintf("%d more above", start)) {
				t.Fatal(hint)
			}
		}
	}
}

func TestTallTerminalsShowMoreSettingsAndHintsStayInside(t *testing.T) {
	withMenuState(t)
	var values []deviceSettingValue
	for i := 0; i < 35; i++ {
		values = append(values, deviceSettingValue{Remote: &remoteSettingValue{Label: fmt.Sprintf("Setting %02d", i), Value: "On", Editable: true, Choices: []string{"Off", "On"}}})
	}
	previous := 0
	for _, h := range []int{24, 40, 60} {
		f := newRenderTarget(t, 100, h)
		currentSelection = 0
		drawingBox()
		renderDeviceSettings([]menuItem{{label: infoLine("Device", "Demo")}}, values)
		left, right, bottom := panelBounds()
		shown := 0
		for row := 1; row <= h; row++ {
			if strings.Contains(rowText(f, row), "Setting ") {
				shown++
			}
		}
		if shown <= previous {
			t.Fatal("tall terminal did not show more settings", h, shown, previous)
		}
		previous = shown
		if shown < len(values) && !strings.Contains(rowText(f, 9), "more below") {
			t.Fatal("overflow is hidden", rowText(f, 9))
		}
		if shown == len(values) && strings.Contains(rowText(f, 9), "more below") {
			t.Fatal("phantom overflow when everything fits")
		}
		if f.cells[(bottom-1)*f.width+left-1].ch != '┗' || f.cells[(bottom-1)*f.width+right-1].ch != '┛' {
			t.Fatal("hint overwrote border")
		}
	}
}

func TestLabelValuePreservesStateOnNarrowScreen(t *testing.T) {
	withMenuState(t)
	for _, w := range []int{40, 50, 60, 80} {
		f := newRenderTarget(t, w, 24)
		drawLabelValue(10, strings.Repeat("Long label ", 10), "85% muted", true)
		row := rowText(f, 10)
		if !strings.Contains(row, "85% muted") {
			t.Fatal(row)
		}
	}
}

func TestSmallEditorKeepsCancelVisibleAndDoesNotEditBlind(t *testing.T) {
	setting := editorFixture(t, true)
	if err := openSettingEditor(settingScopeHeadset, setting, &jabra_DeviceInfo{deviceName: "Demo"}); err != nil {
		t.Fatal(err)
	}
	f := newRenderTarget(t, 30, 10)
	renderSettingEditor()
	all := ""
	for row := 1; row <= 10; row++ {
		all += rowText(f, row)
	}
	if !strings.Contains(all, "Esc Cancel") {
		t.Fatal(all)
	}
	before := activeSettingEditor.text
	handleSettingEditorKey(keyRuneBase+'x', make(chan actionResult, 1))
	if activeSettingEditor.text != before {
		t.Fatal("invisible text accepted")
	}
	handleSettingEditorKey(keyEscape, make(chan actionResult, 1))
	if activeSettingEditor != nil {
		t.Fatal("cancel stopped working")
	}
}

func TestBaseClockRowFitsNarrowTerminals(t *testing.T) {
	withMenuState(t)
	clock := deviceSettingValue{
		Clock: &clockSettingValue{
			DeviceID: 0,
			Time:     "2026-12-08 23:41:00",
			Weekday:  "Tuesday",
			Remote:   true,
		},
	}
	for _, w := range []int{40, 42, 44, 50, 80} {
		f := newRenderTarget(t, w, 24)
		drawSettingRow(10, clock, true)
		row := rowText(f, 10)
		if !strings.Contains(row, "2026-12-08 23:41") {
			t.Fatalf("width %d truncated clock timestamp: %q", w, row)
		}
		if w <= 44 && !strings.Contains(row, "Clock") {
			t.Fatalf("width %d missing compact Clock label: %q", w, row)
		}
		if w >= 50 && !strings.Contains(row, "Base clock") {
			t.Fatalf("width %d missing full Base clock label: %q", w, row)
		}
	}
}

func TestCompactActionHintsPreservesSyncClockAtNarrowWidth(t *testing.T) {
	actions := []string{hintBack, hintMove, "/ Filter", "Enter Sync clock"}
	narrow40 := compactActionHints(actions, 26)
	joined40 := strings.Join(narrow40, " | ")
	if !strings.Contains(joined40, "Enter Sync") {
		t.Fatalf("40-col compact hints lost Enter Sync: %v", narrow40)
	}
	narrow44 := compactActionHints(actions, 30)
	joined44 := strings.Join(narrow44, " | ")
	if !strings.Contains(joined44, "Enter Sync") || !strings.Contains(joined44, "/") {
		t.Fatalf("44-col compact hints dropped Enter Sync or /: %v", narrow44)
	}
}

func TestReadOnlySettingRowDimmedAndCompactOnNarrowScreen(t *testing.T) {
	withMenuState(t)
	ro := deviceSettingValue{Remote: &remoteSettingValue{
		Key: "firmware-build", Label: "Firmware build", Value: "Stable", Editable: false,
	}}
	// Wide screen: full [read only] + dimmed style when unselected.
	fWide := newRenderTarget(t, 80, 24)
	drawSettingRow(10, ro, false)
	wideRow := rowText(fWide, 10)
	if !strings.Contains(wideRow, "Stable [read only]") {
		t.Fatalf("wide read-only row = %q", wideRow)
	}
	col := textColumn(t, fWide, 10, "Firmware build")
	if got := fWide.cells[(10-1)*fWide.width+col-1].style; got != styleHomeMuted {
		t.Fatalf("unselected read-only style = %q, want styleHomeMuted %q", got, styleHomeMuted)
	}
	// Selected read-only row keeps bright selection highlight.
	drawSettingRow(11, ro, true)
	selCol := textColumn(t, fWide, 11, "Firmware build")
	if got := fWide.cells[(11-1)*fWide.width+selCol-1].style; got != styleSelected {
		t.Fatalf("selected read-only style = %q, want styleSelected %q", got, styleSelected)
	}
	// Narrow screen: compact [ro] indicator preserves value cleanly.
	fNarrow := newRenderTarget(t, 42, 24)
	drawSettingRow(10, ro, false)
	narrowRow := rowText(fNarrow, 10)
	if !strings.Contains(narrowRow, "Stable [ro]") {
		t.Fatalf("narrow read-only row = %q, want compact [ro]", narrowRow)
	}
}
