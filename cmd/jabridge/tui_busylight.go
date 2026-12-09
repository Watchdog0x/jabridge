package main

import (
	"fmt"
	"strings"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
)

type busylightViewState struct {
	loading    bool
	loaded     bool
	generation uint64
	status     ipc.BusylightStatus
	err        string
}

type busylightLoadResult struct {
	generation uint64
	status     ipc.BusylightStatus
}

type busylightModeOption struct {
	mode    string
	label   string
	summary string
}

var busylightModeOptions = []busylightModeOption{
	{
		mode:    "auto",
		label:   "Auto",
		summary: "Follow active voice and video calls automatically.",
	},
	{
		mode:    "on",
		label:   "On",
		summary: "Keep the headset busylight on until changed or the service stops.",
	},
	{
		mode:    "off",
		label:   "Off",
		summary: "Keep the headset busylight off and ignore detected calls.",
	},
}

// Owned only by the UI event loop.
var busylightView busylightViewState

func openBusylightScreen(results chan<- actionResult) {
	menuState = screenBusylight
	currentSelection = 0
	busylightView = busylightViewState{}
	startBusylightLoad(results)
}

func startBusylightLoad(results chan<- actionResult) {
	busylightView.generation++
	gen := busylightView.generation
	busylightView.loading = true
	busylightView.err = ""
	requestUIRedraw()
	setStatus("Reading busylight status...", false)
	runUIActionResult(results, func(result *actionResult) error {
		if currentTUIBackend() == nil {
			result.busylightLoad = &busylightLoadResult{generation: gen}
			return errTUIServiceNotConnected
		}
		status, err := loadIPCBusylightStatus()
		result.busylightLoad = &busylightLoadResult{generation: gen, status: status}
		return err
	})
}

func applyBusylightSelection(results chan<- actionResult, option busylightModeOption) {
	busylightView.generation++
	gen := busylightView.generation
	busylightView.loading = true
	requestUIRedraw()
	setStatus(fmt.Sprintf("Setting busylight to %s...", option.label), false)
	runUIActionResult(results, func(result *actionResult) error {
		if currentTUIBackend() == nil {
			result.busylightLoad = &busylightLoadResult{generation: gen}
			return errTUIServiceNotConnected
		}
		status, err := setIPCBusylightMode(option.mode)
		result.busylightLoad = &busylightLoadResult{generation: gen, status: status}
		if err != nil {
			return err
		}
		result.message = fmt.Sprintf("Busylight set to %s", option.label)
		return nil
	})
}

func applyBusylightLoad(load *busylightLoadResult, err error) {
	if load == nil || load.generation != busylightView.generation {
		return
	}
	busylightView.loading = false
	if err != nil {
		if !busylightView.loaded {
			busylightView.err = err.Error()
		}
		requestUIRedraw()
		return
	}
	wasLoaded := busylightView.loaded
	busylightView.loaded = true
	busylightView.err = ""
	busylightView.status = load.status
	if !wasLoaded {
		currentSelection = busylightModeIndex(load.status.Mode)
	}
	currentSelection = clampSelection(currentSelection, busylightRowCount())
	requestUIRedraw()
}

func busylightModeIndex(mode string) int {
	for i, option := range busylightModeOptions {
		if strings.EqualFold(option.mode, mode) {
			return i
		}
	}
	return 0
}

func busylightModeLabel(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "auto":
		return "Auto"
	case "on":
		return "On"
	case "off":
		return "Off"
	default:
		if strings.TrimSpace(mode) == "" {
			return "Unknown"
		}
		return mode
	}
}

func busylightActiveLabel(status ipc.BusylightStatus) string {
	if status.Active || status.On {
		return "On"
	}
	return "Off"
}

func busylightCallLabel(status ipc.BusylightStatus) string {
	if !status.InCall {
		return "None"
	}
	if app := strings.TrimSpace(status.App); app != "" {
		return fmt.Sprintf("Active (%s)", app)
	}
	return "Active"
}

func busylightRowCount() int {
	if !busylightView.loaded {
		return 0
	}
	return len(busylightModeOptions)
}

func handleBusylightEnter(results chan<- actionResult) {
	if !busylightView.loaded {
		startBusylightLoad(results)
		return
	}
	if currentSelection < 0 || currentSelection >= len(busylightModeOptions) {
		return
	}
	applyBusylightSelection(results, busylightModeOptions[currentSelection])
}

func renderBusylight() {
	drawingBox()
	drawListHeading("Busylight", currentSelection, busylightRowCount())
	left, _, panelBottom := panelBounds()
	if busylightView.loading && !busylightView.loaded {
		drawCentered(9, loadingGlyph()+" Reading busylight status...", false)
		drawSplitActionBar([]string{hintBack}, nil)
		return
	}
	if !busylightView.loaded {
		drawCentered(9, "Busylight status unavailable", false)
		if busylightView.err != "" {
			drawCentered(11, busylightView.err, false)
		}
		drawSplitActionBar([]string{hintBack}, []string{"Enter Retry"})
		return
	}

	status := busylightView.status
	infoLines := []string{
		infoLine("Mode", busylightModeLabel(status.Mode)),
		infoLine("Light", busylightActiveLabel(status)),
		infoLine("Call", busylightCallLabel(status)),
	}
	row := 8
	if height < 22 {
		infoLines = infoLines[:2]
		row = 7
	}
	for _, line := range infoLines {
		if row >= panelBottom {
			break
		}
		drawInfoRow(row, line)
		row++
	}
	row++

	listBottom := panelBottom
	footerRow := -1
	if listBottom-row >= 3 {
		listBottom--
		footerRow = listBottom
	}
	for i, option := range busylightModeOptions {
		if row >= listBottom {
			break
		}
		value := ""
		style := styleText
		if strings.EqualFold(status.Mode, option.mode) {
			value = "Current"
			style = styleTitle
		}
		drawLabelValueStyled(row, option.label, value, i == currentSelection, style)
		row++
	}
	if footerRow >= 0 {
		note := "Automatic mode follows PipeWire call streams on your headset."
		if currentSelection >= 0 && currentSelection < len(busylightModeOptions) {
			note = busylightModeOptions[currentSelection].summary
		}
		drawListItemStyled(footerRow, left+4, note, false, styleHomeMuted)
	}

	drawSplitActionBar([]string{hintBack}, []string{hintMove, "Enter Apply"})
}
