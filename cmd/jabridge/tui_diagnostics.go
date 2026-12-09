package main

import (
	"fmt"
	"strings"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
)

type diagnosticRow struct {
	label  string
	value  string
	detail string
	style  string
}

type diagnosticsViewState struct {
	loading      bool
	loaded       bool
	generation   uint64
	hasTarget    bool
	targetID     uint16
	deviceName   string
	productID    uint16
	kind         string
	connection   string
	firmware     string
	checks       []ipc.DiagnosticCheck
	checksErr    string
	capabilities *modelcatalog.Capabilities
	catalogErr   string
	rows         []diagnosticRow
}

// Owned only by the UI event loop.
var diagnosticsView diagnosticsViewState

// Overridden in tests so unit tests never reach the network.
var lookupDiagnosticsModelFunc = lookupDeviceModel

func openDiagnosticsScreen(results chan<- actionResult) {
	menuState = screenDiagnostics
	currentSelection = 0
	diagnosticsView = diagnosticsViewState{}
	startDiagnosticsLoad(results)
}

func diagnosticsTargetDevice() (*jabra_DeviceInfo, bool) {
	items := switchableDevices()
	if diagnosticsView.hasTarget {
		for _, item := range items {
			if item.Device != nil && item.Device.deviceID == diagnosticsView.targetID {
				return item.Device, true
			}
		}
	}
	if headset, exists := selectedHeadsetSnapshot(); exists {
		return headset, true
	}
	if dongle, exists := selectedDongleSnapshot(); exists {
		return dongle, true
	}
	if len(items) > 0 && items[0].Device != nil {
		return items[0].Device, true
	}
	return nil, false
}

func handleDiagnosticsKey(event keyEvent, results chan<- actionResult) bool {
	if menuState != screenDiagnostics {
		return false
	}
	if navigationKey(event) == keyBack {
		return false
	}
	if uiBusy() {
		return true
	}
	if n := firmwareNumber(event); n != 0 {
		items := switchableDevices()
		if n < 1 || n > len(items) {
			setStatus("Choose a connected device number", true)
			return true
		}
		if items[n-1].Device != nil {
			diagnosticsView.hasTarget = true
			diagnosticsView.targetID = items[n-1].Device.deviceID
			currentSelection = 0
			startDiagnosticsLoad(results)
		}
		return true
	}
	return false
}

func startDiagnosticsLoad(results chan<- actionResult) {
	device, exists := diagnosticsTargetDevice()
	if !exists || device == nil {
		diagnosticsView = diagnosticsViewState{loaded: true}
		requestUIRedraw()
		return
	}
	snapshot := cloneDeviceInfo(device)
	diagnosticsView.generation++
	gen := diagnosticsView.generation
	diagnosticsView.loading = true
	diagnosticsView.hasTarget = true
	diagnosticsView.targetID = snapshot.deviceID
	diagnosticsView.deviceName = snapshot.deviceName
	diagnosticsView.productID = snapshot.productID
	diagnosticsView.kind = tuiDeviceShortKind(snapshot)
	diagnosticsView.connection = tuiDeviceConnectionLabel(snapshot)
	diagnosticsView.firmware = valueOrUnknown(snapshot.firmwareVersion)
	requestUIRedraw()
	setStatus("Reading diagnostics for "+snapshot.deviceName+"...", false)
	useIPC := currentTUIBackend() != nil
	runUIActionResult(results, func(result *actionResult) error {
		load := &diagnosticsLoadResult{
			generation: gen,
			deviceID:   snapshot.deviceID,
			deviceName: snapshot.deviceName,
			productID:  snapshot.productID,
			kind:       tuiDeviceShortKind(snapshot),
			connection: tuiDeviceConnectionLabel(snapshot),
			firmware:   valueOrUnknown(snapshot.firmwareVersion),
		}
		var (
			checks []ipc.DiagnosticCheck
			err    error
		)
		if useIPC {
			checks, err = loadIPCDiagnostics(snapshot.deviceID)
		} else {
			checks, err = (&jabraAPIBridge{}).DiagnoseDevice(snapshot.deviceID)
		}
		if err != nil {
			load.checksErr = err.Error()
		} else {
			load.checks = checks
		}
		capabilities, catErr := lookupDiagnosticsModelFunc(snapshot)
		if catErr != nil {
			load.catalogErr = catErr.Error()
		} else {
			load.capabilities = capabilities
		}
		result.diagnosticsLoad = load
		result.message = "Diagnostics ready"
		return nil
	})
}

func applyDiagnosticsLoad(load *diagnosticsLoadResult, err error) {
	if load == nil || load.generation != diagnosticsView.generation {
		return
	}
	diagnosticsView.loading = false
	diagnosticsView.loaded = true
	if err != nil {
		diagnosticsView.checksErr = err.Error()
		diagnosticsView.rows = buildDiagnosticsRows(load)
		currentSelection = clampSelection(currentSelection, len(diagnosticsView.rows))
		requestUIRedraw()
		return
	}
	diagnosticsView.hasTarget = true
	diagnosticsView.targetID = load.deviceID
	diagnosticsView.deviceName = load.deviceName
	diagnosticsView.productID = load.productID
	diagnosticsView.kind = load.kind
	diagnosticsView.connection = load.connection
	diagnosticsView.firmware = load.firmware
	diagnosticsView.checks = load.checks
	diagnosticsView.checksErr = load.checksErr
	diagnosticsView.capabilities = load.capabilities
	diagnosticsView.catalogErr = load.catalogErr
	diagnosticsView.rows = buildDiagnosticsRows(load)
	currentSelection = clampSelection(currentSelection, len(diagnosticsView.rows))
	requestUIRedraw()
}

func buildDiagnosticsRows(load *diagnosticsLoadResult) []diagnosticRow {
	if load == nil {
		return nil
	}
	var rows []diagnosticRow
	if cap := load.capabilities; cap != nil {
		switch {
		case cap.ExactFirmwareProfile && cap.DeviceFirmware != "":
			rows = append(rows,
				diagnosticRow{
					label:  "Catalog profile",
					value:  "Exact (" + cap.Firmware + ")",
					detail: fmt.Sprintf("Exact firmware match (%s) in Jabra catalog for %s.", cap.Firmware, cap.ProductName),
					style:  styleTitle,
				},
				diagnosticRow{
					label:  "Editability",
					value:  "Exact match",
					detail: "Exact match: validated controls can be edited; unverified controls stay view-only.",
					style:  styleHomeMuted,
				},
			)
		case cap.DeviceFirmware != "":
			rows = append(rows,
				diagnosticRow{
					label:  "Catalog profile",
					value:  fmt.Sprintf("Fallback %s (dev %s)", cap.Firmware, cap.DeviceFirmware),
					detail: fmt.Sprintf("Fallback catalog profile %s used because installed firmware %s has no exact profile.", cap.Firmware, cap.DeviceFirmware),
					style:  styleWarn,
				},
				diagnosticRow{
					label:  "Editability",
					value:  "View-only fallback",
					detail: "Fallback profile keeps firmware-specific controls view-only to prevent wrong writes.",
					style:  styleWarn,
				},
			)
		default:
			rows = append(rows,
				diagnosticRow{
					label:  "Catalog profile",
					value:  "Catalog " + cap.Firmware,
					detail: fmt.Sprintf("Catalog profile %s loaded; installed device firmware is unavailable.", cap.Firmware),
					style:  styleWarn,
				},
				diagnosticRow{
					label:  "Editability",
					value:  "View-only (fw unknown)",
					detail: "Controls stay view-only until installed firmware version is confirmed.",
					style:  styleHomeMuted,
				},
			)
		}
		modelDetail := fmt.Sprintf("%s (%d SDK properties)", cap.ProductName, len(cap.Properties))
		if cap.Variant != "" {
			modelDetail = fmt.Sprintf("%s · variant %s · %d properties", cap.ProductName, cap.Variant, len(cap.Properties))
		}
		rows = append(rows, diagnosticRow{
			label:  "Catalog model",
			value:  fmt.Sprintf("%d properties", len(cap.Properties)),
			detail: modelDetail,
			style:  styleText,
		})
	} else {
		reason := strings.TrimSpace(load.catalogErr)
		if reason == "" {
			reason = "catalog metadata unavailable"
		}
		rows = append(rows,
			diagnosticRow{
				label:  "Catalog profile",
				value:  "Unavailable",
				detail: "Catalog unavailable: " + reason,
				style:  styleWarn,
			},
			diagnosticRow{
				label:  "Editability",
				value:  "Built-in controls only",
				detail: "Only built-in validated controls are editable; unverified properties stay view-only.",
				style:  styleHomeMuted,
			},
		)
	}

	if load.checksErr != "" {
		rows = append(rows, diagnosticRow{
			label:  "Live checks",
			value:  "Unavailable",
			detail: "Live checks unavailable: " + load.checksErr,
			style:  styleWarn,
		})
	} else if len(load.checks) == 0 {
		rows = append(rows, diagnosticRow{
			label:  "Live checks",
			value:  "None reported",
			detail: "Service reported no diagnostic checks for this device.",
			style:  styleHomeMuted,
		})
	} else {
		for _, check := range load.checks {
			state := strings.TrimSpace(check.State)
			if state == "" {
				state = "info"
			}
			val := state
			if d := strings.TrimSpace(check.Detail); d != "" {
				val = state + " · " + d
			}
			rows = append(rows, diagnosticRow{
				label:  check.Feature,
				value:  val,
				detail: fmt.Sprintf("%s [%s]: %s", check.Feature, state, strings.TrimSpace(check.Detail)),
				style:  diagnosticStateStyle(state),
			})
		}
	}

	rows = append(rows, diagnosticRow{
		label:  "Shareable report",
		value:  "jabridge debug",
		detail: "Run 'jabridge debug' in a terminal to save a shareable diagnostics report.",
		style:  styleHomeMuted,
	})
	return rows
}

func diagnosticStateStyle(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "ok", "ready", "supported", "available", "pass", "verified":
		return styleTitle
	case "warn", "warning", "partial", "fallback", "blocked", "denied", "error", "fail", "failed":
		return styleWarn
	case "unsupported", "unavailable", "skipped", "none", "off":
		return styleHomeMuted
	default:
		return styleText
	}
}

func diagnosticsRowCount() int {
	return len(diagnosticsView.rows)
}

func renderDiagnostics() {
	drawingBox()
	drawListHeading("Diagnostics", currentSelection, len(diagnosticsView.rows))
	left, _, panelBottom := panelBounds()
	if diagnosticsView.loading && !diagnosticsView.loaded {
		drawCentered(9, loadingGlyph()+" Running read-only device diagnostics...", false)
		drawSplitActionBar([]string{hintBack}, nil)
		return
	}
	if !diagnosticsView.hasTarget {
		drawCentered(9, "No device connected", false)
		drawCentered(11, "Connect a Jabra device or run 'jabridge debug' in a terminal.", false)
		drawSplitActionBar([]string{hintBack}, nil)
		return
	}

	infoLines := []string{
		infoLine("Device", fmt.Sprintf("%s (0b0e:%04x)", diagnosticsView.deviceName, diagnosticsView.productID)),
		infoLine("Connection", fmt.Sprintf("%s · %s", diagnosticsView.kind, diagnosticsView.connection)),
		infoLine("Firmware", valueOrUnknown(diagnosticsView.firmware)),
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
	row++

	listBottom := panelBottom
	detailRow := -1
	if listBottom-row >= 3 {
		listBottom--
		detailRow = listBottom
	}
	visibleRows := max(1, listBottom-row)
	start, end := listWindow(currentSelection, len(diagnosticsView.rows), visibleRows)
	drawListWindowHint(row-1, start, end, len(diagnosticsView.rows))
	for i := start; i < end && row < listBottom; i++ {
		item := diagnosticsView.rows[i]
		drawLabelValueStyled(row, item.label, item.value, i == currentSelection, item.style)
		row++
	}
	if detailRow >= 0 {
		detail := "Read-only diagnostics. Run 'jabridge debug' for a shareable file."
		if currentSelection >= 0 && currentSelection < len(diagnosticsView.rows) && diagnosticsView.rows[currentSelection].detail != "" {
			detail = diagnosticsView.rows[currentSelection].detail
		}
		drawListItemStyled(detailRow, left+4, detail, false, styleHomeMuted)
	}

	right := []string{"↑/↓ Scroll", "Enter Refresh"}
	if len(switchableDevices()) > 1 {
		right = append([]string{"1-9 Device"}, right...)
	}
	drawSplitActionBar([]string{hintBack}, right)
}
