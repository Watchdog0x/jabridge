package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/buttons"
	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/buildinfo"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"github.com/Watchdog0x/jabridge/internal/selfupdate"
)

type tuiButtonsDiagTestAPI struct {
	jabraAPIBridge
	mu              sync.Mutex
	buttonStatus    buttons.Status
	busylightStatus ipc.BusylightStatus
	busylightErr    error
	busylightModes  []string
	diagChecks      []ipc.DiagnosticCheck
	diagErr         error
	configModes     []string
}

func (a *tuiButtonsDiagTestAPI) GetBusylightMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busylightStatus.Mode == "" {
		return "auto"
	}
	return a.busylightStatus.Mode
}

func (a *tuiButtonsDiagTestAPI) GetBusylightStatus() ipc.BusylightStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busylightStatus.Mode == "" {
		a.busylightStatus.Mode = "auto"
	}
	return a.busylightStatus
}

func (a *tuiButtonsDiagTestAPI) SetBusylightMode(mode string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.busylightModes = append(a.busylightModes, mode)
	if a.busylightErr != nil {
		return a.busylightErr
	}
	a.busylightStatus.Mode = mode
	active := mode == "on" || (mode == "auto" && a.busylightStatus.InCall)
	a.busylightStatus.Active = active
	a.busylightStatus.On = active
	return nil
}

func (a *tuiButtonsDiagTestAPI) GetButtons() buttons.Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.buttonStatus
}

func (a *tuiButtonsDiagTestAPI) ConfigureButtons(mode string) (buttons.Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.configModes = append(a.configModes, mode)
	a.buttonStatus.Mode = mode
	return a.buttonStatus, nil
}

func (a *tuiButtonsDiagTestAPI) DiagnoseDevice(uint16) ([]ipc.DiagnosticCheck, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.diagErr != nil {
		return nil, a.diagErr
	}
	return append([]ipc.DiagnosticCheck(nil), a.diagChecks...), nil
}

func waitActionResult(t *testing.T, results <-chan actionResult) actionResult {
	t.Helper()
	select {
	case res := <-results:
		return res
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async UI action result")
		return actionResult{}
	}
}

func renderAllRows(f *frame) string {
	var b strings.Builder
	for row := 1; row <= f.height; row++ {
		b.WriteString(rowText(f, row))
		b.WriteByte('\n')
	}
	return b.String()
}

func TestButtonsScreenLoadAndTogglePlayPause(t *testing.T) {
	withMenuState(t)
	api := &tuiButtonsDiagTestAPI{
		buttonStatus: buttons.Status{
			Mode: "off",
			Sources: []buttons.Source{
				{
					ID: "src-1", PID: 0x24c7, Connection: "usb", Ready: true,
					Controls: []buttons.Control{{Name: "play"}, {Name: "pause"}},
				},
				{
					ID: "src-2", PID: 0x2e57, Connection: "usb", Ready: false,
					Error: "permission denied",
				},
			},
		},
	}
	backend := newTUIServiceTestBackend(t, api)
	oldBackend := currentTUIBackend()
	setTUIBackend(backend)
	t.Cleanup(func() { setTUIBackend(oldBackend) })

	// Buttons menu item appears on Home when service backend is connected.
	updateSelectionState()
	hasButtons := false
	for _, item := range startMenu {
		if item.id == startMenuIDButtons && item.label == "Buttons" {
			hasButtons = true
		}
	}
	if !hasButtons {
		t.Fatalf("Home menu missing Buttons item: %#v", startMenu)
	}

	results := make(chan actionResult, 4)
	activateStartMenuItem(menuItem{id: startMenuIDButtons, label: "Buttons"}, results)
	if menuState != screenButtons {
		t.Fatalf("menuState = %d, want screenButtons", menuState)
	}
	res := waitActionResult(t, results)
	applyActionResult(res, results)

	f := newRenderTarget(t, 80, 24)
	renderButtons()
	text := renderAllRows(f)
	for _, want := range []string{"Buttons", "Off", "0b0e:24c7 (usb)", "ready · 2 mapped", "0b0e:2e57 (usb)", "permission denied", "Enter Enable play-pause"} {
		if !strings.Contains(text, want) {
			t.Fatalf("Buttons screen missing %q:\n%s", want, text)
		}
	}

	// Press Enter to enable play-pause music control.
	handleKeyEvent(keyEnter, results)
	res = waitActionResult(t, results)
	applyActionResult(res, results)
	if buttonsView.status.Mode != "play-pause" {
		t.Fatalf("mode after toggle = %q, want play-pause", buttonsView.status.Mode)
	}
	f = newRenderTarget(t, 80, 24)
	renderButtons()
	text = renderAllRows(f)
	if !strings.Contains(text, "On (play-pause)") || !strings.Contains(text, "Enter Turn off") {
		t.Fatalf("Buttons screen did not reflect enabled play-pause:\n%s", text)
	}

	// Press Enter again to turn off.
	handleKeyEvent(keyEnter, results)
	res = waitActionResult(t, results)
	applyActionResult(res, results)
	if buttonsView.status.Mode != "off" {
		t.Fatalf("mode after second toggle = %q, want off", buttonsView.status.Mode)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.configModes) != 2 || api.configModes[0] != "play-pause" || api.configModes[1] != "off" {
		t.Fatalf("unexpected configure calls: %v", api.configModes)
	}
}

func makeCatalogProps(n int) map[string]modelcatalog.Property {
	props := make(map[string]modelcatalog.Property, n)
	for i := 0; i < n; i++ {
		props[fmt.Sprintf("prop%02d", i)] = modelcatalog.Property{Name: fmt.Sprintf("prop%02d", i)}
	}
	return props
}

func TestDiagnosticsScreenExactAndFallbackCatalogStatus(t *testing.T) {
	api := &tuiButtonsDiagTestAPI{
		diagChecks: []ipc.DiagnosticCheck{
			{Feature: "hidraw", State: "ok", Detail: "device readable"},
			{Feature: "firmware-read", State: "ok", Detail: "5.12.0"},
			{Feature: "clock", State: "ready", Detail: "address 3 answered"},
		},
	}
	backend := newTUIServiceTestBackend(t, api)
	oldBackend := currentTUIBackend()
	setTUIBackend(backend)
	t.Cleanup(func() { setTUIBackend(oldBackend) })

	oldLookup := lookupDiagnosticsModelFunc
	t.Cleanup(func() { lookupDiagnosticsModelFunc = oldLookup })

	base := &jabra_DeviceInfo{
		deviceID: 0, productID: 0x1142, deviceName: "Jabra Engage 75 SE",
		deviceConnection: deviceConnectionType_USB, firmwareVersion: "5.12.0",
	}

	t.Run("exact-match", func(t *testing.T) {
		withMenuState(t)
		withDeviceState(t, devices{0: base}, 0, -1)
		lookupDiagnosticsModelFunc = func(*jabra_DeviceInfo) (*modelcatalog.Capabilities, error) {
			return &modelcatalog.Capabilities{
				ProductName:          "Jabra Engage 75 SE",
				Variant:              "01-46",
				Firmware:             "5.12.0",
				DeviceFirmware:       "5.12.0",
				ExactFirmwareProfile: true,
				Properties:           makeCatalogProps(66),
			}, nil
		}

		updateSelectionState()
		hasDiag := false
		for _, item := range startMenu {
			if item.id == startMenuIDDiagnostics && item.label == "Diagnostics" {
				hasDiag = true
			}
		}
		if !hasDiag {
			t.Fatalf("Home menu missing Diagnostics item: %#v", startMenu)
		}

		results := make(chan actionResult, 4)
		activateStartMenuItem(menuItem{id: startMenuIDDiagnostics, label: "Diagnostics"}, results)
		res := waitActionResult(t, results)
		applyActionResult(res, results)

		f := newRenderTarget(t, 100, 30)
		renderDiagnostics()
		text := renderAllRows(f)
		for _, want := range []string{"Diagnostics", "Jabra Engage 75 SE", "Exact (5.12.0)", "Exact match", "66 properties", "hidraw", "jabridge debug"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Diagnostics exact view missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("fallback-view-only", func(t *testing.T) {
		withMenuState(t)
		withDeviceState(t, devices{0: base}, 0, -1)
		lookupDiagnosticsModelFunc = func(*jabra_DeviceInfo) (*modelcatalog.Capabilities, error) {
			return &modelcatalog.Capabilities{
				ProductName:          "Jabra Engage 75 SE",
				Firmware:             "5.11.0",
				DeviceFirmware:       "5.12.0",
				ExactFirmwareProfile: false,
				Properties:           makeCatalogProps(42),
			}, nil
		}

		results := make(chan actionResult, 4)
		activateStartMenuItem(menuItem{id: startMenuIDDiagnostics, label: "Diagnostics"}, results)
		res := waitActionResult(t, results)
		applyActionResult(res, results)

		// Move selection to Editability row and verify fallback live-check explanation.
		currentSelection = 1
		f := newRenderTarget(t, 100, 30)
		renderDiagnostics()
		text := renderAllRows(f)
		for _, want := range []string{"Fallback 5.11.0 (dev 5.12.0)", "Fallback (live checks)", "readback"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Diagnostics fallback view missing %q:\n%s", want, text)
			}
		}
	})
}

func TestAppUpdateScreenFromHomeMenu(t *testing.T) {
	oldSelfUpdate := buildinfo.SelfUpdate
	oldCheck := checkAppUpdateFunc
	oldInstall := installTUIAppUpdateFunc
	t.Cleanup(func() {
		buildinfo.SelfUpdate = oldSelfUpdate
		checkAppUpdateFunc = oldCheck
		installTUIAppUpdateFunc = oldInstall
	})

	t.Run("hidden-when-disabled", func(t *testing.T) {
		withMenuState(t)
		withDeviceState(t, devices{}, -1, -1)
		buildinfo.SelfUpdate = "disabled"
		updateSelectionState()
		for _, item := range startMenu {
			if item.id == startMenuIDAppUpdate {
				t.Fatalf("Check for app update appeared when SelfUpdate is disabled: %#v", startMenu)
			}
		}
	})

	t.Run("available-and-install", func(t *testing.T) {
		withMenuState(t)
		withDeviceState(t, devices{}, -1, -1)
		buildinfo.SelfUpdate = "enabled"
		updateSelectionState()
		found := false
		for _, item := range startMenu {
			if item.id == startMenuIDAppUpdate && item.label == "Check for app update" {
				found = true
			}
		}
		if !found {
			t.Fatalf("Home menu missing Check for app update: %#v", startMenu)
		}

		checkAppUpdateFunc = func(context.Context) (*selfupdate.Client, selfupdate.Plan, error) {
			return nil, selfupdate.Plan{Version: "9.9.9", NewerThanCurrent: true, ReleaseURL: "https://example.invalid/v9.9.9"}, nil
		}
		installed := ""
		installTUIAppUpdateFunc = func(_ context.Context, _ *selfupdate.Client, plan selfupdate.Plan) error {
			installed = plan.Version
			return nil
		}

		results := make(chan actionResult, 4)
		activateStartMenuItem(menuItem{id: startMenuIDAppUpdate, label: "Check for app update"}, results)
		if menuState != screenAppUpdate {
			t.Fatalf("menuState = %d, want screenAppUpdate", menuState)
		}
		res := waitActionResult(t, results)
		applyActionResult(res, results)

		f := newRenderTarget(t, 90, 26)
		renderAppUpdate()
		text := renderAllRows(f)
		for _, want := range []string{"App update", "9.9.9", "Not now (back)", "Install Jabridge 9.9.9 now"} {
			if !strings.Contains(text, want) {
				t.Fatalf("App update screen missing %q:\n%s", want, text)
			}
		}

		// Default selection (0) is safe "Not now (back)"; move down to Install and press Enter.
		handleKeyEvent(keyDown, results)
		handleKeyEvent(keyEnter, results)
		res = waitActionResult(t, results)
		applyActionResult(res, results)
		if installed != "9.9.9" || appUpdateView.installedVersion != "9.9.9" {
			t.Fatalf("installed=%q view=%q, want 9.9.9", installed, appUpdateView.installedVersion)
		}
	})

	t.Run("error-state", func(t *testing.T) {
		withMenuState(t)
		withDeviceState(t, devices{}, -1, -1)
		buildinfo.SelfUpdate = "enabled"
		checkAppUpdateFunc = func(context.Context) (*selfupdate.Client, selfupdate.Plan, error) {
			return nil, selfupdate.Plan{}, errors.New("offline")
		}
		results := make(chan actionResult, 4)
		activateStartMenuItem(menuItem{id: startMenuIDAppUpdate, label: "Check for app update"}, results)
		res := waitActionResult(t, results)
		applyActionResult(res, results)

		f := newRenderTarget(t, 80, 24)
		renderAppUpdate()
		text := renderAllRows(f)
		if !strings.Contains(text, "Check failed") || !strings.Contains(text, "offline") {
			t.Fatalf("App update error state missing details:\n%s", text)
		}
	})
}

func TestBusylightScreenLoadAndModeToggle(t *testing.T) {
	withMenuState(t)
	api := &tuiButtonsDiagTestAPI{
		busylightStatus: ipc.BusylightStatus{
			Mode:   "auto",
			Active: true,
			On:     true,
			InCall: true,
			App:    "Vesktop",
		},
	}
	backend := newTUIServiceTestBackend(t, api)
	oldBackend := currentTUIBackend()
	setTUIBackend(backend)
	t.Cleanup(func() { setTUIBackend(oldBackend) })

	// Busylight menu item appears on Home when service backend is connected.
	updateSelectionState()
	hasBusylight := false
	for _, item := range startMenu {
		if item.id == startMenuIDBusylight && item.label == "Busylight" {
			hasBusylight = true
		}
	}
	if !hasBusylight {
		t.Fatalf("Home menu missing Busylight item: %#v", startMenu)
	}

	results := make(chan actionResult, 4)
	activateStartMenuItem(menuItem{id: startMenuIDBusylight, label: "Busylight"}, results)
	if menuState != screenBusylight {
		t.Fatalf("menuState = %d, want screenBusylight", menuState)
	}
	res := waitActionResult(t, results)
	applyActionResult(res, results)

	f := newRenderTarget(t, 80, 24)
	renderBusylight()
	text := renderAllRows(f)
	for _, want := range []string{"Busylight", "Auto", "On", "Off", "Current", "Active (Vesktop)", "Enter Apply"} {
		if !strings.Contains(text, want) {
			t.Fatalf("Busylight screen missing %q:\n%s", want, text)
		}
	}

	// Move down to Off (index 2) and press Enter.
	handleKeyEvent(keyDown, results)
	handleKeyEvent(keyDown, results)
	handleKeyEvent(keyEnter, results)
	res = waitActionResult(t, results)
	applyActionResult(res, results)
	if busylightView.status.Mode != "off" || busylightView.status.Active {
		t.Fatalf("busylight status after selecting Off = %+v", busylightView.status)
	}

	// Move up to On (index 1) and simulate a hardware error; screen must remain loaded and keep previous mode.
	api.mu.Lock()
	api.busylightErr = errors.New("not supported")
	api.mu.Unlock()
	handleKeyEvent(keyUp, results)
	handleKeyEvent(keyEnter, results)
	res = waitActionResult(t, results)
	applyActionResult(res, results)
	if !busylightView.loaded || busylightView.status.Mode != "off" {
		t.Fatalf("error corrupted loaded busylight view: %+v", busylightView)
	}

	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.busylightModes) != 2 || api.busylightModes[0] != "off" || api.busylightModes[1] != "on" {
		t.Fatalf("unexpected busylight mode calls: %v", api.busylightModes)
	}
}
