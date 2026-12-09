package main

import (
	"fmt"
	"strings"

	"github.com/Watchdog0x/jabridge/daemon/buttons"
)

type buttonsViewState struct {
	loading    bool
	loaded     bool
	generation uint64
	status     buttons.Status
	err        string
}

type buttonsRow struct {
	label   string
	value   string
	toggle  bool
	style   string
	summary string
}

// Owned only by the UI event loop.
var buttonsView buttonsViewState

func openButtonsScreen(results chan<- actionResult) {
	menuState = screenButtons
	currentSelection = 0
	buttonsView = buttonsViewState{}
	startButtonsLoad(results)
}

func startButtonsLoad(results chan<- actionResult) {
	buttonsView.generation++
	gen := buttonsView.generation
	buttonsView.loading = true
	buttonsView.err = ""
	requestUIRedraw()
	setStatus("Reading button status...", false)
	runUIActionResult(results, func(result *actionResult) error {
		if currentTUIBackend() == nil {
			result.buttonsLoad = &buttonsLoadResult{generation: gen}
			return errTUIServiceNotConnected
		}
		state, err := loadIPCButtonsStatus()
		result.buttonsLoad = &buttonsLoadResult{generation: gen, status: state}
		return err
	})
}

func toggleButtonsPlayPause(results chan<- actionResult) {
	nextMode := "play-pause"
	verb := "Enabling play/pause music control..."
	doneMessage := "Music play/pause control enabled"
	if buttonsView.status.Mode == "play-pause" {
		nextMode = "off"
		verb = "Turning off play/pause music control..."
		doneMessage = "Music play/pause control turned off"
	}
	buttonsView.generation++
	gen := buttonsView.generation
	buttonsView.loading = true
	requestUIRedraw()
	setStatus(verb, false)
	runUIActionResult(results, func(result *actionResult) error {
		if currentTUIBackend() == nil {
			result.buttonsLoad = &buttonsLoadResult{generation: gen}
			return errTUIServiceNotConnected
		}
		state, err := configureIPCButtonsMode(nextMode)
		result.buttonsLoad = &buttonsLoadResult{generation: gen, status: state}
		if err != nil {
			return err
		}
		result.message = doneMessage
		return nil
	})
}

func applyButtonsLoad(load *buttonsLoadResult, err error) {
	if load == nil || load.generation != buttonsView.generation {
		return
	}
	buttonsView.loading = false
	if err != nil {
		buttonsView.err = err.Error()
		requestUIRedraw()
		return
	}
	buttonsView.loaded = true
	buttonsView.err = ""
	buttonsView.status = load.status
	currentSelection = clampSelection(currentSelection, buttonsRowCount())
	requestUIRedraw()
}

func buttonsModeLabel(mode string) string {
	switch mode {
	case "play-pause":
		return "Play/Pause (on)"
	case "", "off":
		return "Off"
	default:
		return mode
	}
}

func buttonsRows() []buttonsRow {
	if !buttonsView.loaded {
		return nil
	}
	status := buttonsView.status
	toggleValue := "Off"
	toggleStyle := styleText
	if status.Mode == "play-pause" {
		toggleValue = "On (play-pause)"
		toggleStyle = styleTitle
	}
	rows := []buttonsRow{{
		label:   "Music play/pause control",
		value:   toggleValue,
		toggle:  true,
		style:   toggleStyle,
		summary: "Press Enter to toggle Link 380 play/pause music control.",
	}}
	if len(status.Sources) == 0 {
		rows = append(rows, buttonsRow{
			label:   "Button sources",
			value:   "None detected",
			style:   styleHomeMuted,
			summary: "Connect a supported Jabra USB device or dongle to inspect button sources.",
		})
		return rows
	}
	for _, src := range status.Sources {
		state := fmt.Sprintf("ready · %d mapped", len(src.Controls))
		style := styleHomeMuted
		summary := fmt.Sprintf("0b0e:%04x (%s): %d mapped HID controls.", src.PID, src.Connection, len(src.Controls))
		if !src.Ready {
			reason := strings.TrimSpace(src.Error)
			if reason == "" {
				reason = "unavailable"
			}
			state = reason
			style = styleWarn
			summary = fmt.Sprintf("0b0e:%04x (%s): %s", src.PID, src.Connection, reason)
		}
		rows = append(rows, buttonsRow{
			label:   fmt.Sprintf("0b0e:%04x (%s)", src.PID, src.Connection),
			value:   state,
			style:   style,
			summary: summary,
		})
	}
	return rows
}

func buttonsRowCount() int {
	return len(buttonsRows())
}

func handleButtonsEnter(results chan<- actionResult) {
	if !buttonsView.loaded {
		startButtonsLoad(results)
		return
	}
	toggleButtonsPlayPause(results)
}

func renderButtons() {
	drawingBox()
	rows := buttonsRows()
	drawListHeading("Buttons", currentSelection, len(rows))
	left, _, panelBottom := panelBounds()
	if buttonsView.loading && !buttonsView.loaded {
		drawCentered(9, loadingGlyph()+" Reading button status...", false)
		drawSplitActionBar([]string{hintBack}, nil)
		return
	}
	if !buttonsView.loaded {
		drawCentered(9, "Button status unavailable", false)
		if buttonsView.err != "" {
			drawCentered(11, buttonsView.err, false)
		}
		drawSplitActionBar([]string{hintBack}, []string{"Enter Retry"})
		return
	}

	status := buttonsView.status
	readyCount := 0
	for _, src := range status.Sources {
		if src.Ready {
			readyCount++
		}
	}
	infoLines := []string{
		infoLine("Music control", buttonsModeLabel(status.Mode)),
		infoLine("Sources", fmt.Sprintf("%d detected (%d ready)", len(status.Sources), readyCount)),
	}
	if height >= 24 && (status.Observed > 0 || status.Actions > 0 || status.Suppressed > 0) {
		infoLines = append(infoLines, infoLine("Activity", fmt.Sprintf("%d observed, %d actions, %d suppressed", status.Observed, status.Actions, status.Suppressed)))
	}
	row := 8
	if height < 22 {
		infoLines = infoLines[:1]
		row = 7
	}
	for _, line := range infoLines {
		if row >= panelBottom {
			break
		}
		drawInfoRow(row, line)
		row++
	}
	if status.Error != "" && row < panelBottom {
		drawListItemStyled(row, left+4, "Note: "+status.Error, false, styleWarn)
		row++
	}
	row++

	listBottom := panelBottom
	footerRow := -1
	if listBottom-row >= 3 {
		listBottom--
		footerRow = listBottom
	}
	visibleRows := max(1, listBottom-row)
	start, end := listWindow(currentSelection, len(rows), visibleRows)
	drawListWindowHint(row-1, start, end, len(rows))
	for i := start; i < end && row < listBottom; i++ {
		item := rows[i]
		drawLabelValueStyled(row, item.label, item.value, i == currentSelection, item.style)
		row++
	}
	if footerRow >= 0 {
		note := "Pauses while a Jabra mic is active. Resets to off on service restart."
		if currentSelection >= 0 && currentSelection < len(rows) && !rows[currentSelection].toggle && rows[currentSelection].summary != "" {
			note = rows[currentSelection].summary
		}
		drawListItemStyled(footerRow, left+4, note, false, styleHomeMuted)
	}

	toggleHint := "Enter Enable play-pause"
	if status.Mode == "play-pause" {
		toggleHint = "Enter Turn off"
	}
	drawSplitActionBar([]string{hintBack}, []string{hintMove, toggleHint})
}
