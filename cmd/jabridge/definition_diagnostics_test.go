package main

import (
	"strings"
	"testing"

	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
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
	if states["setting bluetooth-mac-address"] != "" {
		t.Fatal("identifying property was probed")
	}
}
