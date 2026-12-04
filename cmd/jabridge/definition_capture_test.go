package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Watchdog0x/jabridge/internal/propdefs"
)

// sdkValuesFile is the per-device JSON written by the reference run of
// Jabra's official JavaScript SDK (tools outside this repository).
type sdkValuesFile struct {
	SDK    map[string]string `json:"sdk"`
	Device struct {
		Name      string `json:"name"`
		ProductID int    `json:"productId"`
		PIDHex    string `json:"pidHex"`
	} `json:"device"`
	Ident   map[string]json.RawMessage `json:"ident"`
	Catalog *struct {
		Product  string `json:"product"`
		Variant  string `json:"variant"`
		Firmware string `json:"firmware"`
	} `json:"catalog"`
	Values map[string]json.RawMessage `json:"values"`
	Errors map[string]string          `json:"errors"`
}

type capturedExchange struct {
	Class   byte   `json:"class"`
	Op      byte   `json:"op"`
	Request string `json:"request"`
	Reply   string `json:"reply"`
	Error   string `json:"error,omitempty"`
}

type capturedProperty struct {
	Exchanges     []capturedExchange `json:"exchanges"`
	SDK           json.RawMessage    `json:"sdk,omitempty"`
	SDKError      string             `json:"sdkError,omitempty"`
	Jabridge      json.RawMessage    `json:"jabridge,omitempty"`
	JabridgeError string             `json:"jabridgeError,omitempty"`
}

// TestCaptureDefinitionFixture records, on real hardware, the GNP exchanges
// Jabridge makes for every property the official SDK read on the same device,
// and writes them with the SDK's values as a replay fixture for
// internal/propdefs. Run it with the Jabridge service stopped:
//
//	JABRIDGE_DEFINITIONS_CAPTURE=/path/to/sdk-values-0x24db.json go test -run TestCaptureDefinitionFixture -v ./cmd/jabridge/
//
// It reads only; serial numbers and other identifying properties are skipped.
func TestCaptureDefinitionFixture(t *testing.T) {
	source := os.Getenv("JABRIDGE_DEFINITIONS_CAPTURE")
	if source == "" {
		t.Skip("set JABRIDGE_DEFINITIONS_CAPTURE to an SDK values file to record a fixture on real hardware")
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	var sdk sdkValuesFile
	if err := json.Unmarshal(data, &sdk); err != nil {
		t.Fatal(err)
	}
	scanAndAttachDevices()
	refreshDongleChildDevice()
	var device *jabra_DeviceInfo
	for _, candidate := range deviceSnapshots() {
		if int(candidate.productID) == sdk.Device.ProductID {
			device = candidate
		}
	}
	if device == nil {
		t.Fatalf("device %s is not connected or not reachable; stop the Jabridge service and plug the dongle in", sdk.Device.PIDHex)
	}

	names := map[string]bool{}
	for name := range sdk.Values {
		names[name] = true
	}
	for name := range sdk.Errors {
		names[name] = true
	}
	for name := range sdk.Ident {
		if name != "batteryLevel" && name != "deviceName" {
			names[name] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		if !propdefs.Sensitive(name) {
			sorted = append(sorted, name)
		}
	}
	sort.Strings(sorted)

	properties := map[string]capturedProperty{}
	var table []string
	matched, mismatched := 0, 0
	for _, name := range sorted {
		property, ok := propdefs.Lookup(name)
		if !ok {
			continue
		}
		entry := capturedProperty{SDK: sdk.Values[name], SDKError: sdk.Errors[name]}
		if value, exists := sdk.Ident[name]; exists && entry.SDK == nil {
			entry.SDK = value
		}
		transport := definitionDeviceQuery(device)
		recorder := propdefs.QuerierFunc(func(class, op byte, request []byte) ([]byte, error) {
			payload, err := transport(class, op, request)
			exchange := capturedExchange{Class: class, Op: op, Request: hex.EncodeToString(request), Reply: hex.EncodeToString(payload)}
			if err != nil {
				exchange.Error = err.Error()
			}
			entry.Exchanges = append(entry.Exchanges, exchange)
			return payload, err
		})
		value, err := propdefs.Read(recorder, property)
		status := "match"
		switch {
		case err != nil:
			entry.JabridgeError = err.Error()
			status = "jabridge error: " + err.Error()
			if entry.SDKError != "" {
				status = "both failed"
			}
		default:
			encoded, marshalErr := json.Marshal(value)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			entry.Jabridge = encoded
			switch {
			case entry.SDKError != "":
				status = "sdk error: " + entry.SDKError
			case jsonEqual(entry.SDK, encoded):
				matched++
			default:
				mismatched++
				status = "MISMATCH"
			}
		}
		properties[name] = entry
		table = append(table, fmt.Sprintf("%-40s sdk=%-30s jabridge=%-30s %s", name, string(entry.SDK), string(entry.Jabridge), status))
	}

	fixture := map[string]any{
		"device": map[string]string{
			"product": deviceProductName(sdk, device), "pid": sdk.Device.PIDHex,
			"variant": rawString(sdk.Ident["variantCode"]), "firmware": rawString(sdk.Ident["firmwareVersion"]),
		},
		"sdk":        sdk.SDK,
		"properties": properties,
	}
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(encoded)), "serial") {
		t.Fatal("fixture would contain a serial; refusing to write it")
	}
	name := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(deviceProductName(sdk, device), "Jabra "), " ", "-"))
	path := filepath.Join("..", "..", "internal", "propdefs", "testdata", fmt.Sprintf("%s-%s-%s.json", name, rawString(sdk.Ident["variantCode"]), rawString(sdk.Ident["firmwareVersion"])))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("\n%s\nmatched %d, mismatched %d, written %s", strings.Join(table, "\n"), matched, mismatched, path)
	if mismatched > 0 {
		t.Fatalf("%d properties differ from the official SDK", mismatched)
	}
}

func deviceProductName(sdk sdkValuesFile, device *jabra_DeviceInfo) string {
	if sdk.Catalog != nil && sdk.Catalog.Product != "" {
		return sdk.Catalog.Product
	}
	if sdk.Device.Name != "" {
		return sdk.Device.Name
	}
	return device.deviceName
}

func rawString(raw json.RawMessage) string {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return strings.Trim(string(raw), `"`)
	}
	return text
}

func jsonEqual(a, b json.RawMessage) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	normalized := func(value any) string {
		out, _ := json.Marshal(value)
		return string(out)
	}
	return normalized(left) == normalized(right)
}
