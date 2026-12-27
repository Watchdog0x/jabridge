package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/headsetvolume"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"golang.org/x/sys/unix"
)

type reportTestAPI struct {
	jabraAPIBridge
	requested chan uint16
}

func (a *reportTestAPI) ListDevices() []ipc.DeviceInfo {
	return []ipc.DeviceInfo{{ID: 7, PID: 0x4052, Name: "PRIVATE_CUSTOM_NAME", Serial: "PRIVATE_SERIAL", Connection: "usb", Selected: true}}
}

func (a *reportTestAPI) DiagnoseDevice(id uint16) ([]ipc.DiagnosticCheck, error) {
	a.requested <- id
	return []ipc.DiagnosticCheck{{Feature: "setting sidetone", State: "FAIL", Detail: "device reply timed out"}}, nil
}

func TestNativeReportUsesServiceAndOmitsPrivateDeviceFields(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "ipc.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	api := &reportTestAPI{requested: make(chan uint16, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		connection, acceptErr := listener.Accept()
		if acceptErr == nil {
			ipc.HandleConnection(connection, api)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	writeNativeDiagnostic(&report, client)
	_ = client.Close()
	<-done
	if !strings.Contains(report.String(), "4052") || !strings.Contains(report.String(), "FAIL") || strings.Contains(report.String(), "PRIVATE") {
		t.Fatal(report.String())
	}
	select {
	case id := <-api.requested:
		if id != 7 {
			t.Fatal(id)
		}
	default:
		t.Fatal("no native diagnostic requested")
	}
}

func TestBlockedSettingsDoNotBecomePassFromCatalogMetadata(t *testing.T) {
	device := &jabra_DeviceInfo{productID: 0x4052}
	catalog := &modelcatalog.Capabilities{Properties: map[string]modelcatalog.Property{
		"sidetoneEnabled":            {Name: "sidetoneEnabled"},
		"futureUnimplementedSetting": {Name: "futureUnimplementedSetting"},
	}}
	checks := diagnoseSettings(device, catalog, false)
	states := map[string]string{}
	for _, check := range checks {
		states[check.Feature] = check.State
		if check.State == "PASS" {
			t.Fatal("catalog metadata passed as a hardware read")
		}
	}
	if states["setting sidetone"] != "BLOCKED" || states["catalog property futureUnimplementedSetting"] != "NOT COVERED" {
		t.Fatal(states)
	}
}

func TestUnknownModelAndTransportDoNotInventIndividualSettings(t *testing.T) {
	checks := diagnoseSettings(&jabra_DeviceInfo{productID: 0x0422}, nil, false)
	if len(checks) != 1 || checks[0].Feature != "setting discovery" || checks[0].State != "BLOCKED" {
		t.Fatalf("checks = %#v", checks)
	}
}

func TestProtocolFailuresAreUsefulWithoutRawData(t *testing.T) {
	if got := protocolDiagnosticError(fmt.Errorf("invalid battery capacity 230 serial=PRIVATE")); got != "response format/value rejected by native decoder" {
		t.Fatal(got)
	}
	if got := safeFirmwareDiagnostic("PRIVATE_SERIAL"); got != "version format unrecognized" {
		t.Fatal(got)
	}
	_, err := headsetvolume.Inspect(nil)
	if got := protocolDiagnosticError(fmt.Errorf("PRIVATE_PATH: %w", err)); got != "not the validated Evolve2 30 SE USB firmware" {
		t.Fatal("descriptor rejection was hidden or leaked its wrapper", got)
	}
}

func TestPairingAccessCheckExplainsPolicyWithoutIO(t *testing.T) {
	for _, pid := range []uint16{0x24c7, 0x24c8, 0x24c9, 0x24ca, 0x24e9, 0x2e50, 0x2e51, 0x2e56, 0x2e57, 0xffff} {
		device := &jabra_DeviceInfo{productID: pid, isDongle: true}
		before := *device
		check, ok := pairingAccessCheck(device)
		if !ok || check.Feature != "pairing access" || check.State != "INFO" || !strings.Contains(check.Detail, "Policy check only; no device query sent.") {
			t.Fatal(pid, check)
		}
		if !reflect.DeepEqual(*device, before) {
			t.Fatal("policy check changed device", pid)
		}
		enabled := pid == 0x24c7 || pid == 0x24c8 || pid == 0x24c9 || pid == 0x2e50 || pid == 0x2e51 || pid == 0x2e56 || pid == 0x2e57
		if enabled != strings.Contains(check.Detail, "are enabled") {
			t.Fatal(pid, check)
		}
		if pid == 0x24c9 && (strings.Contains(check.Detail, "option") || strings.Contains(check.Detail, "opt-in") || !strings.Contains(check.Detail, "Remembered-device changes stay off")) {
			t.Fatal("Link 380c diagnostic lost its current support limits", check)
		}
		if pid == 0x2e56 {
			policy := pairingPolicyFor(device)
			if !policy.Reads || !policy.SearchConnect || policy.RememberedWrites || !strings.Contains(check.Detail, "2e56") || strings.Contains(check.Detail, "preview") || strings.Contains(check.Detail, "option") || strings.Contains(check.Detail, "opt-in") || !strings.Contains(check.Detail, "Remembered-device changes stay off") {
				t.Fatal(policy, check)
			}
		}
		if pid == 0x2e50 || pid == 0x2e51 {
			policy := pairingPolicyFor(device)
			wantPID := fmt.Sprintf("%04x", pid)
			if !policy.Reads || !policy.SearchConnect || !policy.BoundSearch || policy.Wire != searchWireDualMode || policy.RememberedWrites || policy.ForgetWrites || !strings.Contains(check.Detail, wantPID) || strings.Contains(check.Detail, "preview") || strings.Contains(check.Detail, "option") || strings.Contains(check.Detail, "opt-in") || !strings.Contains(check.Detail, "Remembered device changes stay off") {
				t.Fatal(policy, check)
			}
		}
	}
	for _, device := range []*jabra_DeviceInfo{nil, {}, {productID: 0x2e50}, {productID: 0x2e51}, {productID: 0x2e56}} {
		if _, ok := pairingAccessCheck(device); ok {
			t.Fatal("non-dongle received pairing row")
		}
	}
}

func TestDiagnosticClosingChecksKeepHardwareLimits(t *testing.T) {
	checks := diagnosticClosingChecks(&jabra_DeviceInfo{isDongle: true, productID: 0x2e56})
	var features []string
	for _, check := range checks {
		features = append(features, check.Feature)
		if check.Feature != "pairing access" && check.State != "NOT TESTED" {
			t.Fatal(check)
		}
	}
	if len(checks) != 8 {
		t.Fatal(checks)
	}
	for _, feature := range []string{"pairing access", "setting writes and read-back", "pairing/reset", "firmware installation/recovery", "microphone and speaker audio quality", "button/wheel behavior", "meeting-app call control", "USB reconnect and power cycle"} {
		if !slices.Contains(features, feature) {
			t.Fatal("missing original diagnostic limit", feature)
		}
	}
	if got := diagnosticClosingChecks(&jabra_DeviceInfo{}); len(got) != 7 {
		t.Fatal(got)
	}
}

type pairingPolicyReportAPI struct {
	jabraAPIBridge
	includePolicy bool
}

func (*pairingPolicyReportAPI) ListDevices() []ipc.DeviceInfo {
	return []ipc.DeviceInfo{{ID: 7, PID: 0x2e56, IsDongle: true, Connection: "usb", Selected: true}}
}
func (a *pairingPolicyReportAPI) DiagnoseDevice(uint16) ([]ipc.DiagnosticCheck, error) {
	checks := diagnosticClosingChecks(&jabra_DeviceInfo{isDongle: true, productID: 0x2e56})
	if !a.includePolicy {
		checks = checks[1:]
	}
	return checks, nil
}
func TestNativeReportShowsPairingPolicyWithoutChangingNextSteps(t *testing.T) {
	var reports []string
	for _, includePolicy := range []bool{false, true} {
		client := policyIPCClient(t, &pairingPolicyReportAPI{includePolicy: includePolicy})
		var report bytes.Buffer
		writeNativeDiagnostic(&report, client)
		reports = append(reports, report.String())
	}
	if !strings.Contains(reports[1], "pairing access") || !strings.Contains(reports[1], "Remembered-device changes stay off") || strings.Contains(reports[0], "pairing access") {
		t.Fatal(reports)
	}
	if !slices.Equal(reportNextSteps(reports[0]), reportNextSteps(reports[1])) {
		t.Fatal("policy row changed health advice", reports)
	}
}

func TestDiagnoseDeviceEmptyCatalogVideoProbe(t *testing.T) {
	port := filepath.Join(t.TempDir(), "usb")
	if err := os.Mkdir(port, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"idVendor": "0b0e", "idProduct": "3020", "busnum": "1", "devnum": "3", "serial": "PANACAST20_TEST"} {
		if err := os.WriteFile(filepath.Join(port, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}

	oldParent, oldOpen, oldFind := controlUSBParent, openHidrawRaw, findHidrawPathsForDevice
	oldCache := deviceModelCache
	var handlers sync.WaitGroup
	t.Cleanup(func() {
		handlers.Wait()
		controlUSBParent, openHidrawRaw, findHidrawPathsForDevice = oldParent, oldOpen, oldFind
		deviceModelCache = oldCache
	})

	var (
		mu         sync.Mutex
		writeSeen  bool
		probeAllKO bool
	)
	deviceModelCache = map[string]modelCacheEntry{
		"3020:09-10:4.2.9": {
			capabilities: &modelcatalog.Capabilities{
				ProductName:          "Jabra PanaCast 20",
				DeviceType:           "Video",
				PID:                  0x3020,
				Variant:              "09-10",
				Firmware:             "4.2.9",
				DeviceFirmware:       "4.2.9",
				ExactFirmwareProfile: true,
				Properties:           map[string]modelcatalog.Property{},
			},
		},
	}
	controlUSBParent = func(string) (string, error) { return port, nil }
	findHidrawPathsForDevice = func(*jabra_DeviceInfo) []string { return []string{"fixture-panacast20"} }
	openHidrawRaw = func(path string, _ *controlPermit) (*hidrawConn, error) {
		mu.Lock()
		transportKO := probeAllKO
		mu.Unlock()
		if transportKO {
			return nil, errors.New("hidraw read: no such device")
		}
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
				if flags == gnpFlagCmd {
					writeSeen = true
				}
				mu.Unlock()
				reply := make([]byte, 64)
				reply[0], reply[1], reply[2], reply[3] = gnpReportID, 0, dst, seq
				switch {
				case class == gnpClassDevInfo && op == gnpOpFirmwareVer:
					ver := "4.2.9"
					reply[4], reply[5], reply[6], reply[7] = byte(0xc0|(7+len(ver))), class, op, byte(len(ver))
					copy(reply[8:], ver)
				case class == 0x26 && op == 0x0b && (dst == 8 || dst == 2):
					// runtimeZoomMode (addr 8) / runtimeZoomMode2 (addr 2) -> intelligentZoom (1)
					reply[4], reply[5], reply[6], reply[7] = 0xc7, class, op, 1
				case class == gnpClassConfig && op == 0xa6 && dst == 8:
					// zoomMode (addr 8) -> intelligentZoom (1)
					reply[4], reply[5], reply[6], reply[7] = 0xc7, class, op, 1
				case class == 0x26 && op == 0x0a && dst == 2:
					// hdrEnabled (addr 2) -> On (1)
					reply[4], reply[5], reply[6], reply[7] = 0xc7, class, op, 1
				case class == 0x26 && op == 0x03 && dst == 2:
					// imageBrightness (addr 2) -> 128 (proves >3 consecutive clean GNP NAKs do NOT trip breaker)
					reply[4], reply[5], reply[6], reply[7], reply[8] = 0xc8, class, op, 0x80, 0x00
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

	cam := &jabra_DeviceInfo{
		deviceID:            0,
		instance:            "panacast20",
		vendorID:            jabraVendorID,
		productID:           0x3020,
		deviceName:          "Jabra PanaCast 20",
		deviceConnection:    deviceConnectionType_USB,
		usbDevicePath:       port,
		hidrawPath:          "fixture-panacast20",
		serialNumber:        "PANACAST20_TEST",
		variantType:         "09-10",
		firmwareVersion:     "4.2.9",
		gnpDestination:      8,
		gnpDestinationKnown: true,
		featureFlags:        &featureFlags{},
	}
	withDeviceState(t, devices{0: cam}, -1, 0)

	checks, err := (&jabraAPIBridge{}).DiagnoseDevice(0)
	if err != nil {
		t.Fatalf("DiagnoseDevice failed: %v", err)
	}
	if writeSeen {
		t.Fatal("DiagnoseDevice sent a write command during read-only camera probe")
	}
	byFeature := map[string]ipc.DiagnosticCheck{}
	for _, check := range checks {
		byFeature[check.Feature] = check
	}
	for _, want := range []struct {
		feature string
		substrs []string
	}{
		{"setting runtime-zoom-mode", []string{"intelligentZoom", "query=26/0b address=8"}},
		{"setting zoom-mode-in-config-mode", []string{"intelligentZoom", "query=13/a6 address=8"}},
		{"setting hdr-enabled", []string{"On", "query=26/0a address=2"}},
		{"setting runtime-zoom-mode2", []string{"intelligentZoom", "query=26/0b address=2"}},
		{"setting image-brightness", []string{"128", "query=26/03 address=2"}},
	} {
		check, ok := byFeature[want.feature]
		if !ok || check.State != "PASS" {
			t.Fatalf("%s = %+v, want PASS", want.feature, check)
		}
		for _, sub := range want.substrs {
			if !strings.Contains(check.Detail, sub) {
				t.Fatalf("%s detail %q missing %q", want.feature, check.Detail, sub)
			}
		}
	}

	// Unresponsive empty-catalog Video device trips the 3-failure breaker cleanly.
	mu.Lock()
	probeAllKO = true
	mu.Unlock()
	checksKO, err := (&jabraAPIBridge{}).DiagnoseDevice(0)
	if err != nil {
		t.Fatalf("DiagnoseDevice unresponsive camera failed: %v", err)
	}
	failCount, notTestedCount := 0, 0
	for _, check := range checksKO {
		if !strings.HasPrefix(check.Feature, "setting ") {
			continue
		}
		switch check.State {
		case "FAIL":
			failCount++
		case "NOT TESTED":
			notTestedCount++
		}
	}
	if failCount != 3 || notTestedCount == 0 {
		t.Fatalf("expected 3 FAIL and remaining NOT TESTED from 3-failure breaker, got fail=%d notTested=%d", failCount, notTestedCount)
	}
}
