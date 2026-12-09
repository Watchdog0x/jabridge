package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
)

type editorTestAPI struct {
	jabraAPIBridge
	mu       sync.Mutex
	value    string
	instance string
}

func (a *editorTestAPI) ListDevices() []ipc.DeviceInfo {
	return []ipc.DeviceInfo{{ID: 1, PID: 0x4052, Name: "Simulated headset", Connection: "usb", Selected: true, Firmware: "1.2.3"}}
}
func (a *editorTestAPI) GetFeatures() ipc.FeatureInfo           { return ipc.FeatureInfo{} }
func (a *editorTestAPI) GetPairingList() []ipc.PairedDeviceInfo { return nil }
func (a *editorTestAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return []ipc.SettingInfo{
		{Device: "headset", Key: "mute-button", Label: "Mute button", Value: "Mute", Kind: "choice", Editable: true, Choices: []string{"Busylight", "Call handling", "Mute", "Push to talk", "Speed dial", "None"}, Help: "Choose what this button does.", Target: &ipc.SettingTarget{ID: 1, Instance: a.instance}},
		{Device: "headset", Key: "device-name", Label: "Device name", Value: a.value, Kind: "text", Editable: true, MaxBytes: 32, Target: &ipc.SettingTarget{ID: 1, Instance: a.instance}},
	}, nil
}
func (a *editorTestAPI) SetSettingTarget(device, key, value string, target ipc.SettingTarget, previous string) (ipc.SettingInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if device != "headset" || target.ID != 1 || target.Instance != a.instance {
		return ipc.SettingInfo{}, errors.New("device changed")
	}
	if key == "device-name" {
		if previous != a.value {
			return ipc.SettingInfo{}, errors.New("setting changed")
		}
		a.value = value
	}
	return ipc.SettingInfo{Device: device, Key: key, Value: value, Target: &target}, nil
}

func TestBoundSettingIPCGuardsPreviousValueAndAttachment(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "editor.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	api := &editorTestAPI{value: "Original", instance: strings.Repeat("a", 32)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err == nil {
			ipc.HandleConnection(conn, api)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(); <-done }()
	params := map[string]any{"device": "headset", "key": "device-name", "value": "New name", "previous": "Original", "target": ipc.SettingTarget{ID: 1, Instance: strings.Repeat("a", 32)}}
	var response ipc.SettingInfo
	if err := client.Call(ctx, "settings.set", params, &response); err != nil {
		t.Fatal(err)
	}
	if response.Value != "New name" {
		t.Fatal(response)
	}
	params["value"] = "Overwrite"
	if err := client.Call(ctx, "settings.set", params, &response); err == nil {
		t.Fatal("stale previous value was accepted")
	}
	params["previous"] = "New name"
	api.mu.Lock()
	api.instance = strings.Repeat("b", 32)
	api.mu.Unlock()
	if err := client.Call(ctx, "settings.set", params, &response); err == nil {
		t.Fatal("old attachment was accepted")
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.value != "New name" {
		t.Fatal("rejected edit changed data")
	}
}

type numericIPCSettingsAPI struct{ editorTestAPI }

func (a *numericIPCSettingsAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	target := &ipc.SettingTarget{ID: 1, Instance: a.instance}
	return []ipc.SettingInfo{
		{Device: "headset", Key: "ringer-volume", Label: "Ringer volume", Value: "2", Kind: "text", MaxBytes: 12, Editable: true, Numeric: true, HasBounds: true, Min: 0, Max: 3, Help: "Adjust ringer volume.", Group: "Audio", Target: target},
		{Device: "headset", Key: "sidetone-trim", Label: "Sidetone trim", Value: "-1", Kind: "text", MaxBytes: 12, Editable: true, Numeric: true, HasBounds: true, Min: -6, Max: 6, Target: target},
		{Device: "headset", Key: "language-id", Label: "Language ID", Value: "1033", Kind: "text", MaxBytes: 12, Editable: false, Numeric: true, Target: target},
		{Device: "headset", Key: "device-name", Label: "Device name", Value: "Desk", Kind: "text", MaxBytes: 32, Editable: true, Target: target},
	}, nil
}

func TestIPCSettingsListPreservesNumericMetadata(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "numeric-ipc.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	api := &numericIPCSettingsAPI{editorTestAPI: editorTestAPI{value: "Desk", instance: strings.Repeat("a", 32)}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if conn, err := listener.Accept(); err == nil {
			ipc.HandleConnection(conn, api)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(); <-done }()

	var listed []ipc.SettingInfo
	if err := client.Call(ctx, "settings.list", map[string]string{"device": "headset"}, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 4 {
		t.Fatalf("got %d settings, want 4", len(listed))
	}
	if !listed[0].Numeric || !listed[0].HasBounds || listed[0].Min != 0 || listed[0].Max != 3 {
		t.Fatalf("bounded zero-min numeric lost over IPC: %+v", listed[0])
	}
	if !listed[1].Numeric || !listed[1].HasBounds || listed[1].Min != -6 || listed[1].Max != 6 {
		t.Fatalf("negative-bound numeric lost over IPC: %+v", listed[1])
	}
	if !listed[2].Numeric || listed[2].HasBounds || listed[2].Min != 0 || listed[2].Max != 0 {
		t.Fatalf("unbounded numeric distorted over IPC: %+v", listed[2])
	}
	if listed[3].Numeric || listed[3].HasBounds || listed[3].Min != 0 || listed[3].Max != 0 {
		t.Fatalf("plain text setting unexpectedly marked numeric: %+v", listed[3])
	}
}

// Optional developer-only IPC fixture for exercising the real TUI process.
// The client must run with JABRIDGE_HISTORY=off; no real hardware is used.
func TestEditorManualHarness(t *testing.T) {
	socket := os.Getenv("JABRIDGE_TEST_EDITOR_SOCKET")
	if socket == "" {
		t.Skip("manual TUI fixture not requested")
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() { <-ctx.Done(); _ = listener.Close() }()
	var api ipc.API = &editorTestAPI{value: "Demo headset", instance: strings.Repeat("a", 32)}
	if os.Getenv("JABRIDGE_TEST_CONTROLLER") == "1" {
		api = &controllerEditorTestAPI{editorTestAPI: editorTestAPI{value: "Demo controller", instance: strings.Repeat("a", 32)}}
	}
	bus := ipc.NewEventBus()
	t.Log("Simulated headset IPC ready")
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			t.Fatal(err)
		}
		go ipc.HandleConnectionWithBus(conn, api, bus, time.Minute)
	}
}
