package propdefs

import (
	"errors"
	"strings"
	"testing"
)

func TestEmbeddedDefinitionsArePinned(t *testing.T) {
	if got := Checksum(); got != SHA256 {
		t.Fatalf("properties.json SHA-256 = %s, want %s; update Version, SHA256 and THIRD_PARTY_NOTICES.md together", got, SHA256)
	}
	if got := len(Names()); got != 435 {
		t.Fatalf("definitions = %d, want 435", got)
	}
	if _, ok := Lookup("ancAmbienceMode"); !ok {
		t.Fatal("ancAmbienceMode missing")
	}
	if _, ok := Lookup("noSuchProperty"); ok {
		t.Fatal("unknown name resolved")
	}
}

func TestEligibleNeverTouchesSideEffectClasses(t *testing.T) {
	denied := map[[2]int]bool{{0x0d, 0x11}: true, {0x0d, 0x12}: true, {0x0d, 0x13}: true, {0x0d, 0x20}: true, {0x0d, 0x30}: true}
	eligible, kinds := 0, map[Kind]int{}
	for _, name := range Names() {
		p, _ := Lookup(name)
		if err := Eligible(p); err != nil {
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("%s: %v is not ErrUnsupported", name, err)
			}
			continue
		}
		eligible++
		kinds[p.Kind()]++
		for _, op := range p.Read {
			if op.Kind != "gnpRead" {
				continue
			}
			r := op.GNPRead
			if !allowedAddress(r.Address) {
				t.Fatalf("%s: eligible with unsupported address %v", name, r.Address)
			}
			switch r.Command {
			case 0x03, 0x07, 0x0f:
				t.Fatalf("%s: eligible read on disallowed class 0x%02x", name, r.Command)
			}
			if r.Command == 0x29 && !allowedQuery(0x29, byte(r.Subcommand)) {
				t.Fatalf("%s: eligible read on disallowed class 0x29/0x%02x", name, r.Subcommand)
			}
			if denied[[2]int{r.Command, r.Subcommand}] {
				t.Fatalf("%s: eligible read on denied command 0x%02x/0x%02x", name, r.Command, r.Subcommand)
			}
		}
	}
	t.Logf("eligible %d of %d: bool %d, enum %d, integer %d, string %d, other %d", eligible, len(Names()), kinds[KindBool], kinds[KindEnum], kinds[KindInteger], kinds[KindString], kinds[KindOther])
	if eligible < 200 {
		t.Fatalf("only %d eligible definitions", eligible)
	}
}

func TestEligibleKnownProperties(t *testing.T) {
	for _, name := range []string{"ancAmbienceMode", "sidetoneLevelDsp", "radioPower", "automaticAudioDetection", "softphoneIntegrationEnabled", "currentLanguage", "inactivityDelay", "boomArmRotateInCallAction", "powerSaveEnabled", "hidDevice", "voicePrompts", "batteryLevel", "controllerName", "hdrEnabled", "runtimeZoomMode", "runtimeZoomMode2", "whiteboardZoomEnabled", "cameraZoom", "baseSmartRingerEnabled", "secondaryDeviceVoicePrompts", "standbyModeEnabled", "standbyModeInterval", "displayPortAltModeEnabled", "msTeamsSingleStreamProtocol", "softButtonFunctionLeft", "voiceAssistantLock", "variantCode"} {
		p, ok := Lookup(name)
		if !ok {
			t.Fatalf("%s missing", name)
		}
		if err := Eligible(p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, want := range map[string]string{
		"getRebootPermission":          "class 0x0d/0x11",
		"nextFileBlock":                "class 0x03",
		"firmwareUpdateVersion":        "class 0x0f",
		"factoryDefault":               "no read operations",
		"lifetimeTelemetryReadContext": "class 0x03",
		"mySoundCompressionBands":      "class 0x29",
	} {
		p, ok := Lookup(name)
		if !ok {
			t.Fatalf("%s missing", name)
		}
		err := Eligible(p)
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v, want %s", name, err, want)
		}
	}
}

func TestKindsAndSensitiveNames(t *testing.T) {
	for name, want := range map[string]Kind{"ancAmbienceMode": KindEnum, "softphoneIntegrationEnabled": KindBool, "currentLanguage": KindInteger, "skuId": KindString, "deviceName": KindString, "equalizerConfig": KindOther, "ancSoundModeLoop": KindOther} {
		p, _ := Lookup(name)
		if got := p.Kind(); got != want {
			t.Fatalf("%s kind = %v, want %v", name, got, want)
		}
	}
	p, _ := Lookup("radioPower")
	if got := strings.Join(p.EnumValues(), ","); got != "normal,low,veryLow,ultraLow" {
		t.Fatalf("radioPower enum = %s", got)
	}
	for name, want := range map[string]bool{
		"serialNumber":        true,
		"bluetoothMacAddress": true,
		"wlanSsid":            true,
		"ethernetIpv4Address": true,
		"wlanIpv4Address":     true,
		"deviceIpv6Address":   true,
		"mobileDevice1":       true,
		"mobileDevice2":       true,
		"ancLevel":            false,
		"radioPower":          false,
	} {
		if Sensitive(name) != want {
			t.Fatalf("Sensitive(%s) = %v, want %v", name, !want, want)
		}
	}
}

func TestEligibleRejectsMalformedOperations(t *testing.T) {
	validRead := Operation{
		Kind: "gnpRead",
		GNPRead: &GNPRead{
			Command:      0x13,
			Subcommand:   0x0e,
			VariableName: "return",
			Convert: &ByteConverter{
				Kind:   "number",
				Number: &NumberConverter{SizeByte: 1},
			},
		},
	}
	tests := []struct {
		name string
		ops  []Operation
	}{
		{"nil gnpRead", []Operation{{Kind: "gnpRead"}}},
		{"nil assign", []Operation{validRead, {Kind: "assign"}}},
		{"nil concat", []Operation{validRead, {Kind: "concat"}}},
		{"nil equals", []Operation{validRead, {Kind: "equals"}}},
		{"nil notEquals", []Operation{validRead, {Kind: "notEquals"}}},
		{"nil assignIf", []Operation{validRead, {Kind: "assignIf"}}},
		{"nil bitmaskInsert", []Operation{validRead, {Kind: "bitmaskInsert"}}},
		{"invalid bitmaskInsert bitCount", []Operation{validRead, {Kind: "bitmaskInsert", BitmaskInsert: &BitmaskInsert{Offset: 0, BitCount: 0}}}},
		{"invalid bitmaskInsert overflow", []Operation{validRead, {Kind: "bitmaskInsert", BitmaskInsert: &BitmaskInsert{Offset: 60, BitCount: 8}}}},
		{"unsupported address 0", []Operation{{Kind: "gnpRead", GNPRead: &GNPRead{Command: 0x13, Subcommand: 0x0e, Address: intPtr(0)}}}},
		{"unsupported address 5", []Operation{{Kind: "gnpRead", GNPRead: &GNPRead{Command: 0x13, Subcommand: 0x0e, Address: intPtr(5)}}}},
		{"skip in requestConvert", []Operation{{
			Kind: "gnpRead",
			GNPRead: &GNPRead{
				Command:      0x13,
				Subcommand:   0x0e,
				VariableName: "return",
				Convert:      &ByteConverter{Kind: "number", Number: &NumberConverter{SizeByte: 1}},
				RequestConvert: &RequestConvert{
					InputName: "input",
					Convert:   ByteConverter{Kind: "skip", Skip: 1},
				},
			},
		}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Eligible(Property{Name: tc.name, Read: tc.ops})
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("Eligible(%s) = %v, want ErrUnsupported", tc.name, err)
			}
		})
	}
}

func intPtr(v int) *int { return &v }
