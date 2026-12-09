package main

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

func TestReplaceTUIDeviceStateMirrorsService(t *testing.T) {
	withDeviceState(t, devices{}, -1, -1)
	replaceTUIDeviceState(
		[]ipc.DeviceInfo{
			{ID: 0, Name: "Link 380", PID: 0x24c7, IsDongle: true, Connection: "usb", Firmware: "1.16.0"},
			{ID: 1, Name: "Evolve2 85", PID: 0x24b9, Connection: "dongle", ParentID: 0,
				Battery: &ipc.BatteryInfo{Level: 48, Component: int(batteryHeadband)}},
		},
		[]ipc.PairedDeviceInfo{{ID: 7, Name: "Evolve2 85", Connected: true}},
		ipc.FeatureInfo{PairingList: true, BusyLight: true},
	)

	dongle, exists := selectedDongleSnapshot()
	if !exists || dongle.deviceName != "Link 380" || dongle.firmwareVersion != "1.16.0" {
		t.Fatalf("mirrored dongle = %#v, exists=%v", dongle, exists)
	}
	if dongle.hidrawPath != "" {
		t.Fatalf("TUI mirror retained a direct hidraw path: %q", dongle.hidrawPath)
	}
	if dongle.pairingList == nil || len(dongle.pairingList.pairedDevices) != 1 {
		t.Fatalf("mirrored pairing list = %#v", dongle.pairingList)
	}
	headset, exists := selectedHeadsetSnapshot()
	if !exists || headset.deviceConnection != deviceConnectionType_BT || headset.parentDeviceID != 0 {
		t.Fatalf("mirrored headset = %#v, exists=%v", headset, exists)
	}
	if headset.batteryStatus == nil || headset.batteryStatus.levelInPercent != 48 {
		t.Fatalf("mirrored battery = %#v", headset.batteryStatus)
	}
}

func TestReplaceTUIDeviceStateUsesServiceSelection(t *testing.T) {
	withDeviceState(t, devices{}, -1, -1)
	replaceTUIDeviceState(
		[]ipc.DeviceInfo{
			{ID: 0, Name: "Link 380", IsDongle: true, Connection: "usb", Selected: true},
			{ID: 1, Name: "Evolve2 65", Connection: "usb"},
			{ID: 2, Name: "Evolve2 65", Connection: "dongle", ParentID: 0, Selected: true},
		}, nil, ipc.FeatureInfo{},
	)
	if selectedDongle != 0 || selectedHeadset != 2 {
		t.Fatalf("service selection mirrored as dongle=%d headset=%d", selectedDongle, selectedHeadset)
	}
}

func TestRemoteSettingCyclesOnlyServiceChoices(t *testing.T) {
	setting := deviceSettingValue{Remote: &remoteSettingValue{
		Key: "voice-prompts", Value: "Voice", Editable: true,
		Choices: []string{"Tones", "Voice", "Off"},
	}}
	if got, err := setting.nextValueName(); err != nil || got != "Off" {
		t.Fatalf("next remote setting = %q, %v", got, err)
	}
	setting.Remote.Value = "Off"
	if got, err := setting.nextValueName(); err != nil || got != "Tones" {
		t.Fatalf("wrapped remote setting = %q, %v", got, err)
	}
}

func TestBatteryStatusFromIPCRejectsInvalidValue(t *testing.T) {
	if got := batteryStatusFromIPC(&ipc.BatteryInfo{Level: 230}); got != nil {
		t.Fatalf("invalid IPC battery was accepted: %#v", got)
	}
}

func TestReplaceTUIDeviceStateTwoDonglesDeterministicPairingList(t *testing.T) {
	pairings := []ipc.PairedDeviceInfo{{ID: 1, Name: "Evolve2 85", Connected: true}}
	for iter := 0; iter < 50; iter++ {
		withDeviceState(t, devices{}, -1, -1)
		replaceTUIDeviceState(
			[]ipc.DeviceInfo{
				{ID: 0, Name: "Link 380", PID: 0x24c7, IsDongle: true, Connection: "usb"},
				{ID: 2, Name: "Link 390", PID: 0x2e57, IsDongle: true, Connection: "usb", Selected: true},
			},
			pairings,
			ipc.FeatureInfo{PairingList: true},
		)
		d0, ok0 := deviceAt(0)
		d2, ok2 := deviceAt(2)
		if !ok0 || !ok2 {
			t.Fatalf("iter %d: missing dongles", iter)
		}
		if d0.pairingList != nil {
			t.Fatalf("iter %d: unselected dongle 0 unexpectedly received pairingList", iter)
		}
		if d2.pairingList == nil || len(d2.pairingList.pairedDevices) != 1 {
			t.Fatalf("iter %d: selected dongle 2 lost pairingList: %#v", iter, d2.pairingList)
		}
	}

	// Without Selected flags, lowest numeric dongle ID deterministically owns pairings.
	for iter := 0; iter < 50; iter++ {
		withDeviceState(t, devices{}, -1, -1)
		replaceTUIDeviceState(
			[]ipc.DeviceInfo{
				{ID: 5, Name: "Link 390", PID: 0x2e57, IsDongle: true, Connection: "usb"},
				{ID: 1, Name: "Link 380", PID: 0x24c7, IsDongle: true, Connection: "usb"},
			},
			pairings,
			ipc.FeatureInfo{PairingList: true},
		)
		d1, _ := deviceAt(1)
		d5, _ := deviceAt(5)
		if d1.pairingList == nil || d5.pairingList != nil {
			t.Fatalf("iter %d: non-deterministic pairingList assignment (d1=%v d5=%v)", iter, d1.pairingList != nil, d5.pairingList != nil)
		}
	}
}

type settingsHeaderTestAPI struct {
	jabraAPIBridge
	settings []ipc.SettingInfo
}

func (a *settingsHeaderTestAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	return a.settings, nil
}

func TestLoadIPCSettingsShowsFirmwareAndThroughBaseForDECTChild(t *testing.T) {
	api := &settingsHeaderTestAPI{
		settings: []ipc.SettingInfo{
			{Device: "headset", Key: "sidetone", Label: "Sidetone", Value: "On", Editable: true, Choices: []string{"Off", "On"}},
		},
	}
	backend := newTUIServiceTestBackend(t, api)
	old := currentTUIBackend()
	setTUIBackend(backend)
	t.Cleanup(func() { setTUIBackend(old) })

	// DECT wireless child (Engage 75 SE headset 0x1149) attached to USB base (0x1142).
	base := &jabra_DeviceInfo{
		deviceID: 0, productID: 0x1142, deviceName: "Jabra Engage 75 SE",
		deviceConnection: deviceConnectionType_USB, firmwareVersion: "5.12.0",
	}
	child := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x1149, deviceName: "Jabra Engage 75 SE",
		deviceConnection: deviceConnectionType_BT, parentDeviceID: 0, firmwareVersion: "5.12.1",
	}
	withDeviceState(t, devices{0: base, 1: child}, 1, -1)

	lines, _, err := loadIPCSettings(settingScopeHeadset)
	if err != nil {
		t.Fatalf("loadIPCSettings failed: %v", err)
	}
	joined := ""
	for _, line := range lines {
		joined += line.label + "\n"
	}
	if !strings.Contains(joined, "Through base") {
		t.Fatalf("DECT child header did not say Through base:\n%s", joined)
	}
	if !strings.Contains(joined, "Firmware:") || !strings.Contains(joined, "5.12.1") {
		t.Fatalf("Headset settings header missing Firmware line:\n%s", joined)
	}

	// Wireless headset through a USB dongle keeps "Through dongle".
	dongle := &jabra_DeviceInfo{
		deviceID: 0, productID: 0x24c7, deviceName: "Jabra Link 380", isDongle: true,
		deviceConnection: deviceConnectionType_USB, firmwareVersion: "1.16.0",
	}
	btHeadset := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x24b9, deviceName: "Jabra Evolve2 85",
		deviceConnection: deviceConnectionType_BT, parentDeviceID: 0, firmwareVersion: "2.1.0",
	}
	withDeviceState(t, devices{0: dongle, 1: btHeadset}, 1, 0)
	lines, _, err = loadIPCSettings(settingScopeHeadset)
	if err != nil {
		t.Fatalf("loadIPCSettings (dongle child) failed: %v", err)
	}
	joined = ""
	for _, line := range lines {
		joined += line.label + "\n"
	}
	if !strings.Contains(joined, "Through dongle") || !strings.Contains(joined, "2.1.0") {
		t.Fatalf("dongle child header = %q", joined)
	}
}

func TestServiceCapabilitiesCachedPerSessionAndResetOnReconnect(t *testing.T) {
	var capCalls atomic.Int32
	backend, _ := newTUIRecordingBackend(t, func(req ipc.Request) {
		if req.Method == "service.capabilities" {
			capCalls.Add(1)
		}
	})
	old := currentTUIBackend()
	setTUIBackend(backend)
	t.Cleanup(func() { setTUIBackend(old) })

	for i := 0; i < 3; i++ {
		if _, err := backend.serviceCapabilities(); err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
	}
	if got := capCalls.Load(); got != 1 {
		t.Fatalf("service.capabilities called %d times in one session, want 1", got)
	}

	// Simulate reconnect replacing the poll client: cache must invalidate.
	nextBackend, _ := newTUIRecordingBackend(t, nil)
	backend.replaceClient(nextBackend.clientSnapshot())
	if _, err := backend.serviceCapabilities(); err != nil {
		t.Fatalf("post-reconnect serviceCapabilities failed: %v", err)
	}
	if got := capCalls.Load(); got != 2 {
		t.Fatalf("service.capabilities called %d times after reconnect, want 2", got)
	}
}

type soundRecoverTestAPI struct {
	jabraAPIBridge
	mu     sync.Mutex
	target pipewire.SoundTarget
	calls  int
}

func (*soundRecoverTestAPI) GetSound() pipewire.SoundState {
	return pipewire.SoundState{Available: true}
}
func (*soundRecoverTestAPI) ChangeSound(pipewire.SoundTarget, string, int, string) (pipewire.SoundNode, error) {
	return pipewire.SoundNode{}, nil
}
func (a *soundRecoverTestAPI) RecoverSound(target pipewire.SoundTarget) (pipewire.RecoveryResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	a.target = target
	return pipewire.RecoveryResult{SequenceCompleted: true, CaptureStopped: true}, nil
}

func TestTUIIPCBackendRecoverSound(t *testing.T) {
	api := &soundRecoverTestAPI{}
	backend := newTUIServiceTestBackend(t, api)
	wantTarget := pipewire.SoundTarget{ID: 42, Token: strings.Repeat("a", 64)}
	res, err := backend.RecoverSound(context.Background(), wantTarget)
	if err != nil {
		t.Fatalf("RecoverSound failed: %v", err)
	}
	if !res.SequenceCompleted || !res.CaptureStopped {
		t.Fatalf("unexpected recovery result: %+v", res)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.calls != 1 || api.target != wantTarget {
		t.Fatalf("calls=%d target=%+v, want 1 / %+v", api.calls, api.target, wantTarget)
	}
}

type numericSettingIPCTestAPI struct {
	jabraAPIBridge
	mu        sync.Mutex
	listCalls int
	setCalls  int
	lastValue string
	setting   ipc.SettingInfo
}

func (a *numericSettingIPCTestAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.listCalls++
	return []ipc.SettingInfo{a.setting}, nil
}

func (a *numericSettingIPCTestAPI) SetSettingTarget(_, _, value string, _ ipc.SettingTarget, _ string) (ipc.SettingInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.setCalls++
	a.lastValue = value
	a.setting.Value = value
	return a.setting, nil
}

func TestIPCNumericSettingBoundsFlowThroughEditorAndInPlaceUpdate(t *testing.T) {
	withMenuState(t)
	instance := strings.Repeat("a", 32)
	target := &ipc.SettingTarget{ID: 1, Instance: instance}
	api := &numericSettingIPCTestAPI{
		setting: ipc.SettingInfo{
			Device:    "headset",
			Key:       "sidetone-gain",
			Label:     "Sidetone gain",
			Value:     "3",
			Editable:  true,
			Kind:      "text",
			MaxBytes:  4,
			Numeric:   true,
			HasBounds: true,
			Min:       -12,
			Max:       12,
			Target:    target,
		},
	}
	backend := newTUIServiceTestBackend(t, api)
	oldBackend := currentTUIBackend()
	setTUIBackend(backend)
	t.Cleanup(func() { setTUIBackend(oldBackend) })

	headset := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x24b9, deviceName: "Jabra Evolve2 85",
		deviceConnection: deviceConnectionType_USB, firmwareVersion: "2.1.0", instance: instance,
	}
	withDeviceState(t, devices{1: headset}, 1, -1)

	lines, values, err := loadIPCSettings(settingScopeHeadset)
	if err != nil {
		t.Fatalf("loadIPCSettings failed: %v", err)
	}
	if len(values) != 1 || values[0].Remote == nil {
		t.Fatalf("loaded values = %#v", values)
	}
	remote := values[0].Remote
	if !remote.Numeric || !remote.HasBounds || remote.Min != -12 || remote.Max != 12 {
		t.Fatalf("numeric metadata lost in loadIPCSettings: %+v", remote)
	}

	menuState = screenHeadsetSettings
	headsetSettingsScope = settingScopeHeadset
	headsetSettingsLines = lines
	headsetSettingsValues = values
	currentSelection = 0
	newRenderTarget(t, 80, 24)

	if err := openSettingEditor(settingScopeHeadset, values[0], headset); err != nil {
		t.Fatalf("openSettingEditor failed: %v", err)
	}
	t.Cleanup(func() { activeSettingEditor = nil })
	if !activeSettingEditor.numericMode || !activeSettingEditor.hasBounds || activeSettingEditor.minValue != -12 || activeSettingEditor.maxValue != 12 {
		t.Fatalf("editor lost IPC numeric bounds: %+v", activeSettingEditor)
	}

	results := make(chan actionResult, 4)
	// PgUp steps +5 from 3 -> 8.
	handleSettingEditorKey(keyPageUp, results)
	if activeSettingEditor.text != "8" {
		t.Fatalf("text after PgUp = %q, want 8", activeSettingEditor.text)
	}
	// Out-of-range value rejected inline without saving.
	handleSettingEditorKey(keyClearText, results)
	handleSettingEditorKey(keyRuneBase+'9', results)
	handleSettingEditorKey(keyRuneBase+'9', results)
	handleSettingEditorKey(keyEnter, results)
	if activeSettingEditor == nil || !strings.Contains(activeSettingEditor.validationErr, "Out of range") {
		t.Fatalf("expected inline range error, editor=%+v", activeSettingEditor)
	}
	// Step back into bounds via keyDown (clamps from original 3 -> 2) then PgUp -> 7, then save.
	handleSettingEditorKey(keyClearText, results)
	handleSettingEditorKey(keyRuneBase+'7', results)
	handleSettingEditorKey(keyEnter, results)
	res := waitActionResult(t, results)
	if res.err != nil {
		t.Fatalf("saving numeric setting over IPC failed: %v", res.err)
	}
	applyActionResult(res, results)

	if headsetSettingsValues[0].Remote.Value != "7" {
		t.Fatalf("in-place updated value = %q, want 7", headsetSettingsValues[0].Remote.Value)
	}
	if !headsetSettingsValues[0].Remote.Numeric || !headsetSettingsValues[0].Remote.HasBounds || headsetSettingsValues[0].Remote.Min != -12 || headsetSettingsValues[0].Remote.Max != 12 {
		t.Fatalf("numeric bounds lost after in-place update: %+v", headsetSettingsValues[0].Remote)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.setCalls != 1 || api.lastValue != "7" || api.listCalls != 1 {
		t.Fatalf("setCalls=%d lastValue=%q listCalls=%d, want 1 / 7 / 1", api.setCalls, api.lastValue, api.listCalls)
	}
}

func TestTUISoundRecoverScreenUsesIPCBackend(t *testing.T) {
	withMenuState(t)
	vol := 55
	muted := false
	target := pipewire.SoundTarget{ID: 42, Token: strings.Repeat("b", 64)}
	node := pipewire.SoundNode{
		Target:      target,
		Kind:        "output",
		Name:        "Jabra Evolve2 30 SE",
		Connection:  "usb",
		Editable:    true,
		Recoverable: true,
		Volume:      &vol,
		Muted:       &muted,
	}
	api := &soundRecoverTestAPI{}
	backend := newTUIServiceTestBackend(t, api)
	oldBackend := currentTUIBackend()
	oldOverride := soundRecovererOverride
	setTUIBackend(backend)
	soundRecovererOverride = nil
	t.Cleanup(func() {
		setTUIBackend(oldBackend)
		soundRecovererOverride = oldOverride
	})

	updateSoundView(pipewire.SoundState{Available: true, Nodes: []pipewire.SoundNode{node}})
	soundDetailTarget = target
	menuState = screenSoundDetail
	entries := soundDetailEntries(node)
	recoverIdx := -1
	for i, entry := range entries {
		if entry.action == soundDetailRecover {
			recoverIdx = i
			break
		}
	}
	if recoverIdx < 0 {
		t.Fatalf("Recover audio entry missing with real IPC backend: %#v", entries)
	}
	currentSelection = recoverIdx
	results := make(chan actionResult, 4)
	handleSoundEnter(results)
	res := waitActionResult(t, results)
	if res.err != nil {
		t.Fatalf("soundRecoverAction via IPC backend failed: %v", res.err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.calls != 1 || api.target != target {
		t.Fatalf("RecoverSound calls=%d target=%+v, want 1 / %+v", api.calls, api.target, target)
	}
}
