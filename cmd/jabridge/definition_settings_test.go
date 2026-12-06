package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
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
		if row.editable() {
			t.Fatalf("%s is editable", row.key())
		}
		support := row.support()
		if support == nil || support.State != "read-only" || !strings.Contains(strings.Join(support.Sources, ","), "property-definition") || !strings.Contains(strings.Join(support.Sources, ","), "model-catalog") || !strings.Contains(strings.Join(support.Sources, ","), "device-read") {
			t.Fatalf("%s support = %+v", row.key(), support)
		}
		if strings.Contains(strings.Join(support.Sources, ","), "exact-firmware-profile") {
			t.Fatalf("%s claims an exact profile", row.key())
		}
		if support.Reason != definitionReadOnlyReason || !strings.Contains(row.help(), definitionReadOnlyReason) {
			t.Fatalf("%s reason = %q help = %q", row.key(), support.Reason, row.help())
		}
	}
	text, boolean, choice := rows[0], rows[1], rows[2]
	if text.Text == nil || text.Text.Value != "1033" || text.label() != "Device language" || text.Text.Definition.Writable {
		t.Fatalf("integer row = %+v", text.Text)
	}
	if boolean.Boolean == nil || !boolean.Boolean.Value || boolean.label() != "Earcup microphone" || boolean.Boolean.Definition.Writable || boolean.valueName() != "On" {
		t.Fatalf("boolean row = %+v", boolean.Boolean)
	}
	if choice.Choice == nil || choice.valueName() != "enable" || choice.Choice.Raw != 1 || choice.Choice.ChoiceIndex != 1 || choice.label() != "HID device" || choice.Choice.Definition.Writable {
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
		row  deviceSettingValue
		kind string
	}{{text, "text"}, {boolean, "boolean"}, {choice, "choice"}} {
		info := ipcSettingInfo("headset", test.row)
		if info.Kind != test.kind || info.Editable || info.Support == nil || info.Support.State != "read-only" || info.MayRestart {
			t.Fatalf("ipc %s = %+v", test.kind, info)
		}
	}
	dongle := &jabra_DeviceInfo{isDongle: true, productID: 0x2e51}
	if !definitionCoveredProperties(dongle, settingScopeDongle, nil)["autoPairingEnabled"] || !definitionCoveredProperties(device, settingScopeHeadset, profile)["equalizerConfig"] {
		t.Fatal("hand-written coverage is incomplete")
	}
	if definitionCoveredProperties(dongle, settingScopeDongle, nil)["radioPower"] {
		t.Fatal("an exact-profile-only row hides the definition on a dongle without that profile")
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
	calls := 0
	if rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, profile, definitionQueryForTest(nil, &calls)); len(rows) != 0 || calls != definitionSnapshotFailures {
		t.Fatalf("rows = %d after %d failing queries", len(rows), calls)
	}
	calls = 0
	if rows := readDefinitionSettingsSnapshot(device, settingScopeHeadset, profile, definitionQueryForTest(definitionTestReplies, &calls)); len(rows) != 3 || calls != 5 {
		t.Fatalf("rows = %d, calls = %d; failures must not stop the listing when reads succeed in between", len(rows), calls)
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
	for _, test := range []struct{ key, value string }{{"current-language", "1031"}, {"earcup-mics-enabled", "Off"}, {"hid-device", "disable"}} {
		row, ok := findDeviceSettingValue(rows, test.key)
		if !ok {
			t.Fatalf("%s missing", test.key)
		}
		if _, _, err := applyDeviceSettingFromText(device, row, test.value); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("%s write = %v, want a read-only refusal", test.key, err)
		}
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
	err := client.Call(ctx, "settings.set", map[string]string{"device": "headset", "key": "earcup-mics-enabled", "value": "Off"}, &info)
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
		{"headset", &jabra_DeviceInfo{productID: 0x24db}, settingScopeHeadset, nil, "ancModePcApp:13/87 intellitoneSoundLevel2:13/26 sidetoneLevel:key spatialSoundForCallHeadTrackingEnabled:13/e4 spatialSoundForMediaHeadTrackingEnabled:13/e4 usbHeadsetRinger:13/13"},
		{"dongle without exact profile", &jabra_DeviceInfo{isDongle: true, productID: 0x2e51}, settingScopeDongle, nil, ""},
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
			if first, ok := propdefs.FirstQuery(property); ok && reads[definitionReadKey{first.Class, first.Op, string(first.Request)}] {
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
