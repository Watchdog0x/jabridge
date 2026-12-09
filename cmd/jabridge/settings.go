package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	firmwaretool "github.com/Watchdog0x/jabridge/internal/firmware"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
)

type settingScope int

const (
	settingScopeDongle settingScope = iota
	settingScopeHeadset
	settingScopeController
)

type boolSettingDefinition struct {
	Key                   string
	Label                 string
	Help                  string
	Scope                 settingScope
	Class                 byte
	Op                    byte
	Destination           byte
	Request               []byte
	ResponseIndex         int
	WritePrefix           []byte
	Invert                bool
	Writable              bool
	NeedsConfigMode       bool
	Link390Config         bool
	ValidatedLink380      bool
	ValidatedLink390      bool
	CatalogProperties     []string
	HasRawValues          bool
	FalseRaw              byte
	TrueRaw               byte
	TrueUnlessFalse       bool
	RequireExactProfile   bool
	ExpectedFirmware      string
	RequireBooleanChoices bool
	BitMask               byte
	PreservePayload       bool
	ProbeWithoutCatalog   bool
	ResponseBytes         int
}

type boolSettingValue struct {
	Catalog    settingCatalogMetadata
	Provenance settingProvenance
	Definition boolSettingDefinition
	Value      bool
	Editable   bool
}

type deviceSettingValue struct {
	Boolean *boolSettingValue
	Choice  *choiceSettingValue
	Text    *textSettingValue
	Remote  *remoteSettingValue
	Clock   *clockSettingValue
}

type clockSettingValue struct {
	DeviceID uint16
	Address  byte
	Time     string
	Weekday  string
	Remote   bool
}

type textSettingDefinition struct {
	Key               string
	Label             string
	Scope             settingScope
	Class             byte
	Op                byte
	Destination       byte
	CatalogProperties []string
	Writable          bool
	NeedsConfigMode   bool
	MaxBytes          int
	LengthPrefixed    bool
	AllowEmpty        bool
	Help              string
	ExpectedFirmware  string
	Numeric           bool
	HasBounds         bool
	Min               int64
	Max               int64
}

type textSettingValue struct {
	Catalog    settingCatalogMetadata
	Provenance settingProvenance
	Definition textSettingDefinition
	Value      string
	Editable   bool
}

type remoteSettingValue struct {
	Support         *ipc.SettingSupport
	Device          string
	Key             string
	Label           string
	Value           string
	Editable        bool
	Choices         []string
	Help            string
	Group           string
	RequiresRestart *bool
	Kind            string
	MaxBytes        int
	Numeric         bool
	HasBounds       bool
	Min             int
	Max             int
	Target          *ipc.SettingTarget
	MayRestart      bool
	Component       string
}

func (setting deviceSettingValue) key() string {
	if setting.Boolean != nil {
		return setting.Boolean.Definition.Key
	}
	if setting.Choice != nil {
		return setting.Choice.Definition.Key
	}
	if setting.Text != nil {
		return setting.Text.Definition.Key
	}
	if setting.Remote != nil {
		return setting.Remote.Key
	}
	if setting.Clock != nil {
		return "clock"
	}
	return ""
}

func (setting deviceSettingValue) label() string {
	if setting.Boolean != nil {
		return setting.Boolean.Definition.Label
	}
	if setting.Choice != nil {
		return setting.Choice.Definition.Label
	}
	if setting.Text != nil {
		return setting.Text.Definition.Label
	}
	if setting.Remote != nil {
		return setting.Remote.Label
	}
	if setting.Clock != nil {
		return "Base clock"
	}
	return "Unknown setting"
}

func (setting deviceSettingValue) valueName() string {
	if setting.Boolean != nil {
		return onOff(setting.Boolean.Value)
	}
	if setting.Choice != nil {
		return choiceSettingName(*setting.Choice)
	}
	if setting.Text != nil {
		return setting.Text.Value
	}
	if setting.Remote != nil {
		return setting.Remote.Value
	}
	if setting.Clock != nil {
		return clockDisplayValue(setting.Clock.Time)
	}
	return "Unknown"
}

func (setting deviceSettingValue) help() string {
	help := ""
	if setting.Boolean != nil {
		help = setting.Boolean.Definition.Help
	} else if setting.Text != nil {
		help = setting.Text.Definition.Help
	} else if setting.Choice != nil {
		help = setting.Choice.Definition.Help
	} else if setting.Remote != nil {
		help = setting.Remote.Help
	} else if setting.Clock != nil {
		if setting.Clock.Weekday != "" && setting.Clock.Weekday != "Unknown" {
			return fmt.Sprintf("%s; press Enter to sync to local computer time.", setting.Clock.Weekday)
		}
		return "Press Enter to sync base clock to local computer time."
	}
	catalogHelp := help == ""
	if catalogHelp {
		help = setting.catalogMetadata().Help
	}
	if support := setting.support(); support != nil && support.Reason != "" {
		if catalogHelp {
			if strings.HasPrefix(help, support.Reason) {
				return help
			}
			return strings.TrimSpace(support.Reason + " " + help)
		}
		if !strings.Contains(help, support.Reason) {
			if help != "" {
				help += " "
			}
			help += support.Reason
		}
	}
	return help
}

func (setting deviceSettingValue) editable() bool {
	if setting.Boolean != nil {
		return setting.Boolean.Editable
	}
	if setting.Choice != nil {
		return setting.Choice.Editable
	}
	if setting.Text != nil {
		return setting.Text.Editable
	}
	if setting.Clock != nil {
		return true
	}
	return setting.Remote != nil && setting.Remote.Editable
}

func (setting deviceSettingValue) needsConfigMode() bool {
	if setting.Remote != nil {
		return setting.Remote.MayRestart
	}
	if setting.Boolean != nil {
		return setting.Boolean.Definition.NeedsConfigMode
	}
	if setting.Text != nil {
		return setting.Text.Definition.NeedsConfigMode
	}
	return setting.Choice != nil && setting.Choice.Definition.NeedsConfigMode
}

func (setting deviceSettingValue) nextValueName() (string, error) {
	if setting.Boolean != nil {
		return onOff(!setting.Boolean.Value), nil
	}
	if setting.Choice != nil {
		index, err := nextChoiceIndex(*setting.Choice)
		if err != nil {
			return "", err
		}
		return setting.Choice.Definition.Choices[index].Name, nil
	}
	if setting.Remote != nil {
		if len(setting.Remote.Choices) == 0 {
			return "", fmt.Errorf("setting %s has no choices", setting.Remote.Key)
		}
		for index, choice := range setting.Remote.Choices {
			if strings.EqualFold(choice, setting.Remote.Value) {
				return setting.Remote.Choices[(index+1)%len(setting.Remote.Choices)], nil
			}
		}
		return setting.Remote.Choices[0], nil
	}
	if setting.Text != nil {
		if setting.Text.Definition.Numeric {
			return "", fmt.Errorf("use `jabridge settings set headset.%s VALUE` to edit number", setting.Text.Definition.Key)
		}
		return "", fmt.Errorf("use `jabridge settings set headset.%s VALUE` to edit text", setting.Text.Definition.Key)
	}
	return "", errors.New("invalid setting")
}

func writeNextDeviceSetting(device *jabra_DeviceInfo, setting deviceSettingValue) error {
	if isDefinitionSetting(setting) {
		return writeNextDefinitionSetting(device, setting)
	}
	if setting.Boolean != nil {
		return writeBoolSetting(device, setting.Boolean.Definition, !setting.Boolean.Value)
	}
	if setting.Choice != nil {
		index, err := nextChoiceIndex(*setting.Choice)
		if err != nil {
			return err
		}
		return writeChoiceSetting(device, *setting.Choice, index)
	}
	if setting.Text != nil {
		return fmt.Errorf("use the settings command to edit %s", setting.Text.Definition.Key)
	}
	return errors.New("invalid setting")
}

var dongleBoolSettingDefinitions = []boolSettingDefinition{
	{
		Key: "auto-pairing", Label: "Auto pairing", Scope: settingScopeDongle,
		Class: gnpClassConfig, Op: 0x40, Writable: true, ValidatedLink380: true, ValidatedLink390: true,
		CatalogProperties: []string{"autoPairingEnabled"},
	},
	{
		Key: "prioritize-computer-audio", Label: "Prioritize computer audio", Scope: settingScopeDongle,
		Class: gnpClassConfig, Op: 0x99, Writable: true, ValidatedLink380: true,
		CatalogProperties: []string{"prioritizedComputerAudioEnabled"},
	},
	{
		Key: "dedicated-call", Label: "Dedicated call mode", Scope: settingScopeDongle,
		Class: gnpClassConfig, Op: 0x88, Writable: true, ValidatedLink380: true,
		CatalogProperties: []string{"dedicatedCallEnabled"},
	},
	{
		Key: "bluetooth-radio", Label: "Bluetooth radio", Scope: settingScopeDongle,
		Class: gnpClassConfig, Op: 0x63, Request: []byte{0}, ResponseIndex: 1,
		WritePrefix: []byte{0}, Writable: true, NeedsConfigMode: true, ValidatedLink380: true,
		CatalogProperties: []string{"bluetoothRadioEnabled"},
	},
	{
		Key: "softphone-integration", Label: "Softphone integration", Scope: settingScopeDongle,
		Class: gnpClassConfig, Op: 0x4c, Writable: true, NeedsConfigMode: true, ValidatedLink380: true,
		CatalogProperties: []string{"softphoneIntegrationEnabled"},
	},
}

var headsetBoolSettingDefinitions = []boolSettingDefinition{
	{
		Key: "power-saving", Label: "Power saving", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x1b, Writable: true,
		CatalogProperties: []string{"powerSaveEnabled"},
		HasRawValues:      true, FalseRaw: 0xff, TrueRaw: 1, TrueUnlessFalse: true,
		ResponseBytes: 1, RequireExactProfile: true, RequireBooleanChoices: true,
	},
	{
		Key: "answer-on-undock", Label: "Answer call when undocked", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x45, Writable: true, CatalogProperties: []string{"acceptCallOnUndock"},
	},
	{
		Key: "wind-noise-reduction", Label: "Wind noise reduction", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0xef, Request: []byte{0}, ResponseIndex: 1, WritePrefix: []byte{0}, Writable: true,
		CatalogProperties: []string{"windNoiseReductionEnabled"},
	},
	{
		Key: "spatial-call-audio", Label: "Spatial sound for calls", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0xe4, ResponseIndex: 0, BitMask: 1, PreservePayload: true, ResponseBytes: 3, Writable: true,
		CatalogProperties: []string{"spatialSoundForCallEnabled"},
	},
	{
		Key: "spatial-media-audio", Label: "Spatial sound for music", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0xe4, ResponseIndex: 1, BitMask: 1, PreservePayload: true, ResponseBytes: 3, Writable: true,
		CatalogProperties: []string{"spatialSoundForMediaEnabled"},
	},
	{
		Key: "sidetone", Label: "Sidetone", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x85, Invert: true, Writable: true,
		CatalogProperties: []string{"sidetoneEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "sidetone", Label: "Sidetone", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x7c, Invert: true, Writable: true,
		ResponseIndex: 0, PreservePayload: true,
		CatalogProperties: []string{"sidetoneEnabledDsp"},
	},
	{
		Key: "in-call-busylight", Label: "In-call busylight", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x39, Writable: true,
		CatalogProperties: []string{"inCallBusyLightEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "on-head-detection", Label: "On-head detection", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x92, Writable: true,
		CatalogProperties: []string{"onHeadDetectionEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "music-mode", Label: "Music mode", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x25, Writable: true,
		CatalogProperties: []string{"musicModeEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "auto-answer-on-head", Label: "Answer call when worn", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x91, Request: []byte{1}, ResponseIndex: 1,
		WritePrefix: []byte{1}, Writable: true,
		CatalogProperties: []string{"autoAnswerCallOnHeadEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "auto-pause-music", Label: "Pause music when removed", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x8e, Request: []byte{0}, ResponseIndex: 1,
		WritePrefix: []byte{0}, Writable: true,
		CatalogProperties: []string{"autoPauseMusicOnHeadEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "reverse-stereo", Label: "Reverse left and right audio", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x82, Writable: true,
		CatalogProperties: []string{"reversedStereoChannelsEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "reverse-stereo", Label: "Reverse left and right audio", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x82, Destination: 4, Writable: true,
		CatalogProperties: []string{"secondaryDeviceReversedStereoChannelsEnabled"},
	},
	{
		Key: "smart-ringer", Label: "SmartRinger", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0xda, Destination: 3, Writable: true,
		CatalogProperties: []string{"smartRingerEnabled"}, ProbeWithoutCatalog: true,
	},
	{
		Key: "smart-ringer", Label: "SmartRinger", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0xda, Destination: 1, Writable: true,
		CatalogProperties: []string{"baseSmartRingerEnabled"},
	},
	{
		Key: "boom-arm-answer", Label: "Answer call by rotating boom arm", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x98, Writable: true, BitMask: 0x02, PreservePayload: true,
		CatalogProperties: []string{"boomArmRotateAcceptCall"},
	},
	{
		Key: "auto-reject-call", Label: "Auto reject waiting call", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x3c, Writable: true,
		CatalogProperties: []string{"autoRejectBgWaitingEnabled"},
	},
	{
		Key: "button-sounds", Label: "Button sounds", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x3f, Writable: true,
		HasRawValues: true, FalseRaw: 0x00, TrueRaw: 0xff,
		CatalogProperties: []string{"buttonSoundsEnabled"},
	},
	{
		Key: "firmware-upgrade-lock", Label: "Firmware upgrade lock", Scope: settingScopeHeadset,
		Class: gnpClassFirmwareUpdate, Op: 0x34, Writable: true,
		CatalogProperties: []string{"firmwareUpgradeLock"},
	},
	{
		Key: "prioritize-computer-audio", Label: "Prioritize computer audio", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x99, Writable: true,
		CatalogProperties: []string{"prioritizedComputerAudioEnabled"},
	},
	{
		Key: "headset-ringer", Label: "Ringtone in headset", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x13, Request: []byte{0}, ResponseIndex: 1,
		WritePrefix: []byte{0}, Writable: true,
		CatalogProperties: []string{"ringer"},
	},
	{
		Key: "softphone-integration", Label: "Softphone integration", Scope: settingScopeHeadset,
		Class: gnpClassConfig, Op: 0x4c, Writable: true, NeedsConfigMode: true,
		CatalogProperties: []string{"softphoneIntegrationEnabled"},
	},
}

var headsetTextSettingDefinitions = []textSettingDefinition{
	{
		Key: "bluetooth-name", Label: "Bluetooth name", Class: gnpClassDevInfo, Op: 0x17,
		CatalogProperties: []string{"bluetoothName2"}, Writable: true, MaxBytes: 32,
	},
	{
		Key: "speed-dial", Label: "Speed dial number", Class: gnpClassConfig, Op: 0x2a,
		CatalogProperties: []string{"speedDialNumber"}, Writable: true, MaxBytes: 32, LengthPrefixed: true, AllowEmpty: true,
	},
	{
		Key: "headset-name", Label: "Headset name", Class: gnpClassConfig, Op: 0x56,
		CatalogProperties: []string{"bluetoothName"}, Writable: true, MaxBytes: 32,
	},
	{
		Key: "device-name", Label: "Device name", Class: gnpClassConfig, Op: 0x5b,
		CatalogProperties: []string{"deviceName"}, Writable: true, MaxBytes: 32, LengthPrefixed: true,
	},
	{
		Key: "controller-name", Label: "Controller name", Class: gnpClassConfig, Op: 0x5b, Destination: 3,
		CatalogProperties: []string{"controllerName"}, Writable: true, MaxBytes: 32, LengthPrefixed: true,
	},
	{
		Key: "speed-dial-2", Label: "Second speed dial number", Class: gnpClassConfig, Op: 0x8b,
		CatalogProperties: []string{"speedDialNumber2"}, Writable: true, MaxBytes: 32, LengthPrefixed: true, AllowEmpty: true,
	},
}

func settingDefinitions(scope settingScope) []boolSettingDefinition {
	if scope == settingScopeDongle {
		return dongleBoolSettingDefinitions
	}
	return headsetBoolSettingDefinitions
}

func findBoolSettingDefinition(scope settingScope, key string) (boolSettingDefinition, bool) {
	for _, definition := range settingDefinitions(scope) {
		if definition.Key == key {
			return definition, true
		}
	}
	return boolSettingDefinition{}, false
}

func settingTransport(device *jabra_DeviceInfo) (*hidrawConn, byte, error) {
	if device == nil {
		return nil, 0, errors.New("no device selected")
	}
	if device.deviceConnection == deviceConnectionType_BT {
		parent := deviceForID(device.parentDeviceID)
		if !isWirelessChildParent(parent) {
			return nil, 0, errors.New("headset dongle is no longer connected")
		}
		h, err := openDeviceHidrawResult(parent)
		if err != nil {
			return nil, 0, fmt.Errorf("dongle has no usable GNP hidraw interface: %w", err)
		}
		return h, 4, nil
	}
	h, openErr := openDeviceHidrawResult(device)
	if h == nil {
		if errors.Is(openErr, errControlBusy) {
			return nil, 0, openErr
		}
		paths := findHidrawPathsForPID(device.vendorID, device.productID)
		if len(paths) == 0 {
			return nil, 0, errors.New("no HID interface found; reconnect USB and run jabridge debug")
		}
		return nil, 0, fmt.Errorf("%s; run jabridge debug for all interfaces", describeHIDAccess(paths[0]))
	}
	src := gnpSrcHost
	if device.isDongle {
		src = gnpSrcDongle
	} else if device.gnpDestinationKnown {
		src = device.gnpDestination
	}
	return h, src, nil
}

func settingDestination(override, defaultDestination byte) byte {
	if override != 0 {
		return override
	}
	return defaultDestination
}

func readBoolSetting(device *jabra_DeviceInfo, definition boolSettingDefinition) (bool, error) {
	payload, err := readBoolSettingPayload(device, definition)
	if err != nil {
		return false, err
	}
	return decodeBoolSettingPayload(definition, payload)
}

func readBoolSettingPayload(device *jabra_DeviceInfo, definition boolSettingDefinition) ([]byte, error) {
	h, destination, err := settingPartTransport(device, definition.Key, definition.Destination)
	if err != nil {
		return nil, err
	}
	defer h.close()

	payload, err := gnpQueryPayloadWithDataTimeout(
		h,
		destination,
		nextSeq(),
		definition.Class,
		definition.Op,
		definition.Request,
		gnpQueryTimeout(destination),
	)
	if err != nil {
		return nil, err
	}
	return payload, nil
}

func decodeBoolSettingPayload(definition boolSettingDefinition, payload []byte) (bool, error) {
	if definition.ResponseBytes > 0 && len(payload) != definition.ResponseBytes {
		return false, fmt.Errorf("setting %s returned unexpected field count", definition.Key)
	}
	if definition.ResponseIndex < 0 || definition.ResponseIndex >= len(payload) {
		return false, fmt.Errorf("setting %s returned %d bytes", definition.Key, len(payload))
	}
	raw := payload[definition.ResponseIndex]
	var value bool
	if definition.BitMask != 0 {
		masked := raw & definition.BitMask
		if masked != 0 && masked != definition.BitMask {
			return false, fmt.Errorf("setting %s returned invalid masked boolean %d", definition.Key, raw)
		}
		value = masked == definition.BitMask
	} else {
		falseRaw, trueRaw := byte(0), byte(1)
		if definition.HasRawValues {
			falseRaw, trueRaw = definition.FalseRaw, definition.TrueRaw
		}
		if definition.TrueUnlessFalse {
			value = raw != falseRaw
		} else if raw != falseRaw && raw != trueRaw {
			return false, fmt.Errorf("setting %s returned invalid boolean %d", definition.Key, raw)
		} else {
			value = raw == trueRaw
		}
	}
	if definition.Invert {
		value = !value
	}
	return value, nil
}

func encodeBoolSettingPayload(definition boolSettingDefinition, value bool) []byte {
	logical := value
	if definition.Invert {
		logical = !logical
	}
	falseRaw, trueRaw := byte(0), byte(1)
	if definition.HasRawValues {
		falseRaw, trueRaw = definition.FalseRaw, definition.TrueRaw
	}
	raw := falseRaw
	if logical {
		raw = trueRaw
		if definition.BitMask != 0 {
			raw = definition.BitMask
		}
	}
	payload := append([]byte(nil), definition.WritePrefix...)
	return append(payload, raw)
}

// canEditBoolSetting reports whether a setting may be written on the device.
// Every write is immediately read back and verified on the same target.
func canEditBoolSetting(device *jabra_DeviceInfo, definition boolSettingDefinition) bool {
	if device == nil || !definition.Writable {
		return false
	}
	if definition.Scope == settingScopeDongle && !device.isDongle {
		return false
	}
	if definition.Link390Config && exactDongleSettingProfile(device) {
		return isLink390ConfigBool(device, definition)
	}
	return true
}

// validatedForDongle reports whether the setting's write and read-back were
// checked on the given dongle USB ID.
func (definition boolSettingDefinition) validatedForDongle(pid uint16) bool {
	switch pid {
	case 0x24c7, 0x24c8: // Link 380
		return definition.ValidatedLink380
	case 0x2e57: // Link 390
		return definition.ValidatedLink390
	}
	return false
}

func writeBoolSetting(device *jabra_DeviceInfo, definition boolSettingDefinition, value bool) error {
	if definition.Link390Config && exactDongleSettingProfile(device) {
		if !isLink390ConfigBool(device, definition) {
			return ErrNotSupported
		}
		// Compatibility callers have no editor snapshot; capture a fresh previous value.
		previous, err := readBoolSetting(device, definition)
		if err != nil {
			return err
		}
		_, err = applyLink390ConfigFromText(device, deviceSettingValue{Boolean: &boolSettingValue{Definition: definition, Value: previous, Editable: true}}, onOff(value))
		return err
	}

	if !canEditBoolSetting(device, definition) {
		return fmt.Errorf("setting %s is read-only on this device: %w", definition.Key, ErrNotSupported)
	}
	if err := currentSettingDevice(device); err != nil {
		return err
	}
	release, err := beginSettingTransaction()
	if err != nil {
		return err
	}
	defer release()
	if err := checkExactDongleBeforeOpen(device); err != nil {
		return fmt.Errorf("write %s: %w", definition.Key, err)
	}

	payload := encodeBoolSettingPayload(definition, value)
	if definition.PreservePayload {
		current, err := readBoolSettingPayload(device, definition)
		if err != nil {
			return fmt.Errorf("read %s before write: %w", definition.Key, err)
		}
		if _, err := decodeBoolSettingPayload(definition, current); err != nil {
			return err
		}
		raw := payload[len(payload)-1]
		payload, err = mergeSettingPayload(current, definition.ResponseIndex, definition.BitMask, raw)
		if err != nil {
			return fmt.Errorf("setting %s: %w", definition.Key, err)
		}
	} else {
		if _, err := readBoolSetting(device, definition); err != nil {
			return fmt.Errorf("read %s before write: %w", definition.Key, err)
		}
	}
	op := startSettingWriteEvidence(device, definition.Key)
	var writeErr error
	checkExactFW := definition.RequireExactProfile && definition.ExpectedFirmware != "" && !definition.NeedsConfigMode
	if checkExactFW {
		writeErr = writeProfiledSettingPacket(device, definition.Key, op, definition.Destination, definition.Class, definition.Op, payload, definition.ExpectedFirmware)
	} else {
		writeErr = writeSettingPacket(device, definition.Key, op, definition.Destination, definition.Class, definition.Op, payload, definition.NeedsConfigMode)
	}
	if writeErr != nil {
		return fmt.Errorf("write %s: %w", definition.Key, writeErr)
	}

	readBack, err := readBoolSettingWithRetry(device, definition)
	if err == nil {
		target := refreshedSettingsDevice(device)
		if definition.NeedsConfigMode {
			target = reconnectedSettingsDevice(device)
		}
		err = verifySettingReadbackPart(target, definition.Key, definition.Destination)
	}
	if err == nil && checkExactFW {
		err = verifyProfiledSettingReadback(device, definition.Key, definition.Destination, definition.ExpectedFirmware)
	}
	if err != nil {
		recordSettingEvidence(device, definition.Key, op, "setting-readback", err)
		return fmt.Errorf("verify %s: %w", definition.Key, err)
	}
	if readBack != value {
		recordSettingEvidence(device, definition.Key, op, "setting-readback", errors.New("setting readback mismatch"))
		return fmt.Errorf("verify %s: wrote %s but read %s", definition.Key, onOff(value), onOff(readBack))
	}
	recordSettingEvidence(device, definition.Key, op, "setting-readback", nil)
	return nil
}

func mergeSettingPayload(current []byte, index int, mask, raw byte) ([]byte, error) {
	if index < 0 || index >= len(current) {
		return nil, fmt.Errorf("setting payload index %d is outside %d bytes", index, len(current))
	}
	result := append([]byte(nil), current...)
	if mask != 0 {
		result[index] = (result[index] &^ mask) | (raw & mask)
	} else {
		result[index] = raw
	}
	return result, nil
}

func isConfigModeExitDisconnect(err error) bool {
	if err == nil || isGNPNAKError(err) {
		return false
	}
	if errors.Is(err, firmwaretool.ErrControlReadTimeout) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.ENODEV) ||
		errors.Is(err, syscall.EIO) ||
		errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "timed out") ||
		strings.Contains(lower, "disconnected") ||
		strings.Contains(lower, "poll failed") ||
		strings.Contains(lower, "no such device") ||
		strings.Contains(lower, "input/output error")
}

func acquireLink390GateForConfigMode(device *jabra_DeviceInfo, needsConfigMode bool) (*controlPermit, error) {
	if !needsConfigMode || !exactDongleSettingProfile(device) {
		return nil, nil
	}
	port, err := filepath.EvalSymlinks(device.usbDevicePath)
	if err != nil {
		return nil, errLink390Identity
	}
	acquireCtx, acquireCancel := context.WithTimeout(context.Background(), 5*time.Second)
	owner, err := link390ControlGate.exclusive(acquireCtx, port, device.usbDevicePath)
	acquireCancel()
	if err != nil {
		return nil, err
	}
	return owner, nil
}

func writeSettingPacket(device *jabra_DeviceInfo, key string, operation uint64, overrideDestination, class, op byte, payload []byte, needsConfigMode bool) error {
	if err := currentSettingDevice(device); err != nil {
		return err
	}
	var (
		owner       *controlPermit
		h           *hidrawConn
		destination byte
		err         error
	)
	if needsConfigMode && exactDongleSettingProfile(device) {
		owner, err = acquireLink390GateForConfigMode(device, true)
		if err != nil {
			return err
		}
		h, err = openHidrawWithPermit(device.hidrawPath, owner)
		if err != nil {
			owner.release()
			return err
		}
		if err := checkExactDongleHandle(device, h); err != nil {
			h.close()
			owner.release()
			return err
		}
		destination = settingDestination(overrideDestination, gnpSrcDongle)
	} else {
		h, destination, err = settingPartTransport(device, key, overrideDestination)
		if err != nil {
			return err
		}
	}
	cleanup := func() {
		if h != nil {
			h.close()
			h = nil
		}
		if owner != nil {
			owner.release()
			owner = nil
		}
	}
	if err := currentSettingDevice(device); err != nil {
		cleanup()
		return err
	}
	if err := verifySettingPart(device, key, overrideDestination, h); err != nil {
		cleanup()
		return err
	}
	if needsConfigMode {
		if err := enterConfigMode(h, destination); err != nil {
			cleanup()
			return err
		}
	}
	if err := currentSettingDevice(device); err != nil {
		cleanup()
		return err
	}
	writeErr := gnpCommand(h, destination, nextSeq(), class, op, payload)
	recordSettingEvidence(device, key, operation, "setting-ack", writeErr)
	var endErr error
	if needsConfigMode {
		endErr = endConfigMode(h, destination)
	}
	cleanup()
	if writeErr != nil {
		return writeErr
	}
	// Some devices reboot as configuration mode ends and drop the ACK. The
	// caller still performs a reconnect/readback check before reporting success.
	if endErr != nil && !isConfigModeExitDisconnect(endErr) {
		return fmt.Errorf("end configuration mode: %w", endErr)
	}
	if needsConfigMode {
		if err := waitForSettingsDeviceReady(device, 12*time.Second); err != nil {
			return err
		}
	}
	return nil
}

func waitForSettingsDeviceReady(original *jabra_DeviceInfo, timeout time.Duration) error {
	// Configuration-mode exit can acknowledge before USB starts its reboot.
	// Give that delayed detach a chance to happen, then require two consecutive
	// ready observations before returning to the caller.
	time.Sleep(750 * time.Millisecond)
	deadline := time.Now().Add(timeout)
	consecutive := 0
	for time.Now().Before(deadline) {
		scanAndAttachDevices()
		candidate := reconnectedSettingsDevice(original)
		ready := candidate != nil && candidate.hidrawPath != ""
		if ready {
			if _, err := os.Stat(candidate.hidrawPath); err == nil {
				consecutive++
				if consecutive >= 2 {
					return nil
				}
			} else {
				consecutive = 0
			}
		} else {
			consecutive = 0
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("device did not become ready within %s after configuration change", timeout)
}

func enterConfigMode(h *hidrawConn, destination byte) error {
	payload, err := gnpQueryPayload(h, destination, nextSeq(), gnpClassPairingDevice, 0x11)
	if err != nil {
		return fmt.Errorf("request configuration permission: %w", err)
	}
	if len(payload) != 1 || payload[0] != 1 {
		return errors.New("device denied configuration permission")
	}
	return nil
}

func endConfigMode(h *hidrawConn, destination byte) error {
	return gnpCommand(h, destination, nextSeq(), gnpClassPairingDevice, 0x12, nil)
}

func readBoolSettingWithRetry(device *jabra_DeviceInfo, definition boolSettingDefinition) (bool, error) {
	var lastErr error
	for attempt := 0; attempt < 12; attempt++ {
		candidate := refreshedSettingsDevice(device)
		if definition.NeedsConfigMode {
			candidate = reconnectedSettingsDevice(device)
		}
		value, err := readBoolSetting(candidate, definition)
		if err == nil {
			return value, nil
		}
		lastErr = err
		if !definition.NeedsConfigMode {
			break
		}
		time.Sleep(time.Second)
		scanAndAttachDevices()
	}
	return false, lastErr
}

func sameControlPartIdentities(before, after []controlPart) bool {
	if len(before) == 0 {
		return true
	}
	for _, want := range before {
		if !want.Ready {
			continue
		}
		matched := false
		for _, got := range after {
			if got.Role != want.Role || got.Address != want.Address || !got.Ready {
				continue
			}
			if want.Variant != "" && got.Variant != want.Variant {
				return false
			}
			if want.Identity != "" && got.Identity != want.Identity {
				return false
			}
			matched = true
			break
		}
		if !matched {
			return false
		}
	}
	return true
}

// reconnectedSettingsDevice finds the same physical device after a config-mode
// USB reboot, including multi-part setups (e.g. Engage 50 II) whose instance
// and controlTopology rotate on USB re-enumeration, while still requiring
// matching USB port, serial, and control part identities.
func reconnectedSettingsDevice(original *jabra_DeviceInfo) *jabra_DeviceInfo {
	if original == nil {
		return nil
	}
	if current := refreshedSettingsDevice(original); current != nil {
		return current
	}
	if len(controlPartPlans(original)) == 0 {
		return nil
	}
	for _, candidate := range deviceSnapshots() {
		if candidate == nil || candidate.productID != original.productID || candidate.isDongle != original.isDongle || candidate.deviceConnection != original.deviceConnection {
			continue
		}
		// Never follow a same-instance part swap without a USB detach/reconnect.
		if candidate.instance == original.instance {
			continue
		}
		if original.usbDevicePath != "" && candidate.usbDevicePath != "" && candidate.usbDevicePath != original.usbDevicePath {
			continue
		}
		if original.serialNumber != "" && candidate.serialNumber != original.serialNumber {
			continue
		}
		if !sameControlPartIdentities(original.controlParts, candidate.controlParts) {
			continue
		}
		return candidate
	}
	return nil
}

func refreshedSettingsDevice(original *jabra_DeviceInfo) *jabra_DeviceInfo {
	if original == nil {
		return nil
	}
	if len(controlPartPlans(original)) > 0 {
		current := deviceForID(original.deviceID)
		if validateSettingTarget(current, settingTarget(original)) != nil {
			return nil
		}
		return current
	}
	for _, candidate := range deviceSnapshots() {
		if candidate == nil || candidate.productID != original.productID || candidate.isDongle != original.isDongle {
			continue
		}
		if original.serialNumber == "" || candidate.serialNumber == original.serialNumber {
			return candidate
		}
	}
	return original
}

func readSupportedBoolSettings(device *jabra_DeviceInfo, scope settingScope) []boolSettingValue {
	capabilities, catalogErr := lookupDeviceModel(device)
	return readBoolSettingsSnapshot(device, scope, capabilities, catalogErr, readBoolSetting)
}

func readBoolSettingsSnapshot(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities, catalogErr error, read func(*jabra_DeviceInfo, boolSettingDefinition) (bool, error)) []boolSettingValue {
	values := make([]boolSettingValue, 0, len(settingDefinitions(scope)))
	seen := make(map[string]struct{})
	for _, definition := range settingDefinitions(scope) {
		definition = bindLink390ConfigBool(device, definition, capabilities, catalogErr)
		wanted := definition.Writable
		if _, exists := seen[definition.Key]; exists {
			continue
		}
		catalogMatched := scope != settingScopeHeadset || len(definition.CatalogProperties) == 0
		var metadata settingCatalogMetadata
		var property modelcatalog.Property
		if catalogErr == nil && capabilities != nil {
			var matched bool
			property, matched = firstCatalogProperty(capabilities, definition.CatalogProperties)
			if scope == settingScopeHeadset || definition.Link390Config {
				catalogMatched = matched
			}
			if matched {
				definition.Writable = definition.Writable && catalogAllowsBoolSettingWrite(definition, capabilities, property)
				metadata = bindSettingCatalogMetadata(device, definition.Key, definition.Destination, property, capabilities)
			}
		} else if scope == settingScopeHeadset && catalogErr != nil {
			catalogMatched = definition.ProbeWithoutCatalog
		}
		if !catalogMatched {
			continue
		}
		value, err := read(device, definition)
		if err != nil {
			continue
		}
		seen[definition.Key] = struct{}{}
		if definition.RequireExactProfile && exactSettingProfile(capabilities) {
			definition.ExpectedFirmware = capabilities.Firmware
		}
		reason := ""
		editable := canEditBoolSetting(device, definition)
		if !editable {
			reason = boolSettingWriteReason(device, definition, wanted, capabilities, property)
		}
		values = append(values, boolSettingValue{
			Catalog:    metadata,
			Provenance: observedSetting(capabilities != nil && catalogMatched, capabilities != nil && capabilities.ExactFirmwareProfile && capabilities.DeviceFirmware != "", device != nil && device.isDongle && definition.validatedForDongle(device.productID), reason),
			Definition: definition,
			Value:      value,
			Editable:   editable,
		})
	}
	return values
}

func catalogAllowsBoolSettingWrite(definition boolSettingDefinition, capabilities *modelcatalog.Capabilities, property modelcatalog.Property) bool {
	if !catalogAllowsSettingWrite(property) {
		return false
	}
	if !definition.RequireBooleanChoices {
		return true
	}
	if capabilities == nil {
		return false
	}
	if !strings.EqualFold(property.Kind, "Enum") || len(property.PossibleValues) != 2 {
		return false
	}
	on, off := false, false
	for _, value := range property.PossibleValues {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true":
			on = true
		case "false":
			off = true
		default:
			return false
		}
	}
	return on && off
}

func firstCatalogProperty(capabilities *modelcatalog.Capabilities, names []string) (modelcatalog.Property, bool) {
	if capabilities == nil {
		return modelcatalog.Property{}, false
	}
	for _, name := range names {
		if property, exists := capabilities.Properties[name]; exists {
			return property, true
		}
	}
	return modelcatalog.Property{}, false
}

func catalogAllowsSettingWrite(property modelcatalog.Property) bool {
	// Empty access metadata is common; known command support and device reply
	// checks still apply. Explicit read-only/unknown access must never enable a write.
	return property.Access == "" || strings.EqualFold(property.Access, "ReadWrite")
}

func readSupportedDeviceSettings(device *jabra_DeviceInfo, scope settingScope) []deviceSettingValue {
	if scope == settingScopeController {
		settings := filterControllerSettings(device, readSupportedDeviceSettingsForScope(device, settingScopeHeadset, false), true)
		if hasController(device) {
			if capabilities, catalogErr := lookupDeviceModel(device); catalogErr == nil {
				settings = append(settings, readDefinitionSettings(device, settingScopeController, capabilities)...)
			}
		}
		return settings
	}
	return readSupportedDeviceSettingsForScope(device, scope, true)
}

func readSupportedDeviceSettingsForScope(device *jabra_DeviceInfo, scope settingScope, includeDefinitions bool) []deviceSettingValue {
	capabilities, catalogErr := lookupDeviceModel(device)
	booleans := readBoolSettingsSnapshot(device, scope, capabilities, catalogErr, readBoolSetting)
	choices := readChoiceSettingsSnapshot(device, choiceSettingDefinitions(scope), capabilities, catalogErr, readChoiceSettingPayload)
	settings := make([]deviceSettingValue, 0, len(booleans)+len(choices))
	for _, value := range booleans {
		copy := value
		settings = append(settings, deviceSettingValue{Boolean: &copy})
	}
	for _, value := range choices {
		copy := value
		settings = append(settings, deviceSettingValue{Choice: &copy})
	}
	if scope == settingScopeHeadset && catalogErr == nil {
		if value, err := readVoiceLanguageSetting(device); err == nil {
			settings = append(settings, value)
		}
		for _, value := range readTextSettingsSnapshot(device, capabilities, readTextSetting) {
			copy := value
			settings = append(settings, deviceSettingValue{Text: &copy})
		}
	}
	if includeDefinitions && catalogErr == nil {
		settings = append(settings, readDefinitionSettings(device, scope, capabilities)...)
	}
	return settings
}

func readTextSettingsSnapshot(device *jabra_DeviceInfo, capabilities *modelcatalog.Capabilities, read func(*jabra_DeviceInfo, textSettingDefinition) (string, error)) []textSettingValue {
	values := make([]textSettingValue, 0, len(headsetTextSettingDefinitions))
	for _, definition := range headsetTextSettingDefinitions {
		wanted := definition.Writable
		property, supported := firstCatalogProperty(capabilities, definition.CatalogProperties)
		if !supported {
			continue
		}
		definition.Writable = definition.Writable && catalogAllowsSettingWrite(property)
		value, readErr := read(device, definition)
		if readErr != nil {
			continue
		}
		reason := ""
		if !definition.Writable {
			reason = modelSettingWriteReason(property, capabilities, false)
			if reason == "" && !wanted {
				reason = "Jabridge can read this control but cannot change it yet."
			}
		}
		values = append(values, textSettingValue{Definition: definition, Value: value, Editable: definition.Writable,
			Catalog:    bindSettingCatalogMetadata(device, definition.Key, definition.Destination, property, capabilities),
			Provenance: observedSetting(true, exactSettingProfile(capabilities), false, reason)})
	}
	return values
}

func readTextSetting(device *jabra_DeviceInfo, definition textSettingDefinition) (string, error) {
	h, destination, err := settingPartTransport(device, definition.Key, definition.Destination)
	if err != nil {
		return "", err
	}
	defer h.close()
	payload, err := gnpQueryPayloadWithDataTimeout(
		h, destination, nextSeq(),
		definition.Class, definition.Op, nil, gnpQueryTimeout(destination),
	)
	if err != nil {
		return "", err
	}
	return decodeSettingText(definition, payload)
}

func decodeSettingText(definition textSettingDefinition, payload []byte) (string, error) {
	if definition.LengthPrefixed {
		if len(payload) == 0 || int(payload[0]) > len(payload)-1 {
			return "", errors.New("invalid length-prefixed setting text")
		}
		payload = payload[1 : 1+int(payload[0])]
	} else if index := strings.IndexByte(string(payload), 0); index >= 0 {
		payload = payload[:index]
	}
	if len(payload) == 0 && !definition.AllowEmpty || !utf8.Valid(payload) {
		return "", errors.New("setting text is empty or invalid UTF-8")
	}
	return string(payload), nil
}

func readTextSettingWithRetry(device *jabra_DeviceInfo, definition textSettingDefinition) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 12; attempt++ {
		candidate := refreshedSettingsDevice(device)
		if definition.NeedsConfigMode {
			candidate = reconnectedSettingsDevice(device)
		}
		value, err := readTextSetting(candidate, definition)
		if err == nil {
			return value, nil
		}
		lastErr = err
		if !definition.NeedsConfigMode {
			break
		}
		time.Sleep(time.Second)
		scanAndAttachDevices()
	}
	return "", lastErr
}

func writeTextSetting(device *jabra_DeviceInfo, definition textSettingDefinition, value string) error {
	value = strings.TrimSpace(value)
	if !definition.Writable {
		return fmt.Errorf("setting %s is read-only", definition.Key)
	}
	payload, err := encodeSettingText(definition, value)
	if err != nil {
		return err
	}
	if err := currentSettingDevice(device); err != nil {
		return err
	}
	release, err := beginSettingTransaction()
	if err != nil {
		return err
	}
	defer release()
	if err := checkExactDongleBeforeOpen(device); err != nil {
		return fmt.Errorf("write %s: %w", definition.Key, err)
	}
	if _, err := readTextSetting(device, definition); err != nil {
		return fmt.Errorf("read %s before write: %w", definition.Key, err)
	}
	op := startSettingWriteEvidence(device, definition.Key)
	if err := writeSettingPacket(device, definition.Key, op, definition.Destination, definition.Class, definition.Op, payload, definition.NeedsConfigMode); err != nil {
		return fmt.Errorf("write %s: %w", definition.Key, err)
	}
	readBack, err := readTextSettingWithRetry(device, definition)
	if err == nil {
		target := refreshedSettingsDevice(device)
		if definition.NeedsConfigMode {
			target = reconnectedSettingsDevice(device)
		}
		err = verifySettingReadbackPart(target, definition.Key, definition.Destination)
	}
	if err != nil {
		recordSettingEvidence(device, definition.Key, op, "setting-readback", err)
		return fmt.Errorf("verify %s: %w", definition.Key, err)
	}
	if readBack != value {
		recordSettingEvidence(device, definition.Key, op, "setting-readback", errors.New("setting readback mismatch"))
		return fmt.Errorf("verify %s: wrote %q but read %q", definition.Key, value, readBack)
	}
	recordSettingEvidence(device, definition.Key, op, "setting-readback", nil)
	return nil
}

func encodeSettingText(definition textSettingDefinition, value string) ([]byte, error) {
	if !definition.AllowEmpty || value != "" {
		if err := validateSettingText(value, definition.MaxBytes); err != nil {
			return nil, err
		}
	}
	if definition.LengthPrefixed {
		return append([]byte{byte(len(value))}, []byte(value)...), nil
	}
	return append([]byte(value), 0), nil
}

func validateSettingText(value string, maximum int) error {
	if value == "" {
		return errors.New("value cannot be empty")
	}
	if !utf8.ValidString(value) {
		return errors.New("value must be valid UTF-8")
	}
	if maximum > 0 && len([]byte(value)) > maximum {
		return fmt.Errorf("value is longer than %d bytes", maximum)
	}
	for _, character := range value {
		if character == 0 || character < 0x20 || character == 0x7f {
			return errors.New("value contains a control character")
		}
	}
	return nil
}

func onOff(value bool) string {
	if value {
		return "On"
	}
	return "Off"
}

func formatBoolSetting(setting boolSettingValue) string {
	state := strings.ToUpper(onOff(setting.Value))
	if setting.Editable {
		return fmt.Sprintf("[%-3s] %s", state, setting.Definition.Label)
	}
	return fmt.Sprintf("[%-3s] %s (read only)", state, setting.Definition.Label)
}

func formatDeviceSetting(setting deviceSettingValue) string {
	if settingIsText(setting) {
		label := setting.label() + ": " + setting.valueName()
		if !setting.editable() {
			label += " (read only)"
		}
		return label
	}
	value := strings.ToUpper(setting.valueName())
	if setting.editable() {
		return fmt.Sprintf("[%-7s] %s", value, setting.label())
	}
	return fmt.Sprintf("[%-7s] %s (read only)", value, setting.label())
}
