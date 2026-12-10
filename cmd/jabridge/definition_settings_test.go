package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/history"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"github.com/Watchdog0x/jabridge/internal/propdefs"
)

func definitionHeadsetForTest(t *testing.T) *jabra_DeviceInfo {
	t.Helper()
	parent := &jabra_DeviceInfo{deviceID: 1, isDongle: true, productID: 0x2e51, firmwareVersion: "1.3.0", instance: "parent", hidrawPath: "simulated-parent"}
	child := &jabra_DeviceInfo{deviceID: 2, productID: 0x24db, variantType: "01-6D", firmwareVersion: "1.11.7", deviceConnection: deviceConnectionType_BT, parentDeviceID: 1, instance: "child"}
	withDeviceState(t, devices{1: parent, 2: child}, 2, 1)
	return child
}

func definitionProfileForTest(properties map[string]modelcatalog.Property) *modelcatalog.Capabilities {
	return &modelcatalog.Capabilities{PID: 0x24db, Variant: "01-6D", Firmware: "1.12.10", DeviceFirmware: "1.11.7", Properties: properties}
}

// Replies are keyed by class/op/request hex; anything else is a NAK.
func definitionQueryForTest(replies map[string][]byte, calls *int) definitionQuery {
	return func(class, op byte, request []byte) ([]byte, error) {
		if calls != nil {
			*calls++
		}
		reply, ok := replies[fmt.Sprintf("%02x/%02x/%x", class, op, request)]
		if !ok {
			return nil, errors.New("GNP NAK: 0x01")
		}
		return reply, nil
	}
}

var definitionTestProperties = map[string]modelcatalog.Property{
	"earcupMicsEnabled":   {Name: "earcupMicsEnabled", SettingID: "EARCUP_MICROPHONE", Kind: "Enum", PossibleValues: []string{"true", "false"}},
	"hidDevice":           {Name: "hidDevice", Kind: "Enum", PossibleValues: []string{"disable", "enable"}},
	"currentLanguage":     {Name: "currentLanguage", SettingID: "DEVICE_LANGUAGE", Kind: "Integer"},
	"sidetoneEnabledDsp":  {Name: "sidetoneEnabledDsp", SettingID: "SIDETONE", Kind: "Enum", PossibleValues: []string{"true", "false"}},
	"sidetoneLevel":       {Name: "sidetoneLevel", SettingID: "SIDETONE_LEVEL", Kind: "Integer"},
	"callAcceptedSound":   {Name: "callAcceptedSound", SettingID: "BOOM_ARM_GUIDANCE", Kind: "Enum", PossibleValues: []string{"soundEffects", "prompts", "off"}},
	"bluetoothMacAddress": {Name: "bluetoothMacAddress", Kind: "String"},
	"bluetoothName":       {Name: "bluetoothName", SettingID: "DEVICE_NAME", Kind: "String"},
}

var definitionTestReplies = map[string][]byte{
	"13/ac/": {1},          // earcupMicsEnabled
	"13/79/": {1},          // hidDevice = enable
	"13/08/": {0x09, 0x04}, // currentLanguage = 1033
}

func TestDefinitionRowsAreReadOnlyAndTyped(t *testing.T) {
	device := definitionHeadsetForTest(t)
	profile := definitionProfileForTest(definitionTestProperties)
	rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, profile, definitionQueryForTest(definitionTestReplies, nil))
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.key())
	}
	if got := strings.Join(keys, ","); got != "current-language,earcup-mics-enabled,hid-device" {
		t.Fatalf("rows = %s", got)
	}
	static := staticSettingKeys(settingScopeHeadset)
	for _, row := range rows {
		if static[row.key()] {
			t.Fatalf("%s collides with a hand-written key", row.key())
		}
		support := row.support()
		if support == nil || !strings.Contains(strings.Join(support.Sources, ","), "property-definition") || !strings.Contains(strings.Join(support.Sources, ","), "model-catalog") || !strings.Contains(strings.Join(support.Sources, ","), "device-read") {
			t.Fatalf("%s support = %+v", row.key(), support)
		}
		if strings.Contains(strings.Join(support.Sources, ","), "exact-firmware-profile") {
			t.Fatalf("%s claims an exact profile", row.key())
		}
		if row.key() == "current-language" || row.key() == "hid-device" {
			if row.editable() || support.State != "read-only" || support.Reason != definitionReadOnlyReason || !strings.Contains(row.help(), definitionReadOnlyReason) {
				t.Fatalf("%s should stay read-only: editable=%v support=%+v help=%q", row.key(), row.editable(), support, row.help())
			}
		} else {
			if !row.editable() || support.State != "available" {
				t.Fatalf("%s should be editable: editable=%v support=%+v", row.key(), row.editable(), support)
			}
		}
	}
	text, boolean, choice := rows[0], rows[1], rows[2]
	if text.Text == nil || text.Text.Value != "1033" || text.label() != "Device language" || text.Text.Definition.Writable {
		t.Fatalf("integer row = %+v", text.Text)
	}
	if boolean.Boolean == nil || !boolean.Boolean.Value || boolean.label() != "Earcup microphone" || !boolean.Boolean.Definition.Writable || boolean.valueName() != "On" {
		t.Fatalf("boolean row = %+v", boolean.Boolean)
	}
	if choice.Choice == nil || choice.valueName() != "enable" || choice.Choice.Raw != 1 || choice.Choice.ChoiceIndex != 1 || choice.label() != "HID device" || choice.Choice.Definition.Writable || !choice.Choice.Definition.NeedsConfigMode {
		t.Fatalf("choice row = %+v", choice.Choice)
	}
	var names []string
	for _, option := range choice.Choice.Definition.Choices {
		names = append(names, option.Name)
	}
	if got := strings.Join(names, ","); got != "disable,enable" {
		t.Fatalf("choices = %s, want the catalog subset", got)
	}
	for _, test := range []struct {
		row        deviceSettingValue
		kind       string
		editable   bool
		mayRestart bool
	}{
		{text, "text", false, false},
		{boolean, "boolean", true, false},
		{choice, "choice", false, true},
	} {
		info := ipcSettingInfo("headset", test.row)
		wantState := "read-only"
		if test.editable {
			wantState = "available"
		}
		if info.Kind != test.kind || info.Editable != test.editable || info.Support == nil || info.Support.State != wantState || info.MayRestart != test.mayRestart {
			t.Fatalf("ipc %s = %+v", test.kind, info)
		}
	}
	dongle := &jabra_DeviceInfo{isDongle: true, productID: 0x2e51}
	if !definitionCoveredProperties(dongle, settingScopeDongle, nil)["autoPairingEnabled"] || !definitionCoveredProperties(dongle, settingScopeDongle, nil)["radioPower"] || !definitionCoveredProperties(device, settingScopeHeadset, profile)["equalizerConfig"] {
		t.Fatal("hand-written coverage is incomplete")
	}
}

func TestDefinitionRowsHandleUnlistedAndFailedValues(t *testing.T) {
	device := definitionHeadsetForTest(t)
	profile := definitionProfileForTest(map[string]modelcatalog.Property{
		"hidDevice":         definitionTestProperties["hidDevice"],
		"voicePrompts":      {Name: "voicePrompts", SettingID: "AUDIO_ANNOUNCEMENTS", Kind: "Enum", PossibleValues: []string{"tones", "voice", "off"}},
		"earcupMicsEnabled": definitionTestProperties["earcupMicsEnabled"],
	})
	rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, profile, definitionQueryForTest(map[string][]byte{
		"13/79/": {2}, // factoryResetEnable, not listed by the catalog
		"13/3a/": {9}, // no translation
	}, nil))
	if len(rows) != 1 || rows[0].Choice == nil || rows[0].key() != "hid-device" {
		t.Fatalf("rows = %d", len(rows))
	}
	row := rows[0].Choice
	if row.ChoiceIndex != -1 || row.FallbackName != "factoryResetEnable" || rows[0].valueName() != "factoryResetEnable" || !strings.Contains(row.Provenance.Reason, "does not list") || rows[0].editable() {
		t.Fatalf("unlisted value row = %+v", row)
	}
}

func TestDefinitionSnapshotStopsAfterRepeatedFailuresOrBudget(t *testing.T) {
	device := definitionHeadsetForTest(t)
	profile := definitionProfileForTest(map[string]modelcatalog.Property{
		"autoMuteCallAudio": {Name: "autoMuteCallAudio", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		"busyStatePresence": {Name: "busyStatePresence", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		"currentLanguage":   definitionTestProperties["currentLanguage"],
		"earcupMicsEnabled": definitionTestProperties["earcupMicsEnabled"],
		"hidDevice":         definitionTestProperties["hidDevice"],
	})
	// Transport timeouts stop after definitionSnapshotFailures consecutive errors.
	calls := 0
	timeoutQuery := func(class, op byte, request []byte) ([]byte, error) {
		calls++
		return nil, errors.New("GNP query timed out")
	}
	if rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, profile, timeoutQuery); len(rows) != 0 || calls != definitionSnapshotFailures {
		t.Fatalf("rows = %d after %d timeout queries", len(rows), calls)
	}
	// Clean GNP NAKs mean the device answered and skipped an unsupported property;
	// scanning continues to later supported properties.
	calls = 0
	if rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, profile, definitionQueryForTest(definitionTestReplies, &calls)); len(rows) != 3 || calls != 5 {
		t.Fatalf("rows = %d, calls = %d; clean NAKs must not stop scanning remaining properties", len(rows), calls)
	}
	oldBudget := definitionSnapshotBudget
	definitionSnapshotBudget = 0
	t.Cleanup(func() { definitionSnapshotBudget = oldBudget })
	calls = 0
	if rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, profile, definitionQueryForTest(definitionTestReplies, &calls)); len(rows) != 0 || calls != 0 {
		t.Fatalf("rows = %d, calls = %d with no time budget", len(rows), calls)
	}
}

func TestDefinitionRowsRejectWrites(t *testing.T) {
	device := definitionHeadsetForTest(t)
	rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, definitionProfileForTest(definitionTestProperties), definitionQueryForTest(definitionTestReplies, nil))
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	row, ok := findDeviceSettingValue(rows, "current-language")
	if !ok {
		t.Fatal("current-language missing")
	}
	if _, _, err := applyDeviceSettingFromText(device, row, "1031"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("current-language write = %v, want a read-only refusal", err)
	}
	api := &editablePolicyAPI{values: rows, device: device}
	client := policyIPCClient(t, api)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var listed []ipc.SettingInfo
	if err := client.Call(ctx, "settings.list", map[string]string{"device": "headset"}, &listed); err != nil || len(listed) != 3 {
		t.Fatalf("list = %d rows, %v", len(listed), err)
	}
	var info ipc.SettingInfo
	err := client.Call(ctx, "settings.set", map[string]string{"device": "headset", "key": "current-language", "value": "1031"}, &info)
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("settings.set = %v, want a read-only refusal", err)
	}
}

func TestDefinitionKeysAndLabels(t *testing.T) {
	for name, want := range map[string]string{"ancAmbienceMode": "anc-ambience-mode", "24HourFormat": "24-hour-format", "ancHearThroughMixEnabled": "anc-hear-through-mix-enabled", "hidDevice": "hid-device", "ANCMode": "anc-mode", "leAudioCallProfile": "le-audio-call-profile"} {
		if got := definitionSettingKey(name); got != want {
			t.Fatalf("key(%s) = %s, want %s", name, got, want)
		}
	}
	for _, test := range []struct{ id, name, want string }{
		{"ANC_AMBIENCE_MODE", "ancAmbienceMode", "ANC ambience mode"},
		{"ANSWER_CALL_WHEN_UNDOCKING_THE_HEADSET", "acceptCallOnUndock", "Answer call when undocking the headset"},
		{"", "hidDevice", "HID device"},
		{"", "leAudioCallProfile", "LE audio call profile"},
	} {
		if got := definitionSettingLabel(modelcatalog.Property{SettingID: test.id}, test.name); got != test.want {
			t.Fatalf("label(%q, %s) = %q, want %q", test.id, test.name, got, test.want)
		}
	}
}

// Every definition that would collide with a hand-written row is skipped: a
// shared key, or a first query a hand-written row already sends. The list
// below is the current set, so a hand-written row that starts shadowing a
// definition, or a definition that could be unlocked with a catalog alias,
// shows up as a test change.
func TestDefinitionCollisionsWithHandWrittenRowsAreKnown(t *testing.T) {
	exactDongle := &jabra_DeviceInfo{isDongle: true, productID: 0x2e57, variantType: "04-10", firmwareVersion: "3.2.0", instance: "exact", serialNumber: "x"}
	exactProfile := &modelcatalog.Capabilities{PID: 0x2e57, Variant: "04-10", Firmware: "3.2.0", DeviceFirmware: "3.2.0", ExactFirmwareProfile: true}
	for _, test := range []struct {
		name         string
		device       *jabra_DeviceInfo
		scope        settingScope
		capabilities *modelcatalog.Capabilities
		expected     string
	}{
		{"headset", &jabra_DeviceInfo{productID: 0x24db}, settingScopeHeadset, nil, "ancModePcApp:13/87 controllerNameInConfigMode:13/5b intellitoneSoundLevel2:13/26 secondaryDeviceReversedStereoChannelsInConfigModeEnabled:13/82 sidetoneLevel:key spatialSoundForCallHeadTrackingEnabled:13/e4 spatialSoundForMediaHeadTrackingEnabled:13/e4 usbHeadsetRinger:13/13"},
		{"dongle without exact profile", &jabra_DeviceInfo{isDongle: true, productID: 0x2e51}, settingScopeDongle, nil, "usbHeadsetRinger:13/13"},
		{"dongle with exact profile", exactDongle, settingScopeDongle, exactProfile, "usbHeadsetRinger:13/13"},
	} {
		covered, keys, reads := definitionCoveredProperties(test.device, test.scope, test.capabilities), staticSettingKeys(test.scope), staticSettingReads(test.device, test.scope, test.capabilities)
		var collisions []string
		for _, name := range propdefs.Names() {
			property, _ := propdefs.Lookup(name)
			if covered[name] || propdefs.Sensitive(name) || property.Kind() == propdefs.KindOther || propdefs.Eligible(property) != nil {
				continue
			}
			if keys[definitionSettingKey(name)] {
				collisions = append(collisions, name+":key")
				continue
			}
			if first, ok := propdefs.FirstQuery(property); ok && reads[definitionReadKey{first.Address, first.Class, first.Op, string(first.Request)}] {
				collisions = append(collisions, fmt.Sprintf("%s:%02x/%02x", name, first.Class, first.Op))
			}
		}
		sort.Strings(collisions)
		if got := strings.Join(collisions, " "); got != test.expected {
			t.Fatalf("%s collisions = %q, want %q", test.name, got, test.expected)
		}
	}
}

func TestDefinitionRowsUnlockRingerAndSkipInactiveStaticReads(t *testing.T) {
	base := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x1142,
		variantType:         "01-48",
		firmwareVersion:     "5.20.1",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      1,
		gnpDestinationKnown: true,
		instance:            "engage75se",
		hidrawPath:          "simulated-base",
	}
	withDeviceState(t, devices{0: base}, 0, -1)
	profile := &modelcatalog.Capabilities{
		PID:            0x1142,
		Variant:        "01-48",
		Firmware:       "5.20.1",
		DeviceFirmware: "5.20.1",
		Properties: map[string]modelcatalog.Property{
			"ringerVolume":        {Name: "ringerVolume", SettingID: "RINGER_VOLUME", Kind: "Integer"},
			"ringtone":            {Name: "ringtone", SettingID: "RINGTONE", Kind: "Enum", PossibleValues: []string{"type0", "type1", "type2"}},
			"usbHeadsetRinger":    {Name: "usbHeadsetRinger", SettingID: "HEADSET_RINGER", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"audioTypeHardphone":  {Name: "audioTypeHardphone", SettingID: "AUDIO_BANDWIDTH", Kind: "Enum", PossibleValues: []string{"narrowband", "wideband"}},
			"audioTypeMobile":     {Name: "audioTypeMobile", SettingID: "AUDIO_BANDWIDTH", Kind: "Enum", PossibleValues: []string{"narrowband", "wideband"}},
			"audioTypeSoftphone":  {Name: "audioTypeSoftphone", SettingID: "AUDIO_BANDWIDTH", Kind: "Enum", PossibleValues: []string{"narrowband", "wideband"}},
			"audioTypeSoftphone2": {Name: "audioTypeSoftphone2", SettingID: "AUDIO_BANDWIDTH", Kind: "Enum", PossibleValues: []string{"narrowband", "wideband"}},
		},
	}
	replies := map[string][]byte{
		"13/03/00": {0x00, 0x02}, // ringerVolume = 2
		"13/3d/00": {0x00, 0x01}, // ringtone = type1
		"13/13/00": {0x00, 0x01}, // usbHeadsetRinger = true (not shadowed since catalog omits "ringer")
		"13/00/01": {0x01, 0x01}, // audioTypeHardphone = wideband
		"13/00/02": {0x02, 0x00}, // audioTypeMobile = narrowband
		"13/00/00": {0x00, 0x01}, // audioTypeSoftphone = wideband
		"13/00/04": {0x04, 0x00}, // audioTypeSoftphone2 = narrowband
	}
	rows := readDefinitionSettingsSnapshot(base, settingScopeHeadset, profile, definitionQueryForTest(replies, nil))
	labelsByKey := map[string]string{}
	for _, row := range rows {
		labelsByKey[row.key()] = row.label()
	}
	for _, key := range []string{"ringer-volume", "ringtone", "usb-headset-ringer"} {
		if _, ok := labelsByKey[key]; !ok {
			t.Fatalf("missing expected definition row %q in %v", key, labelsByKey)
		}
	}
	// Shared AUDIO_BANDWIDTH SettingID must fall back to distinct per-property labels.
	wantBandwidthLabels := map[string]string{
		"audio-type-hardphone":  "Audio type hardphone",
		"audio-type-mobile":     "Audio type mobile",
		"audio-type-softphone":  "Audio type softphone",
		"audio-type-softphone2": "Audio type softphone2",
	}
	for key, want := range wantBandwidthLabels {
		if got := labelsByKey[key]; got != want {
			t.Fatalf("label(%q) = %q, want %q", key, got, want)
		}
	}
	// Unique SettingID still uses the catalog SettingID.
	singleBandwidth := &modelcatalog.Capabilities{
		Properties: map[string]modelcatalog.Property{
			"audioTypeHardphone": {Name: "audioTypeHardphone", SettingID: "AUDIO_BANDWIDTH"},
		},
	}
	if got := definitionSettingLabelForCatalog(singleBandwidth, singleBandwidth.Properties["audioTypeHardphone"], "audioTypeHardphone"); got != "Audio bandwidth" {
		t.Fatalf("unique settingID label = %q, want Audio bandwidth", got)
	}
}

func TestStaticSettingKeysScopeSeparation(t *testing.T) {
	dongleKeys := staticSettingKeys(settingScopeDongle)
	for _, headsetOnly := range []string{"equalizer", "voice-language", "headset-name", "bluetooth-name", "speed-dial"} {
		if dongleKeys[headsetOnly] {
			t.Fatalf("dongle static keys unexpectedly contain headset key %q", headsetOnly)
		}
	}
	headsetKeys := staticSettingKeys(settingScopeHeadset)
	for _, want := range []string{"equalizer", "voice-language", "headset-name"} {
		if !headsetKeys[want] {
			t.Fatalf("headset static keys missing %q", want)
		}
	}
}

type fakeDefinitionIO struct {
	registers      map[string][]byte
	reads          []propdefs.Query
	writes         []propdefs.Command
	readErr        error
	writeErr       error
	verifyErr      error
	staleReadback  bool
	transformWrite func(addr, class, op byte, payload []byte) []byte
}

func newFakeDefinitionIO() *fakeDefinitionIO {
	return &fakeDefinitionIO{registers: map[string][]byte{}}
}

func fakeAddrKey(addr, class, op byte, req []byte) string {
	return fmt.Sprintf("%d:%02x/%02x/%x", addr, class, op, req)
}

func (f *fakeDefinitionIO) Query(class, op byte, request []byte) ([]byte, error) {
	return f.QueryAddress(0, class, op, request)
}

func (f *fakeDefinitionIO) QueryAddress(address, class, op byte, request []byte) ([]byte, error) {
	f.reads = append(f.reads, propdefs.Query{Address: address, Class: class, Op: op, Request: append([]byte(nil), request...)})
	if f.readErr != nil {
		return nil, f.readErr
	}
	if payload, ok := f.registers[fakeAddrKey(address, class, op, request)]; ok {
		return append([]byte(nil), payload...), nil
	}
	if payload, ok := f.registers[fakeAddrKey(address, class, op, nil)]; ok {
		return append([]byte(nil), payload...), nil
	}
	return nil, errors.New("GNP NAK: 0x01")
}

func (f *fakeDefinitionIO) WriteCommand(address, class, op byte, payload []byte) error {
	f.writes = append(f.writes, propdefs.Command{Address: address, Class: class, Op: op, Payload: append([]byte(nil), payload...)})
	if f.writeErr != nil {
		return f.writeErr
	}
	if !f.staleReadback {
		stored := append([]byte(nil), payload...)
		if f.transformWrite != nil {
			stored = f.transformWrite(address, class, op, payload)
		}
		f.registers[fakeAddrKey(address, class, op, nil)] = stored
		// Also update selector-keyed registers if a prefix selector was used (e.g. 13/be/04 or 13/00/01).
		for k := range f.registers {
			prefix := fmt.Sprintf("%d:%02x/%02x/", address, class, op)
			if strings.HasPrefix(k, prefix) && len(k) > len(prefix) {
				f.registers[k] = stored
			}
		}
	}
	return nil
}

func (f *fakeDefinitionIO) VerifyReadback() error {
	return f.verifyErr
}

func withFakeDefinitionWriteIO(t *testing.T, io *fakeDefinitionIO, gotFirmware *string, gotOverride *byte) {
	t.Helper()
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
	old := definitionWriteIO
	definitionWriteIO = func(_ *jabra_DeviceInfo, _ string, override byte, expectedFirmware string, action func(definitionIO) error) error {
		if gotFirmware != nil {
			*gotFirmware = expectedFirmware
		}
		if gotOverride != nil {
			*gotOverride = override
		}
		return action(io)
	}
	t.Cleanup(func() { definitionWriteIO = old })
}

func addressedQueryForTest(replies map[string][]byte, calls *int) definitionAddressQuery {
	return func(address, class, op byte, request []byte) ([]byte, error) {
		if calls != nil {
			*calls++
		}
		reply, ok := replies[fakeAddrKey(address, class, op, request)]
		if !ok {
			return nil, errors.New("GNP NAK: 0x01")
		}
		return reply, nil
	}
}

func TestDefinitionExactFirmwareEnablesSafeWritesAndNonExactStaysReadOnly(t *testing.T) {
	device := definitionHeadsetForTest(t)
	props := map[string]modelcatalog.Property{
		"earcupMicsEnabled":     {Name: "earcupMicsEnabled", SettingID: "EARCUP_MICROPHONE", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		"audioTypeHardphone":    {Name: "audioTypeHardphone", SettingID: "AUDIO_TYPE", Kind: "Enum", PossibleValues: []string{"narrowband", "wideband"}},
		"ancLevel":              {Name: "ancLevel", SettingID: "ANC_LEVEL", Kind: "Enum", PossibleValues: []string{"4", "1", "0", "3", "2"}},
		"ringerVolume":          {Name: "ringerVolume", SettingID: "RINGER_VOLUME", Kind: "Integer"},
		"roomCapacity":          {Name: "roomCapacity", SettingID: "ROOM_CAPACITY", Kind: "Enum", PossibleValues: []string{"10", "0", "5"}},
		"terminationSwitch":     {Name: "terminationSwitch", Kind: "Enum", PossibleValues: []string{"auto", "posA"}},
		"currentLanguage":       {Name: "currentLanguage", Kind: "Enum", PossibleValues: []string{"1033", "1031"}, SpecialHandling: "OnWriteFirmwareUpdateLanguage"},
		"hidDevice":             {Name: "hidDevice", Kind: "Enum", PossibleValues: []string{"disable", "enable"}},
		"autoMuteCallAudio":     {Name: "autoMuteCallAudio", Access: "ReadOnly", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		"audioAnnouncements":    {Name: "audioAnnouncements", Kind: "Enum", PossibleValues: []string{"tones", "notInPropdefs"}},
		"bluetoothLowEnergy":    {Name: "bluetoothLowEnergy", Kind: "Enum", PossibleValues: []string{"disableBtClassicAndBle", "enableBtClassicAndBle"}},
		"displayBacklightLevel": {Name: "displayBacklightLevel", SpecialHandling: "CustomFlow", Kind: "Integer"},
	}
	replies := map[string][]byte{
		"0:13/ac/":   {1},          // earcupMicsEnabled = true
		"0:13/00/01": {1, 1},       // audioTypeHardphone = wideband
		"0:13/be/03": {2},          // ancLevel = 2
		"0:13/03/00": {0, 2},       // ringerVolume = 2
		"0:13/c4/":   {5, 0},       // roomCapacity = 5
		"0:13/0c/":   {8},          // terminationSwitch = auto
		"0:13/08/":   {0x09, 0x04}, // currentLanguage = 1033
		"0:13/79/":   {1},          // hidDevice = enable
		"0:13/8f/00": {0, 1},       // autoMuteCallAudio = true
		"0:13/06/":   {0},          // audioAnnouncements = tones
		"0:13/cf/":   {1},          // bluetoothLowEnergy = enableBtClassicAndBle
		"0:13/0a/":   {5},          // displayBacklightLevel = 5
	}

	exactProfile := &modelcatalog.Capabilities{
		PID:                  0x24db,
		Variant:              "01-6D",
		Firmware:             "1.11.7",
		DeviceFirmware:       "1.11.7",
		ExactFirmwareProfile: true,
		Properties:           props,
	}
	rows := readDefinitionSettingsSnapshotWithAddress(device, settingScopeHeadset, exactProfile, addressedQueryForTest(replies, nil))
	byKey := map[string]deviceSettingValue{}
	for _, row := range rows {
		byKey[row.key()] = row
	}

	// Safe write-eligible properties on exact firmware MUST be editable.
	for _, key := range []string{"earcup-mics-enabled", "audio-type-hardphone", "anc-level", "ringer-volume", "room-capacity"} {
		row, ok := byKey[key]
		if !ok {
			t.Fatalf("missing row %q", key)
		}
		if !row.editable() {
			t.Fatalf("%s unexpectedly read-only (reason=%q)", key, row.support().Reason)
		}
		support := row.support()
		if support == nil || support.State != "available" || !strings.Contains(strings.Join(support.Sources, ","), "exact-firmware-profile") {
			t.Fatalf("%s support = %+v", key, support)
		}
	}
	// Discrete integer catalog PossibleValues are sorted ascending as Choice rows.
	ancChoice := byKey["anc-level"].Choice
	if ancChoice == nil || ancChoice.ChoiceIndex != 2 || ancChoice.Definition.Choices[0].Name != "0" || ancChoice.Definition.Choices[4].Name != "4" {
		t.Fatalf("anc-level choice = %+v", ancChoice)
	}
	roomChoice := byKey["room-capacity"].Choice
	if roomChoice == nil || roomChoice.ChoiceIndex != 1 || roomChoice.Definition.Choices[0].Name != "0" || roomChoice.Definition.Choices[2].Name != "10" {
		t.Fatalf("room-capacity choice = %+v", roomChoice)
	}
	// Range integer without catalog PossibleValues stays numeric Text with bounds.
	ringerText := byKey["ringer-volume"].Text
	if ringerText == nil || !ringerText.Definition.Numeric || !ringerText.Definition.HasBounds || ringerText.Definition.Min != 0 || ringerText.Definition.Max != 3 || ringerText.Definition.MaxBytes < 1 {
		t.Fatalf("ringer-volume text = %+v", ringerText)
	}

	// Config-mode and previously-gated safe properties are now editable too.
	for _, key := range []string{"termination-switch", "bluetooth-low-energy"} {
		row, ok := byKey[key]
		if !ok {
			t.Fatalf("missing row %q", key)
		}
		if !row.editable() {
			t.Fatalf("%s unexpectedly read-only (reason=%q)", key, row.support().Reason)
		}
	}

	// Denied, ReadOnly, SpecialHandling, and invalid-enum rows MUST remain read-only.
	readOnlyKeys := map[string]bool{
		"current-language":        true,
		"hid-device":              true,
		"auto-mute-call-audio":    true,
		"audio-announcements":     true,
		"display-backlight-level": true,
	}
	for key := range readOnlyKeys {
		row, ok := byKey[key]
		if !ok {
			t.Fatalf("missing read-only row %q", key)
		}
		if row.editable() {
			t.Fatalf("%s unexpectedly editable!", key)
		}
	}

	// Non-exact firmware profiles and unread DeviceFirmware still allow dynamic writes
	// with live read-before-write and readback verification, while keeping denied/ReadOnly
	// rows read-only.
	for _, variant := range []struct {
		name  string
		alter func(*modelcatalog.Capabilities)
	}{
		{"non-exact", func(c *modelcatalog.Capabilities) { c.ExactFirmwareProfile = false }},
		{"unread-firmware", func(c *modelcatalog.Capabilities) { c.DeviceFirmware = "" }},
	} {
		candidate := *exactProfile
		variant.alter(&candidate)
		gotRows := readDefinitionSettingsSnapshotWithAddress(device, settingScopeHeadset, &candidate, addressedQueryForTest(replies, nil))
		if len(gotRows) != len(rows) {
			t.Fatalf("%s rows = %d, want %d", variant.name, len(gotRows), len(rows))
		}
		for _, row := range gotRows {
			wantEditable := !readOnlyKeys[row.key()]
			if row.editable() != wantEditable {
				t.Fatalf("%s %s editable=%v, want %v (support=%+v)", variant.name, row.key(), row.editable(), wantEditable, row.support())
			}
		}
	}
}

func TestDefinitionDongleWritePolicyGating(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	props := map[string]modelcatalog.Property{
		"earcupMicsEnabled": {Name: "earcupMicsEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		"hdrEnabled":        {Name: "hdrEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}}, // addr 2 class 0x26 - must be skipped on dongles
	}
	replies := map[string][]byte{
		"0:13/ac/": {1},
		"2:26/0a/": {1},
	}

	// All dongles (Link 370, Link 380c, Link 390) exclude camera class-0x26/addr-2
	// properties and allow live-verified writes on safe dongle properties.
	for _, pid := range []uint16{0x245e, 0x2e56, 0x24c9, 0x2e51, 0x2e57} {
		dongle := &jabra_DeviceInfo{deviceID: 1, isDongle: true, productID: pid, variantType: "04-10", firmwareVersion: "3.2.0", instance: "dongle", serialNumber: "S1"}
		profile := &modelcatalog.Capabilities{PID: pid, Variant: "04-10", Firmware: "3.2.0", DeviceFirmware: "3.2.0", ExactFirmwareProfile: true, Properties: props}
		rows := readDefinitionSettingsSnapshotWithAddress(dongle, settingScopeDongle, profile, addressedQueryForTest(replies, nil))
		if len(rows) != 1 || rows[0].key() != "earcup-mics-enabled" {
			t.Fatalf("pid 0x%04x rows = %d (must exclude camera addr-2/0x26)", pid, len(rows))
		}
		if !rows[0].editable() {
			t.Fatalf("pid 0x%04x row editable=%v reason=%q, want editable", pid, rows[0].editable(), rows[0].support().Reason)
		}
		sim := newFakeDefinitionIO()
		sim.registers["0:13/ac/"] = []byte{1}
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if val, changed, err := applyDeviceSettingFromText(dongle, rows[0], "off"); err != nil || !changed || val != "off" {
			t.Fatalf("pid 0x%04x dongle write = (%q, %v, %v)", pid, val, changed, err)
		}
		if len(sim.writes) != 1 || sim.writes[0].Class != 0x13 || sim.writes[0].Op != 0xac || !bytes.Equal(sim.writes[0].Payload, []byte{0}) {
			t.Fatalf("pid 0x%04x dongle writes = %+v", pid, sim.writes)
		}
	}
}

func TestDefinitionCameraClass26AndAddress2ReadWrite(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	cam := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x3012,
		deviceName:          "Jabra PanaCast 50",
		variantType:         "08-10",
		firmwareVersion:     "9.3.6",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      1,
		gnpDestinationKnown: true,
		instance:            "panacast50",
	}
	withDeviceState(t, devices{0: cam}, 0, -1)
	profile := &modelcatalog.Capabilities{
		ProductName:          "Jabra PanaCast 50",
		DeviceType:           "Video",
		PID:                  0x3012,
		Variant:              "08-10",
		Firmware:             "9.3.6",
		DeviceFirmware:       "9.3.6",
		ExactFirmwareProfile: true,
		Properties: map[string]modelcatalog.Property{
			"hdrEnabled":              {Name: "hdrEnabled", SettingID: "HDR", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"runtimeZoomMode2":        {Name: "runtimeZoomMode2", SettingID: "RUNTIME_ZOOM_MODE", Kind: "Enum", PossibleValues: []string{"fullScreen", "intelligentZoom", "activeSpeaker"}},
			"whiteboardZoomEnabled":   {Name: "whiteboardZoomEnabled", SettingID: "WHITEBOARD_ZOOM", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"autoWhiteBalanceEnabled": {Name: "autoWhiteBalanceEnabled", SettingID: "AUTO_WHITE_BALANCE", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"roomCapacity":            {Name: "roomCapacity", SettingID: "ROOM_CAPACITY_LIMIT", Kind: "Enum", PossibleValues: []string{"0", "5", "10", "20"}},
			"auxOutEnabled":           {Name: "auxOutEnabled", SettingID: "AUX_OUT", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"cameraStatus":            {Name: "cameraStatus", SettingID: "CAMERA_STREAMING_STATUS", Kind: "Enum", PossibleValues: []string{"off", "videoStreaming"}},
			"roomBoundariesDepth":     {Name: "roomBoundariesDepth", SettingID: "ROOM_DEPTH", Kind: "Number"},
			"bluetoothLowEnergy":      {Name: "bluetoothLowEnergy", Kind: "Enum", PossibleValues: []string{"disableBtClassicAndBle", "enableBtClassicAndBle"}},
		},
	}
	replies := map[string][]byte{
		"2:26/0a/": {0},                      // hdrEnabled = false
		"2:26/0b/": {0},                      // runtimeZoomMode2 = fullScreen
		"2:26/18/": {0},                      // whiteboardZoomEnabled = false
		"2:26/16/": {0x94, 0x11, 0x00},       // autoWhiteBalanceEnabled = false (temp=4500)
		"0:13/c4/": {5, 0},                   // roomCapacity = 5
		"0:13/f7/": {1},                      // auxOutEnabled = true
		"0:26/1d/": {1},                      // cameraStatus = videoStreaming
		"2:13/e6/": {0x58, 0x02, 0x2c, 0x01}, // roomBoundariesDepth = 300
		"0:13/cf/": {1},                      // bluetoothLowEnergy = enableBtClassicAndBle
	}
	rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, profile, addressedQueryForTest(replies, nil))
	byKey := map[string]deviceSettingValue{}
	for _, row := range rows {
		byKey[row.key()] = row
	}
	if len(byKey) != 9 {
		t.Fatalf("camera rows = %d, want 9: %v", len(byKey), byKey)
	}
	for _, key := range []string{"hdr-enabled", "runtime-zoom-mode2", "whiteboard-zoom-enabled", "auto-white-balance-enabled", "room-capacity", "aux-out-enabled", "room-boundaries-depth", "bluetooth-low-energy"} {
		if !byKey[key].editable() {
			t.Fatalf("camera %s unexpectedly read-only: %+v", key, byKey[key].support())
		}
	}
	if byKey["camera-status"].editable() {
		t.Fatal("camera-status (no write ops) unexpectedly editable")
	}

	// Write HDR (addr 2, class 0x26/0x0a), runtimeZoomMode2 (addr 2, 0x26/0x0b), and RMW autoWhiteBalanceEnabled (addr 2, 0x26/0x16).
	sim := newFakeDefinitionIO()
	for k, v := range replies {
		sim.registers[k] = append([]byte(nil), v...)
	}
	var gotFW string
	var gotOverride byte
	withFakeDefinitionWriteIO(t, sim, &gotFW, &gotOverride)

	if _, changed, err := applyDeviceSettingFromText(cam, byKey["hdr-enabled"], "on"); err != nil || !changed {
		t.Fatalf("hdr-enabled write = (%v, %v)", changed, err)
	}
	if gotFW != "9.3.6" || gotOverride != 2 {
		t.Fatalf("hdr-enabled transport args fw=%q override=%d, want 9.3.6 / 2", gotFW, gotOverride)
	}
	if _, changed, err := applyDeviceSettingFromText(cam, byKey["runtime-zoom-mode2"], "intelligentZoom"); err != nil || !changed {
		t.Fatalf("runtime-zoom-mode2 write = (%v, %v)", changed, err)
	}
	if _, changed, err := applyDeviceSettingFromText(cam, byKey["auto-white-balance-enabled"], "on"); err != nil || !changed {
		t.Fatalf("auto-white-balance-enabled RMW write = (%v, %v)", changed, err)
	}
	if _, changed, err := applyDeviceSettingFromText(cam, byKey["room-capacity"], "10"); err != nil || !changed {
		t.Fatalf("room-capacity write = (%v, %v)", changed, err)
	}

	wantWrites := []propdefs.Command{
		{Address: 2, Class: 0x26, Op: 0x0a, Payload: []byte{1}},
		{Address: 2, Class: 0x26, Op: 0x0b, Payload: []byte{1}},
		{Address: 2, Class: 0x26, Op: 0x16, Payload: []byte{0x94, 0x11, 0x01}}, // preserved temperature bytes 94 11!
		{Address: 0, Class: 0x13, Op: 0xc4, Payload: []byte{10, 0}},
	}
	if !reflect.DeepEqual(sim.writes, wantWrites) {
		t.Fatalf("camera writes =\n  %#v\nwant\n  %#v", sim.writes, wantWrites)
	}
}

func TestDefinitionEmptyCatalogVideoReadOnlyProbe(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")
	cam := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x3020,
		deviceName:          "Jabra PanaCast 20",
		variantType:         "12-01",
		firmwareVersion:     "4.2.9",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      1,
		gnpDestinationKnown: true,
		instance:            "panacast20",
	}
	emptyVideo := &modelcatalog.Capabilities{
		ProductName:          "Jabra PanaCast 20",
		DeviceType:           "Video",
		PID:                  0x3020,
		Variant:              "12-01",
		Firmware:             "4.2.9",
		DeviceFirmware:       "4.2.9",
		ExactFirmwareProfile: true,
		Properties:           map[string]modelcatalog.Property{},
	}
	replies := map[string][]byte{
		"0:26/0b/": {1}, // runtimeZoomMode = intelligentZoom
		"2:26/0a/": {1}, // hdrEnabled = true
	}
	// Clean GNP NAKs on unsupported probes do not trip the transport failure breaker.
	nakQuery := func(address, class, op byte, request []byte) ([]byte, error) {
		key := fmt.Sprintf("%d:%02x/%02x/%x", address, class, op, request)
		if payload, ok := replies[key]; ok {
			return append([]byte(nil), payload...), nil
		}
		return nil, errors.New("GNP NAK: 0x01")
	}
	rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, emptyVideo, nakQuery)
	if len(rows) != 2 {
		t.Fatalf("probed video rows = %d, want 2", len(rows))
	}
	for _, row := range rows {
		if !row.editable() {
			t.Fatalf("probed row %s should be editable: %+v", row.key(), row.support())
		}
		support := row.support()
		sources := strings.Join(support.Sources, ",")
		if strings.Contains(sources, "model-catalog") || strings.Contains(sources, "exact-firmware-profile") {
			t.Fatalf("probed row %s unexpectedly claims catalog sources: %s", row.key(), sources)
		}
	}

	// Verify turning Intelligent Zoom off on PanaCast 20 works end-to-end.
	sim := newFakeDefinitionIO()
	sim.registers["0:26/0b/"] = []byte{1}
	withFakeDefinitionWriteIO(t, sim, nil, nil)
	if val, changed, err := applyDeviceSettingFromText(cam, rows[0], "fullScreen"); err != nil || !changed || val != "fullScreen" {
		t.Fatalf("PanaCast 20 runtimeZoomMode write = (%q, %v, %v)", val, changed, err)
	}

	// Transport/timeout failure breaker still stops probing after 3 consecutive non-NAK errors.
	calls := 0
	timeoutQuery := func(address, class, op byte, request []byte) ([]byte, error) {
		calls++
		return nil, errors.New("GNP query timed out")
	}
	if got := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, emptyVideo, timeoutQuery); len(got) != 0 || calls != definitionSnapshotFailures {
		t.Fatalf("empty video transport-error probe: rows=%d calls=%d, want 0 rows and %d calls", len(got), calls, definitionSnapshotFailures)
	}

	// Non-Video device with empty catalog MUST NOT run camera probe.
	headset := &jabra_DeviceInfo{deviceID: 1, productID: 0x24db, deviceConnection: deviceConnectionType_USB}
	emptyHeadset := &modelcatalog.Capabilities{DeviceType: "OverTheEar", Properties: map[string]modelcatalog.Property{}}
	calls = 0
	if got := readDefinitionSettingsSnapshotWithAddress(headset, settingScopeHeadset, emptyHeadset, addressedQueryForTest(replies, &calls)); len(got) != 0 || calls != 0 {
		t.Fatalf("empty non-video device ran probe: rows=%d calls=%d", len(got), calls)
	}

	// Real PanaCast 20 behavior (Discussion #69): default address 0 answers while
	// sub-address 2 times out. All default-address controls must still be
	// discovered, and dead sub-address 2 must stop after a single timeout.
	p20Replies := map[string][]byte{
		"0:26/0b/": {1}, // runtimeZoomMode = intelligentZoom
		"0:13/a6/": {1}, // zoomModeInConfigMode = intelligentZoom
		"0:13/ca/": {0}, // fieldOfViewInConfigMode = _90deg
		"0:13/9e/": {0}, // powerFrequencyInConfigMode = automatic
		"0:13/dc/": {0}, // backgroundEffects = off
		"0:13/df/": {1}, // allow4KEnabled = true
		"0:26/1d/": {0}, // cameraStatus = off
		"0:26/1e/": {2, 0},
	}
	addr2Calls := 0
	p20Query := func(address, class, op byte, request []byte) ([]byte, error) {
		if address == 2 {
			addr2Calls++
			return nil, errors.New("GNP query timed out")
		}
		key := fmt.Sprintf("%d:%02x/%02x/%x", address, class, op, request)
		if payload, ok := p20Replies[key]; ok {
			return append([]byte(nil), payload...), nil
		}
		return nil, errors.New("GNP NAK: 0x01")
	}
	p20Rows := readDefinitionSettingsSnapshotWithAddress(cam, settingScopeHeadset, emptyVideo, p20Query)
	if len(p20Rows) != len(p20Replies) {
		t.Fatalf("PanaCast 20 default-address rows = %d, want %d", len(p20Rows), len(p20Replies))
	}
	if addr2Calls != 1 {
		t.Fatalf("dead sub-address 2 probe calls = %d, want 1", addr2Calls)
	}
}

func TestDefinitionMultiDeviceControllerAndSecondaryAddresses(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "off")

	// Engage 50 II controller scope: only address-3 definitions belong to settingScopeController,
	// never address-0 headset definitions; hand-written address-3 properties remain covered.
	engage50 := &jabra_DeviceInfo{
		deviceID:         0,
		productID:        0x4051,
		deviceConnection: deviceConnectionType_USB,
		controlParts: []controlPart{
			{Role: "headset", Address: 1, Ready: true},
			{Role: "controller", Address: 3, Ready: true},
		},
	}
	controllerCaps := &modelcatalog.Capabilities{
		PID:                  0x4051,
		Firmware:             "2.0.0",
		DeviceFirmware:       "2.0.0",
		ExactFirmwareProfile: true,
		Properties: map[string]modelcatalog.Property{
			"earcupMicsEnabled":      {Name: "earcupMicsEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"controllerRingerVolume": {Name: "controllerRingerVolume", Kind: "Integer"},                                     // covered by static row
			"smartRingerEnabled":     {Name: "smartRingerEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}}, // covered by static row
		},
	}
	if got := definitionCandidatesAll(engage50, settingScopeController, controllerCaps); len(got) != 0 {
		t.Fatalf("controller scope produced %d candidates (want 0 since earcupMicsEnabled is addr 0 and controller static rows are covered)", len(got))
	}
	// Verify scope-allowance helper directly allows addr 3 and blocks addr 0/1/2/4 in controller scope.
	if !definitionCandidateAllowedForScope(engage50, settingScopeController, propdefs.Query{Address: 3, Class: 0x13, Op: 0x99}) {
		t.Fatal("controller scope rejected address 3")
	}
	for _, addr := range []byte{0, 1, 2, 4} {
		if definitionCandidateAllowedForScope(engage50, settingScopeController, propdefs.Query{Address: addr, Class: 0x13, Op: 0x99}) {
			t.Fatalf("controller scope allowed non-controller address %d", addr)
		}
	}

	// Engage 75 SE direct USB base: reads AND writes address-4 secondary/docked headset dynamic property!
	base := &jabra_DeviceInfo{
		deviceID:            0,
		productID:           0x1142,
		variantType:         "01-48",
		firmwareVersion:     "5.20.1",
		deviceConnection:    deviceConnectionType_USB,
		gnpDestination:      1,
		gnpDestinationKnown: true,
		instance:            "engage75se",
	}
	baseProfile := &modelcatalog.Capabilities{
		PID:                  0x1142,
		Variant:              "01-48",
		Firmware:             "5.20.1",
		DeviceFirmware:       "5.20.1",
		ExactFirmwareProfile: true,
		Properties: map[string]modelcatalog.Property{
			"secondaryDeviceVoicePrompts": {Name: "secondaryDeviceVoicePrompts", Kind: "Enum", PossibleValues: []string{"tones", "voice", "off"}},
		},
	}
	rows := readDefinitionSettingsSnapshotWithAddress(base, settingScopeHeadset, baseProfile, addressedQueryForTest(map[string][]byte{
		"4:13/3a/": {1}, // voice
	}, nil))
	if len(rows) != 1 || rows[0].key() != "secondary-device-voice-prompts" || !rows[0].editable() || rows[0].Choice.Definition.Destination != 4 {
		t.Fatalf("Engage 75 SE addr-4 row = %+v", rows)
	}
	sim := newFakeDefinitionIO()
	sim.registers["4:13/3a/"] = []byte{1}
	withFakeDefinitionWriteIO(t, sim, nil, nil)
	if val, changed, err := applyDeviceSettingFromText(base, rows[0], "tones"); err != nil || !changed || val != "tones" {
		t.Fatalf("addr-4 write = (%q, %v, %v)", val, changed, err)
	}
	if len(sim.writes) != 1 || sim.writes[0].Address != 4 || sim.writes[0].Class != 0x13 || sim.writes[0].Op != 0x3a || !bytes.Equal(sim.writes[0].Payload, []byte{0}) {
		t.Fatalf("addr-4 writes = %+v", sim.writes)
	}

	// Wireless BT child headset behind a dongle MUST reject explicit address overrides so it never targets the parent dongle.
	btChild := definitionHeadsetForTest(t)
	for _, addr := range []byte{1, 2, 3, 4} {
		if definitionCandidateAllowedForScope(btChild, settingScopeHeadset, propdefs.Query{Address: addr, Class: 0x13, Op: 0x3a}) {
			t.Fatalf("BT child headset allowed explicit address override %d", addr)
		}
	}
}

func TestDefinitionWriteReadbackEvidenceNAKAndMismatch(t *testing.T) {
	t.Setenv("JABRIDGE_HISTORY", "")
	t.Setenv("STATE_DIRECTORY", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	history.Configure("test-propdefs")
	device := definitionHeadsetForTest(t)
	profile := &modelcatalog.Capabilities{
		PID:                  0x24db,
		Variant:              "01-6D",
		Firmware:             "1.11.7",
		DeviceFirmware:       "1.11.7",
		ExactFirmwareProfile: true,
		Properties: map[string]modelcatalog.Property{
			"earcupMicsEnabled":        {Name: "earcupMicsEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"ancHearThroughMixEnabled": {Name: "ancHearThroughMixEnabled", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"ringerVolume":             {Name: "ringerVolume", Kind: "Integer"},
		},
	}
	rows := readDefinitionSettingsSnapshotWithAddress(device, settingScopeHeadset, profile, addressedQueryForTest(map[string][]byte{
		"0:13/ac/":   {1},
		"0:13/be/04": {0xa0}, // upper bits 0xa0, bit 0 = 0 (false)
		"0:13/03/00": {0, 1},
	}, nil))
	byKey := map[string]deviceSettingValue{}
	for _, r := range rows {
		byKey[r.key()] = r
	}

	t.Run("RMW write preserves other bits and records PASS evidence", func(t *testing.T) {
		sim := newFakeDefinitionIO()
		sim.registers["0:13/be/04"] = []byte{0xa0}
		sim.transformWrite = func(_, _, _ byte, payload []byte) []byte {
			// Device writes [selector=4, bitfield], readback returns [bitfield].
			return []byte{payload[1]}
		}
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if val, changed, err := applyDeviceSettingFromText(device, byKey["anc-hear-through-mix-enabled"], "on"); err != nil || !changed || val != "on" {
			t.Fatalf("RMW write = (%q, %v, %v)", val, changed, err)
		}
		if len(sim.writes) != 1 || !bytes.Equal(sim.writes[0].Payload, []byte{4, 0xa1}) {
			t.Fatalf("RMW payload = %+v, want 04a1", sim.writes)
		}
		dir, err := history.Directory()
		if err != nil {
			t.Fatal(err)
		}
		events, _, err := (&history.Recorder{Dir: dir}).Read(50)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		writeSettingEvidenceSummary(&buf, events)
		summary := buf.String()
		if !strings.Contains(summary, "setting anc-hear-through-mix-enabled: device ACK=PASS; matching readback=PASS") {
			t.Fatalf("evidence summary missing PASS:\n%s", summary)
		}
	})

	t.Run("no-op sends zero writes and acquires no lease", func(t *testing.T) {
		sim := newFakeDefinitionIO()
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if val, changed, err := applyDeviceSettingFromText(device, byKey["earcup-mics-enabled"], "on"); err != nil || changed || val != "on" {
			t.Fatalf("no-op = (%q, %v, %v)", val, changed, err)
		}
		if len(sim.reads) != 0 || len(sim.writes) != 0 {
			t.Fatalf("no-op sent reads=%d writes=%d", len(sim.reads), len(sim.writes))
		}
	})

	t.Run("writeNextDeviceSetting toggles dynamic bool", func(t *testing.T) {
		sim := newFakeDefinitionIO()
		sim.registers["0:13/ac/"] = []byte{1}
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if err := writeNextDeviceSetting(device, byKey["earcup-mics-enabled"]); err != nil {
			t.Fatalf("writeNextDeviceSetting = %v", err)
		}
		if len(sim.writes) != 1 || !bytes.Equal(sim.writes[0].Payload, []byte{0}) {
			t.Fatalf("toggle writes = %+v", sim.writes)
		}
	})

	t.Run("numeric Text row writes integer and rejects out-of-range", func(t *testing.T) {
		sim := newFakeDefinitionIO()
		sim.registers["0:13/03/00"] = []byte{0, 1}
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if _, _, err := applyDeviceSettingFromText(device, byKey["ringer-volume"], "9"); err == nil || len(sim.writes) != 0 {
			t.Fatalf("out-of-range integer write = %v, writes=%d", err, len(sim.writes))
		}
		if val, changed, err := applyDeviceSettingFromText(device, byKey["ringer-volume"], "3"); err != nil || !changed || val != "3" {
			t.Fatalf("integer write = (%q, %v, %v)", val, changed, err)
		}
		if len(sim.writes) != 1 || !bytes.Equal(sim.writes[0].Payload, []byte{0, 3}) {
			t.Fatalf("integer writes = %+v", sim.writes)
		}
	})

	t.Run("NAK on write fails and records ACK error", func(t *testing.T) {
		sim := newFakeDefinitionIO()
		sim.registers["0:13/ac/"] = []byte{1}
		sim.writeErr = errors.New("GNP NAK: 0x05")
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if _, _, err := applyDeviceSettingFromText(device, byKey["earcup-mics-enabled"], "off"); err == nil || !strings.Contains(err.Error(), "GNP NAK") {
			t.Fatalf("NAK write = %v", err)
		}
	})

	t.Run("readback mismatch fails cleanly", func(t *testing.T) {
		sim := newFakeDefinitionIO()
		sim.registers["0:13/ac/"] = []byte{1}
		sim.staleReadback = true
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if _, _, err := applyDeviceSettingFromText(device, byKey["earcup-mics-enabled"], "off"); err == nil || !strings.Contains(err.Error(), "wrote false but read true") {
			t.Fatalf("mismatch write = %v", err)
		}
	})

	t.Run("pre-write read failure aborts before sending write", func(t *testing.T) {
		sim := newFakeDefinitionIO()
		sim.readErr = errors.New("GNP NAK: 0x01")
		withFakeDefinitionWriteIO(t, sim, nil, nil)
		if _, _, err := applyDeviceSettingFromText(device, byKey["earcup-mics-enabled"], "off"); err == nil || len(sim.writes) != 0 {
			t.Fatalf("pre-read fail = %v, writes=%d", err, len(sim.writes))
		}
	})

	t.Run("forged editable denied property or mismatched address is rejected before transport", func(t *testing.T) {
		called := false
		old := definitionWriteIO
		definitionWriteIO = func(*jabra_DeviceInfo, string, byte, string, func(definitionIO) error) error {
			called = true
			return nil
		}
		t.Cleanup(func() { definitionWriteIO = old })

		forgedDenied := deviceSettingValue{Text: &textSettingValue{
			Provenance: settingProvenance{Sources: settingSourceDefinition | settingSourceDeviceRead},
			Value:      "1033",
			Editable:   true,
			Definition: textSettingDefinition{
				Key: "current-language", Scope: settingScopeHeadset,
				CatalogProperties: []string{"currentLanguage"}, Writable: true, Numeric: true, ExpectedFirmware: "1.11.7",
			},
		}}
		if _, _, err := applyDeviceSettingFromText(device, forgedDenied, "1031"); !errors.Is(err, ErrNotSupported) || called {
			t.Fatalf("forged denied = %v, called=%v", err, called)
		}

		forgedBadDest := byKey["earcup-mics-enabled"]
		forgedBadDest.Boolean.Definition.Destination = 3
		if _, _, err := applyDeviceSettingFromText(device, forgedBadDest, "off"); !errors.Is(err, ErrNotSupported) || called {
			t.Fatalf("forged bad destination = %v, called=%v", err, called)
		}
	})
}

func TestSettingsCLIPrintsNumericDefinitionRowsCleanly(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "settings-numeric-output")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	oldOutput := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = oldOutput }()

	values := []deviceSettingValue{
		{Text: &textSettingValue{
			Definition: textSettingDefinition{Key: "ringer-volume", Numeric: true, HasBounds: true, Min: 0, Max: 3, Writable: true},
			Value:      "2",
			Editable:   true,
		}},
		{Text: &textSettingValue{
			Definition: textSettingDefinition{Key: "current-language", Numeric: true},
			Value:      "1033",
			Editable:   false,
		}},
		{Text: &textSettingValue{
			Definition: textSettingDefinition{Key: "name", Help: "Name shown to other devices."},
			Value:      "My Name",
		}},
	}
	printSettingValues("headset", &jabra_DeviceInfo{}, values)
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"  headset.ringer-volume = 2  (editable; integer 0..3)\n",
		"  headset.current-language = 1033  (read only; integer)\n",
		"  headset.name = \"My Name\"  (read only; set a quoted name with the command below)\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}
