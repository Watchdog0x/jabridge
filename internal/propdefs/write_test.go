package propdefs

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

type simDevice struct {
	registers map[string][]byte
	reads     []Query
	writes    []Command
	readErr   error
	writeErr  error
}

func newSimDevice() *simDevice {
	return &simDevice{registers: map[string][]byte{}}
}

func simKey(addr, class, op byte, req []byte) string {
	return fmt.Sprintf("%d:%02x/%02x/%x", addr, class, op, req)
}

func (s *simDevice) Query(class, op byte, request []byte) ([]byte, error) {
	return s.QueryAddress(0, class, op, request)
}

func (s *simDevice) QueryAddress(address, class, op byte, request []byte) ([]byte, error) {
	s.reads = append(s.reads, Query{Address: address, Class: class, Op: op, Request: append([]byte(nil), request...)})
	if s.readErr != nil {
		return nil, s.readErr
	}
	if payload, ok := s.registers[simKey(address, class, op, request)]; ok {
		return append([]byte(nil), payload...), nil
	}
	if payload, ok := s.registers[simKey(address, class, op, nil)]; ok {
		return append([]byte(nil), payload...), nil
	}
	return nil, fmt.Errorf("missing simulated register %s", simKey(address, class, op, request))
}

func (s *simDevice) WriteCommand(address, class, op byte, payload []byte) error {
	s.writes = append(s.writes, Command{Address: address, Class: class, Op: op, Payload: append([]byte(nil), payload...)})
	if s.writeErr != nil {
		return s.writeErr
	}
	s.registers[simKey(address, class, op, nil)] = append([]byte(nil), payload...)
	return nil
}

func TestWriteEligibleSafetyInvariants(t *testing.T) {
	strictCount, externalIntCount := 0, 0
	for _, name := range Names() {
		p, _ := Lookup(name)
		strictErr := WriteEligible(p)
		extOpts := WriteOptions{}
		if p.Kind() == KindInteger {
			if _, _, ok := p.IntBounds(); !ok {
				extOpts.AllowedIntegers = []int64{1}
			}
		}
		extErr := WriteEligibleWithOptions(p, extOpts)
		if strictErr == nil {
			strictCount++
		} else if !errors.Is(strictErr, ErrUnsupported) {
			t.Fatalf("%s: strict WriteEligible error %v is not ErrUnsupported", name, strictErr)
		}
		if extErr != nil {
			if !errors.Is(extErr, ErrUnsupported) {
				t.Fatalf("%s: ext WriteEligible error %v is not ErrUnsupported", name, extErr)
			}
			continue
		}
		if strictErr != nil {
			externalIntCount++
		}
		// Invariants for every write-eligible property (strict or external bounds).
		if p.NeedsConfigMode {
			t.Fatalf("%s: write-eligible with NeedsConfigMode=true", name)
		}
		if Sensitive(name) || WriteDenied(name) {
			t.Fatalf("%s: sensitive or denied property is write-eligible", name)
		}
		if p.Kind() != KindBool && p.Kind() != KindEnum && p.Kind() != KindInteger {
			t.Fatalf("%s: non-scalar kind %v is write-eligible", name, p.Kind())
		}
		if Eligible(p) != nil {
			t.Fatalf("%s: write-eligible without read eligibility", name)
		}
		writeOps := 0
		for _, op := range p.Write {
			switch op.Kind {
			case "gnpWrite":
				writeOps++
				w := op.GNPWrite
				if w == nil || (w.Command != classConfig && w.Command != classVideo) {
					t.Fatalf("%s: write-eligible sends disallowed class %+v", name, w)
				}
				if !allowedAddress(w.Address) {
					t.Fatalf("%s: write-eligible uses disallowed address %v", name, w.Address)
				}
			case "gnpRead":
				r := op.GNPRead
				if r == nil || (r.Command != classConfig && r.Command != classVideo) {
					t.Fatalf("%s: write-eligible RMW reads disallowed class %+v", name, r)
				}
			case "assign", "assignIf", "bitmaskInsert":
			default:
				t.Fatalf("%s: write-eligible uses disallowed op %q", name, op.Kind)
			}
		}
		if writeOps != 1 {
			t.Fatalf("%s: write-eligible has %d gnpWrite ops, want 1", name, writeOps)
		}
	}
	t.Logf("WriteEligible strict=%d, additional catalog-bounded ints=%d (of %d total)", strictCount, externalIntCount, len(Names()))
	if strictCount < 150 {
		t.Fatalf("unexpectedly low strict WriteEligible count: %d", strictCount)
	}

	// Explicit denylist & safety assertions: none of these may EVER be write-eligible.
	mustReject := []string{
		// Config-mode & mode-switching / disconnecting properties
		"usbDeviceType",
		"dectEnvMode",
		"eHookProtocol",
		"terminationSwitch",
		"communicationProtocol",
		"hidDevice",
		"sharedDeviceMode",
		"publicModeEnabled",
		"radioPower",
		"softphoneIntegrationEnabled",
		"audioTypeHardphoneInConfigMode",
		"fieldOfView2InConfigMode",
		"zoomMode2InConfigMode",
		// Firmware, reset, reboot, pairing, admin, network, status, devInfo classes
		"firmwareUpgradeLock",
		"firmwareUpdateFromFile",
		"firmwareUpdateVersion",
		"factoryDefault",
		"factoryDefaultBt",
		"reboot",
		"getRebootPermission",
		"automaticAudioDetection",
		"voiceAssistantLock",
		"busyStatePresence",
		"standbyModeEnabled",
		"networkEthernetEnabled",
		"networkRemoteManagementEnabled",
		"jabraPlusRemoteManagementEnabled",
		"wifiEnabled",
		"bluetoothLowEnergy",
		"autoPairingEnabled",
		"easyPairingEnabled",
		"overTheAirPairingEnabled",
		// Languages & internal calibration
		"currentLanguage",
		"currentLanguageCode",
		"currentVoiceLanguage",
		"ancCalibrationBalance",
		"ancCalibrationLevel",
		"ancPersonalizationComplete",
		// Multi-write camera defaults
		"autoWhiteBalanceEnabledDefault",
		"imageBrightnessDefault",
		"whiteBalanceDefault",
		// Free text, objects, arrays, unbounded ints without external bounds
		"bluetoothName",
		"deviceName",
		"equalizerConfig",
		"ancSoundModeLoop",
		"roomCapacity",
		"cameraZoom",
		"cameraPan",
		"cameraTilt",
		"imageBrightness",
	}
	for _, name := range mustReject {
		p, ok := Lookup(name)
		if !ok {
			t.Fatalf("expected property %s to exist in properties.json", name)
		}
		if err := WriteEligible(p); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s: WriteEligible = %v, want ErrUnsupported", name, err)
		}
	}
}

func TestWriteEveryEligiblePropertyRoundTrip(t *testing.T) {
	tested := 0
	for _, name := range Names() {
		p, _ := Lookup(name)
		if WriteEligible(p) != nil {
			continue
		}
		tested++
		first, ok := FirstQuery(p)
		if !ok {
			t.Fatalf("%s: FirstQuery returned false for write-eligible property", name)
		}
		var validValues []any
		var invalidValues []any
		switch p.Kind() {
		case KindBool:
			validValues = []any{false, true}
			invalidValues = []any{"true", 1, nil}
		case KindEnum:
			for _, v := range p.EnumValues() {
				validValues = append(validValues, v)
			}
			invalidValues = []any{"__nonexistent_enum_value__", true, 42}
		case KindInteger:
			lo, hi, ok := p.IntBounds()
			if !ok {
				t.Fatalf("%s: KindInteger write-eligible without IntBounds", name)
			}
			validValues = []any{lo, hi}
			mid := lo + (hi-lo)/2
			if mid != lo && mid != hi {
				validValues = append(validValues, mid)
			}
			invalidValues = []any{lo - 1, hi + 1, "1", true, 1.5}
		}

		// Invalid values must fail validation before sending any read or write.
		for _, bad := range invalidValues {
			dev := newSimDevice()
			if _, err := Write(dev, p, bad, WriteOptions{}); !errors.Is(err, ErrValue) {
				t.Fatalf("%s: Write(%#v) = %v, want ErrValue", name, bad, err)
			}
			if len(dev.reads) != 0 || len(dev.writes) != 0 {
				t.Fatalf("%s: invalid Write(%#v) sent reads=%d writes=%d", name, bad, len(dev.reads), len(dev.writes))
			}
		}

		// Every valid value must encode cleanly and round-trip through Read.
		for _, want := range validValues {
			dev := newSimDevice()
			// Seed initial register bytes for RMW definitions.
			dev.registers[simKey(first.Address, first.Class, first.Op, first.Request)] = make([]byte, 16)
			cmd, err := Write(dev, p, want, WriteOptions{})
			if err != nil {
				t.Fatalf("%s: Write(%#v) failed: %v", name, want, err)
			}
			if len(dev.writes) != 1 || cmd.Address != first.Address || cmd.Class != first.Class || cmd.Op != first.Op {
				t.Fatalf("%s: unexpected write command %+v (first=%+v, count=%d)", name, cmd, first, len(dev.writes))
			}

			// Verify round-trip readback.
			// Note: definitions whose read uses a request selector prefix may expect
			// either the full write payload (selector+value) or just the value suffix
			// (e.g. ancAmbienceMode sends [1] and receives [value] without selector,
			// while audioTypeHardphone sends [1] and receives [1, value]).
			// soundMode2 skips 4 header bytes before the preset byte on read.
			candidates := [][]byte{cmd.Payload}
			if len(first.Request) > 0 && len(cmd.Payload) > len(first.Request) && bytes.HasPrefix(cmd.Payload, first.Request) {
				candidates = append(candidates, cmd.Payload[len(first.Request):])
			}
			if name == "soundMode2" && len(cmd.Payload) == 2 {
				candidates = append(candidates, []byte{0, 0, 0, 0, cmd.Payload[1]})
			}
			if name == "hsMotionSensorEcoModeEnabled" || name == "hsMotionSensorAnswerOnPickupEnabled" || name == "hsMotionSensorEnvironmentalModeEnabled" || name == "hsMotionSensorVolumeButtonInvertEnabled" {
				// Device replies with the bitmask byte where mask bits are set when enabled=1.
				mask, enabled := cmd.Payload[0], cmd.Payload[1]
				replyByte := byte(0)
				if enabled != 0 {
					replyByte = mask
				}
				candidates = [][]byte{{replyByte}}
			}

			matched := false
			var lastGot any
			var lastErr error
			for _, replyPayload := range candidates {
				reader := AddressedQuerierFunc(func(addr, class, op byte, req []byte) ([]byte, error) {
					if addr != first.Address || class != first.Class || op != first.Op {
						return nil, fmt.Errorf("unexpected readback %d:%02x/%02x", addr, class, op)
					}
					return replyPayload, nil
				})
				got, err := Read(reader, p)
				if err == nil && ValuesEqual(got, want) {
					matched = true
					break
				}
				lastGot, lastErr = got, err
			}
			if !matched {
				t.Fatalf("%s: round-trip failed for want=%#v (payload=%x): lastGot=%#v lastErr=%v", name, want, cmd.Payload, lastGot, lastErr)
			}
		}
	}
	if tested < 150 {
		t.Fatalf("only tested %d write-eligible properties", tested)
	}
}

func TestWriteReadModifyWritePreservesOtherBits(t *testing.T) {
	t.Run("ancHearThroughMixEnabled preserves upper bits", func(t *testing.T) {
		p := mustLookup(t, "ancHearThroughMixEnabled")
		dev := newSimDevice()
		dev.registers[simKey(0, 0x13, 0xbe, []byte{4})] = []byte{0xae} // bit 0 is 0, upper bits 0xae
		cmd, err := Write(dev, p, true, WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(cmd.Payload, []byte{4, 0xaf}) {
			t.Fatalf("payload = %x, want 04af", cmd.Payload)
		}
		dev.registers[simKey(0, 0x13, 0xbe, []byte{4})] = []byte{0xaf}
		cmd, err = Write(dev, p, false, WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(cmd.Payload, []byte{4, 0xae}) {
			t.Fatalf("payload = %x, want 04ae", cmd.Payload)
		}
	})

	t.Run("touchSensorMuteFeatureEnabled preserves volume bit", func(t *testing.T) {
		p := mustLookup(t, "touchSensorMuteFeatureEnabled")
		dev := newSimDevice()
		dev.registers[simKey(0, 0x13, 0x35, nil)] = []byte{0x02} // bit 1 (volume) set
		cmd, err := Write(dev, p, true, WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(cmd.Payload, []byte{0x03}) {
			t.Fatalf("payload = %x, want 03", cmd.Payload)
		}
	})

	t.Run("whiteNoiseLevelSoftphone preserves deskphone and mobile levels", func(t *testing.T) {
		p := mustLookup(t, "whiteNoiseLevelSoftphone")
		dev := newSimDevice()
		dev.registers[simKey(0, 0x13, 0x44, nil)] = []byte{1, 4, 7}
		cmd, err := Write(dev, p, 5, WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(cmd.Payload, []byte{5, 4, 7}) {
			t.Fatalf("payload = %x, want 050407", cmd.Payload)
		}
	})

	t.Run("autoWhiteBalanceEnabled preserves temperature value on address 2", func(t *testing.T) {
		p := mustLookup(t, "autoWhiteBalanceEnabled")
		dev := newSimDevice()
		// value=4500 (0x1194 LE -> 94 11), auto=0
		dev.registers[simKey(2, 0x26, 0x16, nil)] = []byte{0x94, 0x11, 0x00}
		cmd, err := Write(dev, p, true, WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if cmd.Address != 2 || cmd.Class != 0x26 || cmd.Op != 0x16 || !bytes.Equal(cmd.Payload, []byte{0x94, 0x11, 0x01}) {
			t.Fatalf("cmd = %+v, want addr=2 26/16 941101", cmd)
		}
	})
}

func TestWriteExternalIntegerBounds(t *testing.T) {
	roomCap := mustLookup(t, "roomCapacity")
	if err := WriteEligible(roomCap); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unbounded roomCapacity WriteEligible = %v, want ErrUnsupported", err)
	}
	opts := WriteOptions{AllowedIntegers: []int64{0, 5, 10, 20}}
	if err := WriteEligibleWithOptions(roomCap, opts); err != nil {
		t.Fatalf("bounded roomCapacity WriteEligibleWithOptions = %v", err)
	}
	dev := newSimDevice()
	cmd, err := Write(dev, roomCap, 10, opts)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Address != 0 || cmd.Class != 0x13 || cmd.Op != 0xc4 || !bytes.Equal(cmd.Payload, []byte{0x0a, 0x00}) {
		t.Fatalf("roomCapacity cmd = %+v", cmd)
	}
	if _, err := Write(dev, roomCap, 7, opts); !errors.Is(err, ErrValue) {
		t.Fatalf("unlisted roomCapacity 7 = %v, want ErrValue", err)
	}

	// Catalog AllowedIntegers outside properties.json min/max must be rejected.
	ancLevel := mustLookup(t, "ancLevel")
	if err := WriteEligibleWithOptions(ancLevel, WriteOptions{AllowedIntegers: []int64{0, 300}}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("out-of-bounds AllowedIntegers = %v, want ErrUnsupported", err)
	}

	// Camera zoom on class 0x26 address 2 with external bounds.
	camZoom := mustLookup(t, "cameraZoom")
	zoomOpts := WriteOptions{AllowedIntegers: []int64{100, 200, 300}}
	cmd, err = Write(dev, camZoom, 200, zoomOpts)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Address != 2 || cmd.Class != 0x26 || cmd.Op != 0x19 || !bytes.Equal(cmd.Payload, []byte{0xc8, 0x00}) {
		t.Fatalf("cameraZoom cmd = %+v", cmd)
	}
}

func TestWriteCameraAndMultiAddressCommands(t *testing.T) {
	tests := []struct {
		name    string
		value   any
		addr    byte
		class   byte
		op      byte
		payload []byte
	}{
		{"hdrEnabled", true, 2, 0x26, 0x0a, []byte{1}},
		{"runtimeZoomMode", "intelligentZoom", 0, 0x26, 0x0b, []byte{1}},
		{"runtimeZoomMode2", "activeSpeaker", 2, 0x26, 0x0b, []byte{2}},
		{"whiteboardZoomEnabled", true, 2, 0x26, 0x18, []byte{1}},
		{"activeRoomBoundariesEnabled", true, 2, 0x26, 0x34, []byte{0x58, 0x02, 0x58, 0x02}},
		{"activeRoomBoundariesEnabled", false, 2, 0x26, 0x34, []byte{0x00, 0x00, 0x00, 0x00}},
		{"baseSmartRingerEnabled", true, 1, 0x13, 0xda, []byte{1}},
		{"controllerRingerVolume", 2, 3, 0x13, 0x03, []byte{0, 2}},
		{"secondaryDeviceVoicePrompts", "tones", 4, 0x13, 0x3a, []byte{0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dev := newSimDevice()
			cmd, err := Write(dev, mustLookup(t, tc.name), tc.value, WriteOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := Command{Address: tc.addr, Class: tc.class, Op: tc.op, Payload: tc.payload}
			if !reflect.DeepEqual(cmd, want) {
				t.Fatalf("cmd = %+v, want %+v", cmd, want)
			}
		})
	}
}

func TestNumberEncodeRangeChecks(t *testing.T) {
	u8 := ByteConverter{Kind: "number", Number: &NumberConverter{SizeByte: 1, LittleEndian: true, Signed: false}}
	if _, err := u8.encode(int64(-1)); !errors.Is(err, ErrValue) {
		t.Fatalf("u8(-1) = %v, want ErrValue", err)
	}
	if _, err := u8.encode(int64(256)); !errors.Is(err, ErrValue) {
		t.Fatalf("u8(256) = %v, want ErrValue", err)
	}
	s8 := ByteConverter{Kind: "number", Number: &NumberConverter{SizeByte: 1, LittleEndian: true, Signed: true}}
	if _, err := s8.encode(int64(-129)); !errors.Is(err, ErrValue) {
		t.Fatalf("s8(-129) = %v, want ErrValue", err)
	}
	if _, err := s8.encode(int64(128)); !errors.Is(err, ErrValue) {
		t.Fatalf("s8(128) = %v, want ErrValue", err)
	}
	if got, err := s8.encode(int64(-128)); err != nil || !bytes.Equal(got, []byte{0x80}) {
		t.Fatalf("s8(-128) = %x, %v", got, err)
	}
}

func FuzzWrite(f *testing.F) {
	names := []string{
		"earcupMicsEnabled",
		"ancHearThroughMixEnabled",
		"ancLevel",
		"ringerVolume",
		"audioTypeHardphone",
		"24HourFormat",
		"boomArmRotateInCallAction",
		"whiteNoiseLevelSoftphone",
		"hdrEnabled",
		"runtimeZoomMode2",
		"whiteboardZoomEnabled",
		"autoWhiteBalanceEnabled",
		"activeRoomBoundariesEnabled",
		"usbDeviceType",
		"currentLanguage",
	}
	f.Add(0, byte(0), int64(0), "", []byte{0x00, 0x00, 0x00, 0x00})
	f.Add(1, byte(1), int64(1), "true", []byte{0xff})
	f.Add(2, byte(2), int64(4), "wideband", []byte{0x01, 0x02, 0x03})
	f.Add(6, byte(3), int64(0), "mute", []byte{0x03})
	f.Add(8, byte(1), int64(1), "intelligentZoom", []byte{0x01, 0x00, 0x01})
	f.Fuzz(func(t *testing.T, index int, mode byte, intVal int64, strVal string, rmwReply []byte) {
		name := names[((index%len(names))+len(names))%len(names)]
		p, ok := Lookup(name)
		if !ok {
			t.Skip()
		}
		var value any
		switch mode % 4 {
		case 0:
			value = intVal%2 != 0
		case 1:
			value = intVal
		case 2:
			value = strVal
		case 3:
			value = nil
		}
		q := AddressedQuerierFunc(func(byte, byte, byte, []byte) ([]byte, error) {
			return rmwReply, nil
		})
		cmd, err := PlanWrite(q, p, value, WriteOptions{})
		if err == nil {
			if WriteEligible(p) != nil {
				t.Fatalf("PlanWrite succeeded for ineligible %s", name)
			}
			if cmd.Class != classConfig && cmd.Class != classVideo {
				t.Fatalf("PlanWrite emitted disallowed class 0x%02x for %s", cmd.Class, name)
			}
			if cmd.Address > 4 {
				t.Fatalf("PlanWrite emitted disallowed address %d for %s", cmd.Address, name)
			}
		}
	})
}
