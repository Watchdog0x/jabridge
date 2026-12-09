package main

import (
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"golang.org/x/sys/unix"
)

func TestDefinitionReadableCatalogPropertiesAreCoveredInDiagnostics(t *testing.T) {
	device := &jabra_DeviceInfo{productID: 0x24db}
	catalog := &modelcatalog.Capabilities{Properties: map[string]modelcatalog.Property{
		"hidDevice":           {Name: "hidDevice"},
		"bluetoothMacAddress": {Name: "bluetoothMacAddress"},
		"sidetoneEnabled":     {Name: "sidetoneEnabled"},
		"equalizerConfig":     {Name: "equalizerConfig"},
	}}
	states := map[string]string{}
	details := map[string]string{}
	for _, check := range diagnoseSettings(device, catalog, true) {
		states[check.Feature] = check.State
		details[check.Feature] = check.Detail
		if check.State == "PASS" {
			t.Fatalf("%s passed without a device", check.Feature)
		}
	}
	if state := states["setting hid-device"]; state != "FAIL" && state != "NOT TESTED" {
		t.Fatalf("setting hid-device = %q; checks %v", state, states)
	}
	if !strings.Contains(details["setting hid-device"], "query=13/79") {
		t.Fatalf("setting hid-device detail = %q", details["setting hid-device"])
	}
	if states["catalog property hidDevice"] != "INFO" {
		t.Fatalf("hidDevice coverage = %q", states["catalog property hidDevice"])
	}
	if states["catalog property bluetoothMacAddress"] != "NOT COVERED" {
		t.Fatalf("identifying property coverage = %q", states["catalog property bluetoothMacAddress"])
	}
	if !strings.Contains(details["catalog property bluetoothMacAddress"], "reason=sensitive property omitted for privacy") {
		t.Fatalf("missing uncovered reason: %q", details["catalog property bluetoothMacAddress"])
	}
	if states["setting bluetooth-mac-address"] != "" {
		t.Fatal("identifying property was probed")
	}
}

func TestKnownDiagnosticMappingsIncludePropdefsAndSkipUnknownOrSensitive(t *testing.T) {
	cases := []struct {
		prop string
		want string
	}{
		{"earcupMicsEnabled", "propdefs:earcup-mics-enabled(rw query=13/ac)"},
		{"zoomModeInConfigMode", "propdefs:zoom-mode-in-config-mode(rw,config-mode query=13/a6)"},
		{"currentLanguage", "propdefs:current-language(ro query=13/08)"},
		{"hdrEnabled", "propdefs:hdr-enabled(rw addr=2 query=26/0a)"},
	}
	for _, tc := range cases {
		got := knownDiagnosticMappings([]string{tc.prop})
		if len(got) != 1 || got[0] != tc.want {
			t.Fatalf("knownDiagnosticMappings(%q) = %v, want [%q]", tc.prop, got, tc.want)
		}
	}
	for _, skipped := range []string{"newFutureProperty", "bluetoothMacAddress"} {
		if got := knownDiagnosticMappings([]string{skipped}); len(got) != 0 {
			t.Fatalf("knownDiagnosticMappings(%q) = %v, want empty", skipped, got)
		}
	}
}

func TestCatalogUncoveredReasonsClassifySkippedProperties(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"bluetoothMacAddress", "sensitive property omitted for privacy"},
		{"ethernetIpv4Address", "sensitive property omitted for privacy"},
		{"mobileDevice1", "sensitive property omitted for privacy"},
		{"factoryDefault", "no read operation"},
		{"nonExistentFutureProperty", "no published property definition"},
	}
	for _, tc := range cases {
		if got := catalogUncoveredReason(tc.name); got != tc.want {
			t.Fatalf("catalogUncoveredReason(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDiagnoseSettingsRedactsDynamicKindStringForPrivacy(t *testing.T) {
	oldOpen := openHidrawRaw
	var handlers sync.WaitGroup
	t.Cleanup(func() {
		openHidrawRaw = oldOpen
		handlers.Wait()
	})

	secretText := "CONFIDENTIAL_DESK_PHONE_911"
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
				dst, seq, class, op := buf[1], buf[3], buf[5], buf[6]
				reply := make([]byte, 64)
				reply[0], reply[1], reply[2], reply[3] = gnpReportID, 0, dst, seq
				if class == gnpClassConfig && op == 0x75 { // idleScreenText (length-prefixed KindString)
					reply[4] = byte(0xc0 | (7 + len(secretText)))
					reply[5], reply[6], reply[7] = class, op, byte(len(secretText))
					copy(reply[8:], secretText)
				} else {
					reply[4], reply[5], reply[6] = 0xc6, 0xfe, 0x01
				}
				if _, writeErr := remote.Write(reply); writeErr != nil {
					return
				}
			}
		}()
		return &hidrawConn{f: host, path: path, reportSize: 64}, nil
	}

	port := t.TempDir()
	_ = os.WriteFile(port+"/idVendor", []byte("0b0e\n"), 0o600)
	dev := &jabra_DeviceInfo{
		deviceID:            0,
		instance:            "privacy-test",
		vendorID:            jabraVendorID,
		productID:           0x1142,
		deviceConnection:    deviceConnectionType_USB,
		usbDevicePath:       port,
		hidrawPath:          "fixture-privacy",
		gnpDestination:      1,
		gnpDestinationKnown: true,
		featureFlags:        &featureFlags{},
	}
	catalog := &modelcatalog.Capabilities{
		PID: 0x1142,
		Properties: map[string]modelcatalog.Property{
			"idleScreenText":      {Name: "idleScreenText", Kind: "String"},
			"ethernetIpv4Address": {Name: "ethernetIpv4Address", Kind: "String"},
			"mobileDevice1":       {Name: "mobileDevice1", Kind: "String"},
		},
	}
	checks := diagnoseSettings(dev, catalog, true)
	foundIdle := false
	for _, check := range checks {
		if strings.Contains(check.Detail, secretText) {
			t.Fatalf("dynamic KindString leaked raw text in diagnostics: %+v", check)
		}
		if check.Feature == "setting idle-screen-text" {
			foundIdle = true
			if check.State != "PASS" || !strings.Contains(check.Detail, "text read; value omitted for privacy") {
				t.Fatalf("setting idle-screen-text = %+v, want redacted PASS", check)
			}
		}
		if check.Feature == "setting ethernet-ipv4-address" || check.Feature == "setting mobile-device1" {
			t.Fatalf("sensitive property %s was probed", check.Feature)
		}
	}
	if !foundIdle {
		t.Fatalf("missing setting idle-screen-text check in %+v", checks)
	}
}
