package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
)

func TestDirectSettingsListShowsBoolAndTextDetailsWithoutChangingValueLines(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "settings-output")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	oldOutput := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = oldOutput }()
	values := []deviceSettingValue{
		{Boolean: &boolSettingValue{Definition: boolSettingDefinition{Key: "sidetone", Help: "Hear your own voice."}, Value: true, Editable: true, Catalog: settingCatalogMetadata{Group: "Audio", Restart: restartFlag(true)}}},
		{Text: &textSettingValue{Definition: textSettingDefinition{Key: "name", Help: "Name shown to other devices."}, Value: "My Name", Catalog: settingCatalogMetadata{Group: "General"}}},
	}
	printSettingValues("headset", &jabra_DeviceInfo{}, values)
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"  headset.sidetone = on  (editable)\n",
		"  headset.name = \"My Name\"  (read only; set a quoted name with the command below)\n",
		"    Group: Audio\n", "    Hear your own voice.\n", "    Name shown to other devices.\n",
		"    Jabra's model data says this change restarts the device.\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
}

type numericServiceCLIAPI struct{ cliOwnerTestAPI }

func (a *numericServiceCLIAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	return []ipc.SettingInfo{
		ipcSettingInfo("headset", deviceSettingValue{Text: &textSettingValue{
			Definition: textSettingDefinition{Key: "ringer-volume", Label: "Ringer volume", Numeric: true, HasBounds: true, Min: 0, Max: 3, MaxBytes: 12, Writable: true, Help: "Adjust ringer loudness."},
			Value:      "2",
			Editable:   true,
			Catalog:    settingCatalogMetadata{Group: "Audio"},
		}}),
		ipcSettingInfo("headset", deviceSettingValue{Text: &textSettingValue{
			Definition: textSettingDefinition{Key: "gain-trim", Label: "Gain trim", Numeric: true, HasBounds: true, Min: -6, Max: 6, MaxBytes: 12, Writable: true},
			Value:      "-2",
			Editable:   true,
		}}),
		ipcSettingInfo("headset", deviceSettingValue{Text: &textSettingValue{
			Definition: textSettingDefinition{Key: "current-language", Label: "Current language", Numeric: true, MaxBytes: 12},
			Value:      "1033",
			Editable:   false,
		}}),
		ipcSettingInfo("headset", deviceSettingValue{Text: &textSettingValue{
			Definition: textSettingDefinition{Key: "name", Label: "Name", MaxBytes: 32, Help: "Name shown to other devices."},
			Value:      "My Name",
		}}),
	}, nil
}

func TestSettingsCLIServiceShowsNumericRangeMetadata(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "numeric.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if conn, err := listener.Accept(); err == nil {
			ipc.HandleConnection(conn, &numericServiceCLIAPI{})
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(); <-done }()

	var out bytes.Buffer
	if err := runServiceCLI(client, []string{"settings"}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"  headset.ringer-volume = 2 (editable; integer 0..3)\n",
		"  headset.gain-trim = -2 (editable; integer -6..6)\n",
		"  headset.current-language = 1033 (read only; integer)\n",
		"  headset.name = My Name (read only)\n",
		"    Group: Audio\n",
		"    Adjust ringer loudness.\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func TestIPCSettingInfoPropagatesNumericBounds(t *testing.T) {
	bounded := ipcSettingInfo("headset", deviceSettingValue{Text: &textSettingValue{
		Definition: textSettingDefinition{Key: "ringer-volume", Label: "Ringer volume", MaxBytes: 12, Numeric: true, HasBounds: true, Min: 0, Max: 10, Writable: true},
		Value:      "4",
		Editable:   true,
	}})
	if bounded.Kind != "text" || !bounded.Numeric || !bounded.HasBounds || bounded.Min != 0 || bounded.Max != 10 || bounded.MaxBytes != 12 {
		t.Fatalf("bounded ipcSettingInfo = %+v", bounded)
	}

	unbounded := ipcSettingInfo("headset", deviceSettingValue{Text: &textSettingValue{
		Definition: textSettingDefinition{Key: "language-id", Label: "Language ID", MaxBytes: 12, Numeric: true},
		Value:      "1033",
	}})
	if !unbounded.Numeric || unbounded.HasBounds || unbounded.Min != 0 || unbounded.Max != 0 {
		t.Fatalf("unbounded ipcSettingInfo = %+v", unbounded)
	}

	plain := ipcSettingInfo("headset", deviceSettingValue{Text: &textSettingValue{
		Definition: textSettingDefinition{Key: "device-name", Label: "Device name", MaxBytes: 32, HasBounds: true, Min: 1, Max: 5},
		Value:      "Desk",
	}})
	if plain.Numeric || plain.HasBounds || plain.Min != 0 || plain.Max != 0 {
		t.Fatalf("plain text setting unexpectedly carried numeric metadata: %+v", plain)
	}
}

func TestIPCGetFeaturesUsesSelectedDevices(t *testing.T) {
	bridge := &jabraAPIBridge{}

	// Non-zero selected dongle and headset merge their features and ignore unselected device 0.
	withDeviceState(t, devices{
		0: {deviceID: 0, deviceName: "Old Dongle", isDongle: true, featureFlags: &featureFlags{remoteMMI: true}},
		2: {deviceID: 2, deviceName: "Selected Dongle", isDongle: true, featureFlags: &featureFlags{pairingList: true}},
		3: {deviceID: 3, deviceName: "Selected Headset", featureFlags: &featureFlags{busyLight: true, musicEqualizer: true}},
	}, 3, 2)
	got := bridge.GetFeatures()
	if !got.PairingList || !got.BusyLight || !got.MusicEQ || got.RemoteMMI {
		t.Fatalf("selected devices features = %+v", got)
	}

	// Single selected headset at non-zero ID when device 0 does not exist.
	withDeviceState(t, devices{
		5: {deviceID: 5, deviceName: "USB Headset", featureFlags: &featureFlags{onHeadDetection: true}},
	}, 5, -1)
	got = bridge.GetFeatures()
	if !got.OnHeadDetect || got.PairingList || got.BusyLight {
		t.Fatalf("non-zero headset features = %+v", got)
	}

	// Fallback to deviceForID(0) when neither headset nor dongle is selected.
	withDeviceState(t, devices{
		0: {deviceID: 0, deviceName: "Legacy Device", featureFlags: &featureFlags{factoryReset: true}},
	}, -1, -1)
	got = bridge.GetFeatures()
	if !got.FactoryReset {
		t.Fatalf("legacy device 0 fallback features = %+v", got)
	}
}
