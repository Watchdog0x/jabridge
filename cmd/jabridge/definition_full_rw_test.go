package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"github.com/Watchdog0x/jabridge/internal/propdefs"
	"golang.org/x/sys/unix"
)

type fakeConfigModeDefinitionIO struct {
	*fakeDefinitionIO
	enterCalls []byte
	endCalls   []byte
	enterErr   error
	endErr     error
	events     []string
}

func newFakeConfigModeDefinitionIO() *fakeConfigModeDefinitionIO {
	return &fakeConfigModeDefinitionIO{fakeDefinitionIO: newFakeDefinitionIO()}
}

func (f *fakeConfigModeDefinitionIO) EnterConfigMode(address byte) error {
	f.enterCalls = append(f.enterCalls, address)
	f.events = append(f.events, "enter-config-mode")
	return f.enterErr
}

func (f *fakeConfigModeDefinitionIO) WriteCommand(address, class, op byte, payload []byte) error {
	f.events = append(f.events, "write")
	return f.fakeDefinitionIO.WriteCommand(address, class, op, payload)
}

func (f *fakeConfigModeDefinitionIO) EndConfigModeAndReconnect(address byte) error {
	f.endCalls = append(f.endCalls, address)
	f.events = append(f.events, "end-config-mode")
	return f.endErr
}

func withFakeCustomDefinitionWriteIO(t *testing.T, io definitionIO) {
	t.Helper()
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
	old := definitionWriteIO
	definitionWriteIO = func(_ *jabra_DeviceInfo, _ string, _ byte, _ string, action func(definitionIO) error) error {
		return action(io)
	}
	t.Cleanup(func() { definitionWriteIO = old })
}

func TestDefinitionConfigModeWriteAndReconnectFlow(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	cam := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x3020,
		deviceName:          "Jabra PanaCast 20",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      8,
		gnpDestinationKnown: true,
		instance:            "panacast20",
	}
	profile := &modelcatalog.Capabilities{
		PID:        0x3020,
		DeviceType: "Video",
		Properties: map[string]modelcatalog.Property{
			"zoomModeInConfigMode": {
				Name:           "zoomModeInConfigMode",
				Kind:           "Enum",
				PossibleValues: []string{"fullScreen", "intelligentZoom", "activeSpeaker"},
			},
		},
	}
	rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, profile, addressedQueryForTest(map[string][]byte{
		"0:13/a6/": {1}, // intelligentZoom
	}, nil))
	if len(rows) != 1 || rows[0].key() != "zoom-mode-in-config-mode" || !rows[0].editable() {
		t.Fatalf("config-mode rows = %+v", rows)
	}
	if info := ipcSettingInfo("headset", rows[0]); !info.Editable || !info.MayRestart {
		t.Fatalf("config-mode IPC info = %+v, want Editable=true MayRestart=true", info)
	}

	sim := newFakeConfigModeDefinitionIO()
	sim.registers["0:13/a6/"] = []byte{1}
	withFakeCustomDefinitionWriteIO(t, sim)

	val, changed, err := applyDeviceSettingFromText(cam, rows[0], "fullScreen")
	if err != nil || !changed || val != "fullScreen" {
		t.Fatalf("config-mode write = (%q, %v, %v)", val, changed, err)
	}
	if got := strings.Join(sim.events, ","); got != "enter-config-mode,write,end-config-mode" {
		t.Fatalf("config-mode sequence = %q, want enter-config-mode,write,end-config-mode", got)
	}
	if len(sim.writes) != 1 || sim.writes[0].Class != 0x13 || sim.writes[0].Op != 0xa6 || !bytes.Equal(sim.writes[0].Payload, []byte{0}) {
		t.Fatalf("config-mode writes = %+v", sim.writes)
	}

	// Failure to enter config mode aborts before sending any write command.
	denied := newFakeConfigModeDefinitionIO()
	denied.registers["0:13/a6/"] = []byte{1}
	denied.enterErr = errors.New("device denied configuration permission")
	withFakeCustomDefinitionWriteIO(t, denied)
	if _, _, err := applyDeviceSettingFromText(cam, rows[0], "fullScreen"); err == nil || len(denied.writes) != 0 || len(denied.endCalls) != 0 {
		t.Fatalf("enter-config failure did not abort cleanly: err=%v writes=%d end=%d", err, len(denied.writes), len(denied.endCalls))
	}
}

func TestDefinitionMultiCommandCameraDefaultWrite(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	cam := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x3020,
		deviceName:          "Jabra PanaCast 20",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      8,
		gnpDestinationKnown: true,
		instance:            "panacast20",
	}
	profile := &modelcatalog.Capabilities{
		PID:        0x3020,
		DeviceType: "Video",
		Properties: map[string]modelcatalog.Property{
			"autoWhiteBalanceEnabledDefault": {
				Name:           "autoWhiteBalanceEnabledDefault",
				Kind:           "Enum",
				PossibleValues: []string{"true", "false"},
			},
		},
	}
	rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, profile, addressedQueryForTest(map[string][]byte{
		"2:26/16/": {0xa0, 0x0f, 0x01}, // value=4000, auto=1
	}, nil))
	if len(rows) != 1 || rows[0].key() != "auto-white-balance-enabled-default" || !rows[0].editable() {
		t.Fatalf("camera default rows = %+v", rows)
	}

	sim := newFakeDefinitionIO()
	sim.registers["2:26/16/"] = []byte{0xa0, 0x0f, 0x01}
	withFakeDefinitionWriteIO(t, sim, nil, nil)

	val, changed, err := applyDeviceSettingFromText(cam, rows[0], "off")
	if err != nil || !changed || val != "off" {
		t.Fatalf("camera default write = (%q, %v, %v)", val, changed, err)
	}
	if len(sim.writes) != 2 {
		t.Fatalf("expected 2 writes (setting + persist), got %d: %+v", len(sim.writes), sim.writes)
	}
	want0 := propdefs.Command{Address: 2, Class: 0x26, Op: 0x16, Payload: []byte{0xa0, 0x0f, 0x00}}
	want1 := propdefs.Command{Address: 2, Class: 0x13, Op: 0xa5, Payload: []byte{0x01}}
	if sim.writes[0].Address != want0.Address || sim.writes[0].Class != want0.Class || sim.writes[0].Op != want0.Op || !bytes.Equal(sim.writes[0].Payload, want0.Payload) {
		t.Fatalf("write[0] = %+v, want %+v", sim.writes[0], want0)
	}
	if sim.writes[1].Address != want1.Address || sim.writes[1].Class != want1.Class || sim.writes[1].Op != want1.Op || !bytes.Equal(sim.writes[1].Payload, want1.Payload) {
		t.Fatalf("write[1] = %+v, want %+v", sim.writes[1], want1)
	}
}

func TestDefinitionStringAndWireBoundedIntegerWrite(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	cam := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x3020,
		deviceName:          "Jabra PanaCast 20",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      8,
		gnpDestinationKnown: true,
		instance:            "panacast20",
	}
	profile := &modelcatalog.Capabilities{
		PID:        0x3020,
		DeviceType: "Video",
		Properties: map[string]modelcatalog.Property{
			"idleScreenText": {Name: "idleScreenText", Kind: "String"},
			"whiteBalance":   {Name: "whiteBalance", Kind: "Integer"},
		},
	}
	rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, profile, addressedQueryForTest(map[string][]byte{
		"0:13/75/": append([]byte{5}, []byte("Ready")...),
		"2:26/16/": {0xa0, 0x0f, 0x00}, // value=4000, auto=0
	}, nil))
	byKey := map[string]deviceSettingValue{}
	for _, r := range rows {
		byKey[r.key()] = r
	}
	strRow, ok := byKey["idle-screen-text"]
	if !ok || !strRow.editable() || strRow.Text == nil || strRow.Text.Value != "Ready" || strRow.Text.Definition.Numeric {
		t.Fatalf("string row = %+v", strRow)
	}
	intRow, ok := byKey["white-balance"]
	if !ok || !intRow.editable() || intRow.Text == nil || intRow.Text.Value != "4000" || !intRow.Text.Definition.Numeric {
		t.Fatalf("wire-bounded int row = %+v", intRow)
	}

	sim := newFakeDefinitionIO()
	sim.registers["0:13/75/"] = append([]byte{5}, []byte("Ready")...)
	sim.registers["2:26/16/"] = []byte{0xa0, 0x0f, 0x00}
	withFakeDefinitionWriteIO(t, sim, nil, nil)

	if val, changed, err := applyDeviceSettingFromText(cam, strRow, "Desk 1"); err != nil || !changed || val != "Desk 1" {
		t.Fatalf("string write = (%q, %v, %v)", val, changed, err)
	}
	if _, _, err := applyDeviceSettingFromText(cam, strRow, "bad\x00nul"); err == nil {
		t.Fatal("NUL byte in string was accepted")
	}

	if val, changed, err := applyDeviceSettingFromText(cam, intRow, "5200"); err != nil || !changed || val != "5200" {
		t.Fatalf("wire-bounded int write = (%q, %v, %v)", val, changed, err)
	}
	if _, _, err := applyDeviceSettingFromText(cam, intRow, "70000"); err == nil {
		t.Fatal("uint16 overflow integer was accepted")
	}
	if _, _, err := applyDeviceSettingFromText(cam, intRow, "-1"); err == nil {
		t.Fatal("negative unsigned integer was accepted")
	}
}

func TestLink370FullDynamicAndHandWrittenSettingsUnlocked(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	link370 := &jabra_DeviceInfo{
		deviceID:        7,
		productID:       0x245e,
		isDongle:        true,
		instance:        "link370",
		serialNumber:    "LINK370_TEST",
		variantType:     "01-01",
		firmwareVersion: "1.87.0",
	}
	profile := &modelcatalog.Capabilities{
		PID:            0x245e,
		Variant:        "01-01",
		Firmware:       "1.87.0",
		DeviceFirmware: "1.87.0",
		Properties: map[string]modelcatalog.Property{
			"autoPairingEnabled":          {Name: "autoPairingEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"softphoneIntegrationEnabled": {Name: "softphoneIntegrationEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"radioPower":                  {Name: "radioPower", Kind: "Enum", PossibleValues: []string{"normal", "low", "veryLow"}},
			"earcupMicsEnabled":           {Name: "earcupMicsEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		},
	}
	boolRows := readBoolSettingsSnapshot(link370, settingScopeDongle, profile, nil, func(_ *jabra_DeviceInfo, def boolSettingDefinition) (bool, error) {
		if _, ok := firstCatalogProperty(profile, def.CatalogProperties); !ok {
			return false, errors.New("GNP NAK: 0x01")
		}
		return true, nil
	})
	if len(boolRows) != 2 {
		t.Fatalf("Link 370 bool rows = %d, want 2", len(boolRows))
	}
	for _, r := range boolRows {
		if !r.Editable {
			t.Fatalf("Link 370 bool %s not editable: %+v", r.Definition.Key, r.Provenance)
		}
	}
	choiceRows := readChoiceSettingsSnapshot(link370, choiceSettingDefinitions(settingScopeDongle), profile, nil, func(*jabra_DeviceInfo, choiceSettingDefinition) ([]byte, error) {
		return []byte{1}, nil
	})
	if len(choiceRows) != 1 || choiceRows[0].Definition.Key != "wireless-range" || !choiceRows[0].Editable {
		t.Fatalf("Link 370 choice rows = %+v", choiceRows)
	}
	defRows := readDefinitionSettingsSnapshotWithAddress(link370, settingScopeDongle, profile, addressedQueryForTest(map[string][]byte{
		"0:13/ac/": {1},
	}, nil))
	if len(defRows) != 1 || defRows[0].key() != "earcup-mics-enabled" || !defRows[0].editable() {
		t.Fatalf("Link 370 dynamic rows = %+v", defRows)
	}
	sim := newFakeDefinitionIO()
	sim.registers["0:13/ac/"] = []byte{1}
	withFakeDefinitionWriteIO(t, sim, nil, nil)
	if val, changed, err := applyDeviceSettingFromText(link370, defRows[0], "off"); err != nil || !changed || val != "off" {
		t.Fatalf("Link 370 dynamic write = (%q, %v, %v)", val, changed, err)
	}
}

type fakeReconnectConfigModeIO struct {
	*fakeConfigModeDefinitionIO
	readbacksBeforeReady int
	readbackCalls        int
	reconnectCalls       int
}

func (f *fakeReconnectConfigModeIO) QueryAddress(address, class, op byte, request []byte) ([]byte, error) {
	if len(f.endCalls) > 0 {
		f.readbackCalls++
		if f.readbackCalls <= f.readbacksBeforeReady {
			return nil, syscall.ENODEV
		}
	}
	return f.fakeDefinitionIO.QueryAddress(address, class, op, request)
}

func (f *fakeReconnectConfigModeIO) ReconnectForReadback() error {
	f.reconnectCalls++
	return nil
}

func TestConfigModeReadbackReconnectSubChipAddressAndDisconnectErrors(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	oldSleep := definitionReadbackRetrySleep
	definitionReadbackRetrySleep = func(time.Duration) {}
	t.Cleanup(func() { definitionReadbackRetrySleep = oldSleep })

	// 1. Sub-chip address == 2 config-mode property sends Enter/End on default address 0,
	//    and retries readback after ENODEV via ReconnectForReadback().
	cam := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x3020,
		deviceName:          "Jabra PanaCast 20",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      8,
		gnpDestinationKnown: true,
		instance:            "panacast20",
	}
	profile := &modelcatalog.Capabilities{
		PID:        0x3020,
		DeviceType: "Video",
		Properties: map[string]modelcatalog.Property{
			"zoomMode2InConfigMode": {
				Name:           "zoomMode2InConfigMode",
				Kind:           "Enum",
				PossibleValues: []string{"fullScreen", "intelligentZoom"},
			},
		},
	}
	rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, profile, addressedQueryForTest(map[string][]byte{
		"2:13/a6/": {1},
	}, nil))
	if len(rows) != 1 || !rows[0].editable() {
		t.Fatalf("zoomMode2InConfigMode rows = %+v", rows)
	}
	sim := &fakeReconnectConfigModeIO{
		fakeConfigModeDefinitionIO: newFakeConfigModeDefinitionIO(),
		readbacksBeforeReady:       2,
	}
	sim.registers["2:13/a6/"] = []byte{1}
	withFakeCustomDefinitionWriteIO(t, sim)

	if val, changed, err := applyDeviceSettingFromText(cam, rows[0], "fullScreen"); err != nil || !changed || val != "fullScreen" {
		t.Fatalf("sub-chip config-mode write = (%q, %v, %v)", val, changed, err)
	}
	if len(sim.enterCalls) != 1 || sim.enterCalls[0] != 0 || len(sim.endCalls) != 1 || sim.endCalls[0] != 0 {
		t.Fatalf("expected Enter/End config mode on address 0, got enter=%v end=%v", sim.enterCalls, sim.endCalls)
	}
	if sim.reconnectCalls != 2 {
		t.Fatalf("expected 2 ReconnectForReadback calls on ENODEV retries, got %d", sim.reconnectCalls)
	}

	// 2. isConfigModeExitDisconnect tolerates USB reboot drops but never GNP NAK.
	for _, err := range []error{syscall.ENODEV, syscall.EIO, io.EOF, errors.New("timed out"), errors.New("device disconnected"), errors.New("poll failed")} {
		if !isConfigModeExitDisconnect(err) {
			t.Fatalf("expected %v to be treated as config-mode disconnect", err)
		}
	}
	if isConfigModeExitDisconnect(errors.New("GNP NAK: 0x01")) {
		t.Fatal("GNP NAK must not be ignored as a config-mode disconnect")
	}

	// 3. reconnectedSettingsDevice follows Engage 50 II across USB reboot (new instance)
	//    while still refusing a same-instance part swap or swapped controller identity.
	orig := engageFixture(0x4052)
	orig.usbDevicePath = "/sys/bus/usb/devices/1-2"
	orig.serialNumber = "ENGAGE50II_SN"
	rebooted := cloneDeviceInfo(orig)
	rebooted.deviceID = 9
	rebooted.instance = newDeviceInstance()
	rebooted.controlTopology = newDeviceInstance()
	withDeviceState(t, devices{9: rebooted}, 9, -1)
	if got := reconnectedSettingsDevice(orig); got == nil || got.deviceID != 9 {
		t.Fatalf("reconnectedSettingsDevice failed to follow Engage 50 II reboot: %+v", got)
	}
	// Swapped controller identity must be rejected even after reboot.
	swapped := cloneDeviceInfo(rebooted)
	swapped.controlParts[1].Identity = "DIFFERENT_CONTROLLER"
	withDeviceState(t, devices{9: swapped}, 9, -1)
	if got := reconnectedSettingsDevice(orig); got != nil {
		t.Fatalf("reconnectedSettingsDevice accepted swapped controller identity: %+v", got)
	}

	// 4. Elapsed-time readback deadline covers a 40s slow camera reboot even
	//    when read failures return immediately, and fails cleanly past the budget.
	now := time.Unix(1_700_000_000, 0)
	oldNow := definitionReadbackNow
	definitionReadbackNow = func() time.Time { return now }
	definitionReadbackRetrySleep = func(d time.Duration) { now = now.Add(d) }
	t.Cleanup(func() { definitionReadbackNow = oldNow })

	slowCam := &fakeReconnectConfigModeIO{
		fakeConfigModeDefinitionIO: newFakeConfigModeDefinitionIO(),
		readbacksBeforeReady:       40,
	}
	slowCam.registers["2:13/a6/"] = []byte{1}
	withFakeCustomDefinitionWriteIO(t, slowCam)
	if val, changed, err := applyDeviceSettingFromText(cam, rows[0], "fullScreen"); err != nil || !changed || val != "fullScreen" {
		t.Fatalf("40s slow camera reboot config-mode write = (%q, %v, %v)", val, changed, err)
	}
	if slowCam.reconnectCalls != 40 {
		t.Fatalf("expected 40 ReconnectForReadback calls across 40s reboot, got %d", slowCam.reconnectCalls)
	}

	// Persistent failures past the 55s elapsed deadline fail cleanly.
	now = time.Unix(1_700_000_000, 0)
	deadCam := &fakeReconnectConfigModeIO{
		fakeConfigModeDefinitionIO: newFakeConfigModeDefinitionIO(),
		readbacksBeforeReady:       100,
	}
	deadCam.registers["2:13/a6/"] = []byte{1}
	withFakeCustomDefinitionWriteIO(t, deadCam)
	if _, _, err := applyDeviceSettingFromText(cam, rows[0], "fullScreen"); err == nil {
		t.Fatal("expected config-mode write to fail when camera stays dead past 55s deadline")
	}
	if elapsed := now.Sub(time.Unix(1_700_000_000, 0)); elapsed < definitionConfigModeReadbackBudget {
		t.Fatalf("config-mode readback stopped too early at %v, want >= %v", elapsed, definitionConfigModeReadbackBudget)
	}
}

func TestStringGNPMaxLengthEmptyRoundTripAndWireBoundsIPC(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	cam := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x3020,
		deviceName:          "Jabra PanaCast 20",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      8,
		gnpDestinationKnown: true,
		instance:            "panacast20",
	}
	profile := &modelcatalog.Capabilities{
		PID:        0x3020,
		DeviceType: "Video",
		Properties: map[string]modelcatalog.Property{
			"idleScreenText": {Name: "idleScreenText", Kind: "String"},
			"whiteBalance":   {Name: "whiteBalance", Kind: "Integer"},
		},
	}
	rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, profile, addressedQueryForTest(map[string][]byte{
		"0:13/75/": append([]byte{5}, []byte("Ready")...),
		"2:26/16/": {0xa0, 0x0f, 0x00},
	}, nil))
	byKey := map[string]deviceSettingValue{}
	for _, r := range rows {
		byKey[r.key()] = r
	}
	// Wire-bounded integer exposes Min/Max/HasBounds to IPC/TUI upfront.
	wbInfo := ipcSettingInfo("headset", byKey["white-balance"])
	if !wbInfo.Numeric || !wbInfo.HasBounds || wbInfo.Min != 0 || wbInfo.Max != 65535 {
		t.Fatalf("white-balance IPC bounds = %+v, want [0..65535]", wbInfo)
	}
	// String MaxBytes fits inside 63-byte GNP report (<= 55 for length-prefixed).
	strRow := byKey["idle-screen-text"]
	strInfo := ipcSettingInfo("headset", strRow)
	if strInfo.MaxBytes != 55 {
		t.Fatalf("idle-screen-text MaxBytes = %d, want 55", strInfo.MaxBytes)
	}

	sim := newFakeDefinitionIO()
	sim.registers["0:13/75/"] = append([]byte{5}, []byte("Ready")...)
	withFakeDefinitionWriteIO(t, sim, nil, nil)
	// 55-byte string succeeds and encoded payload is 56 bytes (fits 63-byte GNP report).
	max55 := strings.Repeat("A", 55)
	if val, changed, err := applyDeviceSettingFromText(cam, strRow, max55); err != nil || !changed || val != max55 {
		t.Fatalf("55-byte string write = (%q, %v, %v)", val, changed, err)
	}
	if _, err := buildGNPReport(8, 1, gnpFlagCmd, sim.writes[0].Class, sim.writes[0].Op, sim.writes[0].Payload); err != nil {
		t.Fatalf("55-byte string payload failed buildGNPReport: %v", err)
	}
	// 56-byte string rejected upfront before any wire write.
	if _, _, err := applyDeviceSettingFromText(cam, strRow, strings.Repeat("A", 56)); err == nil {
		t.Fatal("56-byte string unexpectedly accepted")
	}
	// Empty-string round-trip works for AllowEmpty property (idleScreenText).
	if val, changed, err := applyDeviceSettingFromText(cam, strRow, ""); err != nil || !changed || val != "" {
		t.Fatalf("empty string round-trip = (%q, %v, %v)", val, changed, err)
	}
}

func TestOfflineSpeak510VoicePromptsReadOnlyAndEmptyCatalogVideoNoDuplicates(t *testing.T) {
	// 1. Offline Speak 510 keeps voice-prompts read-only so forbidden raw value 2 cannot be sent.
	speak510 := &jabra_DeviceInfo{deviceID: 1, productID: 0x0422, deviceName: "Jabra Speak 510"}
	offlineRows := readChoiceSettingsSnapshot(speak510, choiceSettingDefinitions(settingScopeHeadset), nil, errors.New("offline"), func(_ *jabra_DeviceInfo, d choiceSettingDefinition) ([]byte, error) {
		if d.Key == "voice-prompts" {
			return []byte{1}, nil
		}
		return nil, errors.New("GNP NAK: 0x01")
	})
	if len(offlineRows) != 1 || offlineRows[0].Definition.Key != "voice-prompts" || offlineRows[0].Editable {
		t.Fatalf("offline Speak 510 voice-prompts should be read-only, got %+v", offlineRows)
	}

	// 2. Empty-catalog PanaCast 20 probe emits no duplicate rows for shared registers.
	cam := &jabra_DeviceInfo{deviceID: 0, productID: 0x3020, deviceName: "Jabra PanaCast 20", deviceConnection: deviceConnectionType_USB, gnpDestination: 8, gnpDestinationKnown: true}
	emptyVideo := &modelcatalog.Capabilities{PID: 0x3020, DeviceType: "Video"}
	probedRows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, emptyVideo, addressedQueryForTest(map[string][]byte{
		"0:13/a6/": {1}, // zoomModeInConfigMode (must NOT also emit zoom-mode)
		"2:13/a6/": {1}, // zoomMode2InConfigMode (must NOT also emit zoom-mode2)
		"2:13/9e/": {0}, // cameraVideoFlicker (must NOT also emit power-frequency2-in-config-mode)
		"2:13/ab/": {1}, // cameraTransitionStyle (must NOT also emit video-transition-style)
	}, nil))
	if len(probedRows) != 4 {
		var keys []string
		for _, r := range probedRows {
			keys = append(keys, r.key())
		}
		t.Fatalf("empty-catalog video probe emitted duplicates (%d rows): %v", len(probedRows), keys)
	}
	probedKeys := map[string]bool{}
	for _, r := range probedRows {
		probedKeys[r.key()] = true
	}
	for _, want := range []string{"zoom-mode-in-config-mode", "zoom-mode2-in-config-mode", "camera-video-flicker", "camera-transition-style"} {
		if !probedKeys[want] {
			t.Fatalf("empty-catalog video probe missing %q; got %v", want, probedKeys)
		}
	}
}

func TestLink400DongleSettingsAndTUIRebootSiblingTargetRefresh(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	// 1. Link 400 (0x1131) dongle supports full settings read/write.
	link400 := &jabra_DeviceInfo{
		deviceID:        8,
		productID:       0x1131,
		isDongle:        true,
		instance:        "link400",
		serialNumber:    "LINK400_TEST",
		variantType:     "01-01",
		firmwareVersion: "1.15.0",
	}
	profile := &modelcatalog.Capabilities{
		PID:            0x1131,
		Variant:        "01-01",
		Firmware:       "1.15.0",
		DeviceFirmware: "1.15.0",
		Properties: map[string]modelcatalog.Property{
			"autoPairingEnabled": {Name: "autoPairingEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"radioPower":         {Name: "radioPower", Kind: "Enum", PossibleValues: []string{"normal", "low"}},
			"earcupMicsEnabled":  {Name: "earcupMicsEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		},
	}
	boolRows := readBoolSettingsSnapshot(link400, settingScopeDongle, profile, nil, func(_ *jabra_DeviceInfo, def boolSettingDefinition) (bool, error) {
		if def.Key == "auto-pairing" {
			return true, nil
		}
		return false, errors.New("GNP NAK: 0x01")
	})
	if len(boolRows) != 1 || !boolRows[0].Editable {
		t.Fatalf("Link 400 bool rows = %+v", boolRows)
	}
	choiceRows := readChoiceSettingsSnapshot(link400, choiceSettingDefinitions(settingScopeDongle), profile, nil, func(*jabra_DeviceInfo, choiceSettingDefinition) ([]byte, error) {
		return []byte{1}, nil
	})
	if len(choiceRows) != 1 || !choiceRows[0].Editable {
		t.Fatalf("Link 400 choice rows = %+v", choiceRows)
	}

	// 2. TUI applySettingRowUpdate propagates changed Target to sibling rows and requests reload.
	withMenuState(t)
	oldTarget := &ipc.SettingTarget{ID: 1, Instance: "before-reboot"}
	newTarget := &ipc.SettingTarget{ID: 1, Instance: "after-reboot"}
	headsetSettingsScope = settingScopeHeadset
	headsetSettingsValues = []deviceSettingValue{
		{Remote: &remoteSettingValue{Device: "headset", Key: "zoom-mode-in-config-mode", Value: "intelligentZoom", Editable: true, MayRestart: true, Target: oldTarget}},
		{Remote: &remoteSettingValue{Device: "headset", Key: "hdr-enabled", Value: "On", Editable: true, Target: &ipc.SettingTarget{ID: 1, Instance: "before-reboot"}}},
	}
	inPlace := applySettingRowUpdate(&settingRowUpdate{
		scope: settingScopeHeadset,
		key:   "zoom-mode-in-config-mode",
		updated: ipc.SettingInfo{
			Device:     "headset",
			Key:        "zoom-mode-in-config-mode",
			Value:      "fullScreen",
			MayRestart: true,
			Target:     newTarget,
		},
	})
	if inPlace {
		t.Fatal("config-mode/restarting row update must trigger full reload instead of staying in-place")
	}
	if headsetSettingsValues[1].Remote.Target.Instance != "after-reboot" {
		t.Fatalf("sibling row kept stale Target %+v, want after-reboot", headsetSettingsValues[1].Remote.Target)
	}

	// 3. Hand-written attached writes respect active settings write lease.
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
	attached := &jabra_DeviceInfo{deviceID: 12, instance: "attached-12", productID: 0x24b7}
	withDeviceState(t, devices{12: attached}, 12, -1)
	release, err := beginSettingTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := writeBoolSetting(attached, boolSettingDefinition{Key: "sidetone", Scope: settingScopeHeadset, Writable: true}, true); err == nil || !strings.Contains(err.Error(), "another Jabridge change") {
		t.Fatalf("writeBoolSetting bypassed active transaction lease: %v", err)
	}
	if err := writeChoiceSetting(attached, choiceSettingValue{Editable: true, Definition: choiceSettingDefinition{Key: "voice-prompts", Scope: settingScopeHeadset, Writable: true, Choices: []settingChoice{{Name: "Voice", Raw: 1}}}}, 0); err == nil || !strings.Contains(err.Error(), "another Jabridge change") {
		t.Fatalf("writeChoiceSetting bypassed active transaction lease: %v", err)
	}
	if err := writeTextSetting(attached, textSettingDefinition{Key: "device-name", Scope: settingScopeHeadset, Writable: true, MaxBytes: 32}, "Desk"); err == nil || !strings.Contains(err.Error(), "another Jabridge change") {
		t.Fatalf("writeTextSetting bypassed active transaction lease: %v", err)
	}
}

func TestLink390ConfigModeSharedToExclusiveControlGateNoDeadlock(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	port := t.TempDir()
	for name, val := range map[string]string{
		"idVendor":  "0b0e\n",
		"idProduct": "2e56\n",
		"busnum":    "1\n",
		"devnum":    "7\n",
		"serial":    "LINK390_GATE_SN\n",
	} {
		if err := os.WriteFile(filepath.Join(port, name), []byte(val), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hidPath := filepath.Join(port, "hidraw-sim")
	if err := os.WriteFile(hidPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	oldParent := controlUSBParent
	oldOpen := openHidrawRaw
	var handlers sync.WaitGroup
	t.Cleanup(func() {
		controlUSBParent = oldParent
		openHidrawRaw = oldOpen
		handlers.Wait()
	})
	controlUSBParent = func(path string) (string, error) {
		if path == hidPath {
			return port, nil
		}
		return "", errNoControlUSBParent
	}

	var mu sync.Mutex
	var ops []string
	openHidrawRaw = func(path string, _ *controlPermit) (*hidrawConn, error) {
		sockets, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		host := os.NewFile(uintptr(sockets[0]), path)
		remote := os.NewFile(uintptr(sockets[1]), "remote-"+path)
		handlers.Add(1)
		go func() {
			defer handlers.Done()
			defer func() { _ = remote.Close() }()
			buf := make([]byte, 64)
			for {
				n, readErr := remote.Read(buf)
				if readErr != nil || n < 7 {
					return
				}
				dst, seq, flags, class, op := buf[1], buf[3], buf[4]&0xc0, buf[5], buf[6]
				mu.Lock()
				ops = append(ops, strings.ToLower(strings.TrimSpace(string([]byte{
					"0123456789abcdef"[class>>4], "0123456789abcdef"[class&0x0f], '/',
					"0123456789abcdef"[op>>4], "0123456789abcdef"[op&0x0f],
				}))))
				mu.Unlock()
				reply := make([]byte, 64)
				reply[0], reply[1], reply[2], reply[3] = gnpReportID, 0, dst, seq
				switch {
				case flags == gnpFlagQuery && class == gnpClassPairingDevice && op == 0x11:
					reply[4], reply[5], reply[6], reply[7] = 0xc7, class, op, 1
				case flags == gnpFlagCmd:
					reply[4], reply[5], reply[6] = 0xc6, 0xff, 0x00
				default:
					reply[4], reply[5], reply[6] = 0xc6, 0xfe, 0x01
				}
				if _, writeErr := remote.Write(reply); writeErr != nil {
					return
				}
			}
		}()
		return &hidrawConn{f: host, path: path, reportSize: 64}, nil
	}

	dongle := &jabra_DeviceInfo{
		deviceID:         15,
		instance:         "link390-gate-test",
		vendorID:         jabraVendorID,
		productID:        0x2e56,
		isDongle:         true,
		deviceConnection: deviceConnectionType_USB,
		usbDevicePath:    port,
		hidrawPath:       hidPath,
		serialNumber:     "LINK390_GATE_SN",
		variantType:      "04-10",
		firmwareVersion:  "3.2.0",
	}
	dongle.usbGeneration = captureScopedUSBGeneration(dongle)
	if dongle.usbGeneration == "" {
		t.Fatal("failed to capture Link 390 test USB generation")
	}
	withDeviceState(t, devices{15: dongle}, -1, 15)

	// 1. heldDefinitionIO starts with a shared permit (from openHidrawWithPermit(path, nil))
	//    and transitions cleanly to exclusive ownership inside EnterConfigMode without deadlocking.
	sharedH, err := openHidrawWithPermit(hidPath, nil)
	if err != nil {
		t.Fatalf("open shared handle failed: %v", err)
	}
	io := &heldDefinitionIO{
		device:      dongle,
		key:         "bluetooth-radio",
		h:           sharedH,
		defaultDest: gnpSrcDongle,
	}
	start := time.Now()
	if err := io.EnterConfigMode(0); err != nil {
		io.closeHandle()
		t.Fatalf("heldDefinitionIO.EnterConfigMode deadlocked or failed: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		io.closeHandle()
		t.Fatalf("EnterConfigMode took %s (possible deadlock)", time.Since(start))
	}
	if io.controlOwner == nil || !link390ControlGate.busy(port) {
		io.closeHandle()
		t.Fatal("EnterConfigMode did not acquire exclusive Link 390 control gate")
	}
	if err := io.WriteCommand(0, gnpClassConfig, 0x4c, []byte{1}); err != nil {
		io.closeHandle()
		t.Fatalf("WriteCommand under exclusive gate failed: %v", err)
	}
	io.closeHandle()
	if link390ControlGate.active() {
		t.Fatal("closeHandle left Link 390 control gate active")
	}

	// 2. writeSettingPacket acquires exclusive ownership BEFORE opening hidraw,
	//    avoiding shared -> exclusive self-deadlock on Link 390 3.2.0.
	start = time.Now()
	if err := writeSettingPacket(dongle, "bluetooth-radio", 0, 0, gnpClassConfig, 0x4c, []byte{0}, true); err != nil {
		t.Fatalf("writeSettingPacket on Link 390 3.2.0 failed: %v", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("writeSettingPacket took %s (possible deadlock)", time.Since(start))
	}
	if link390ControlGate.active() {
		t.Fatal("writeSettingPacket left Link 390 control gate active")
	}
	mu.Lock()
	gotOps := strings.Join(ops, ",")
	mu.Unlock()
	if !strings.Contains(gotOps, "0d/11,13/4c,0d/12") {
		t.Fatalf("unexpected Link 390 config-mode wire sequence: %s", gotOps)
	}
}
