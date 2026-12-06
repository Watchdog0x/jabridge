package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	firmwaretool "github.com/Watchdog0x/jabridge/internal/firmware"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"golang.org/x/sys/unix"
)

func TestFirmwareReadDestinationsForEngageDECTBase(t *testing.T) {
	for _, pid := range []uint16{0x1142, 0x1113, 0x1123, 0x1126} {
		got := firmwareReadDestinations(&jabra_DeviceInfo{productID: pid, deviceConnection: deviceConnectionType_USB})
		if len(got) != 2 || got[0] != 1 || got[1] != gnpSrcHost {
			t.Fatalf("PID 0x%04x destinations = %v, want [1 8]", pid, got)
		}
		for _, addr := range got {
			if addr == 3 {
				t.Fatalf("PID 0x%04x destinations unexpectedly included display address 3: %v", pid, got)
			}
		}
	}
	// Link 400 (dongle) stays at address 1; generic USB headset keeps [8 3 1 0 2].
	if got := firmwareReadDestinations(&jabra_DeviceInfo{productID: 0x1131, isDongle: true, deviceConnection: deviceConnectionType_USB}); len(got) != 1 || got[0] != 1 {
		t.Fatalf("Link 400 destinations = %v, want [1]", got)
	}
	if got := firmwareReadDestinations(&jabra_DeviceInfo{productID: 0x24b9, deviceConnection: deviceConnectionType_USB}); len(got) != 5 || got[0] != 8 || got[1] != 3 {
		t.Fatalf("Evolve2 destinations = %v, want [8 3 1 0 2]", got)
	}
}

func TestGNPQueryTimeoutByDestination(t *testing.T) {
	if got := gnpQueryTimeout(4); got != 1500*time.Millisecond {
		t.Fatalf("gnpQueryTimeout(4) = %s, want 1500ms", got)
	}
	for _, addr := range []byte{0, 1, 3, 8, 10} {
		if got := gnpQueryTimeout(addr); got != 900*time.Millisecond {
			t.Fatalf("gnpQueryTimeout(%d) = %s, want 900ms", addr, got)
		}
	}
}

func newFakeHidrawPair(t *testing.T, handler func(req []byte) []byte) (*hidrawConn, func()) {
	t.Helper()
	sockets, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	host := os.NewFile(uintptr(sockets[0]), "host-fake")
	remoteFile := os.NewFile(uintptr(sockets[1]), "remote-fake")
	remote, err := net.FileConn(remoteFile)
	_ = remoteFile.Close()
	if err != nil {
		_ = host.Close()
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() { _ = remote.Close() }()
		for {
			req := make([]byte, 64)
			if _, err := io.ReadFull(remote, req); err != nil {
				return
			}
			reply := make([]byte, 64)
			payload := handler(req)
			if payload != nil {
				copy(reply, []byte{5, 0, req[1], req[3], 0xc0 | byte(6+len(payload)), req[5], req[6]})
				copy(reply[7:], payload)
			} else {
				copy(reply, []byte{5, 0, req[1], req[3], 0xc5, 0xfe, 0x17})
			}
			if _, err := remote.Write(reply); err != nil {
				return
			}
		}
	}()
	conn := &hidrawConn{f: host, path: "fake-hidraw", reportSize: 64}
	cleanup := func() {
		conn.close()
		wg.Wait()
	}
	return conn, cleanup
}

func TestReadUSBDeviceVariantEngageDECTBase(t *testing.T) {
	base := &jabra_DeviceInfo{productID: 0x1142, deviceConnection: deviceConnectionType_USB}

	tests := []struct {
		name      string
		responses map[byte][]byte
		want      string
		wantAddrs []byte
	}{
		{
			name:      "docked address 10 returns 01-48",
			responses: map[byte][]byte{10: {2, 0x01, 0x48}, 4: {2, 0x01, 0x47}, 1: {2, 0x00, 0x1b}},
			want:      "01-48",
			wantAddrs: []byte{10},
		},
		{
			name:      "address 10 NAKs and wireless address 4 returns 01-48",
			responses: map[byte][]byte{4: {2, 0x01, 0x48}, 1: {2, 0x00, 0x1b}},
			want:      "01-48",
			wantAddrs: []byte{10, 4},
		},
		{
			name:      "address 10 non-01 variant skips to wireless address 4",
			responses: map[byte][]byte{10: {2, 0x00, 0x1b}, 4: {2, 0x01, 0x48}},
			want:      "01-48",
			wantAddrs: []byte{10, 4},
		},
		{
			name:      "headset unreachable falls back to base address 1 variant 00-1B",
			responses: map[byte][]byte{1: {2, 0x00, 0x1b}},
			want:      "00-1B",
			wantAddrs: []byte{10, 4, 1},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []byte
			conn, cleanup := newFakeHidrawPair(t, func(req []byte) []byte {
				mu.Lock()
				seen = append(seen, req[1])
				mu.Unlock()
				if req[5] == gnpClassDevInfo && req[6] == gnpOpDeviceInfo {
					return tc.responses[req[1]]
				}
				return nil
			})
			defer cleanup()

			got := readUSBDeviceVariant(conn, base, 250*time.Millisecond)
			if got != tc.want {
				t.Fatalf("readUSBDeviceVariant = %q, want %q", got, tc.want)
			}
			mu.Lock()
			gotAddrs := append([]byte(nil), seen...)
			mu.Unlock()
			if len(gotAddrs) != len(tc.wantAddrs) {
				t.Fatalf("probed addrs = %v, want %v", gotAddrs, tc.wantAddrs)
			}
			for i := range tc.wantAddrs {
				if gotAddrs[i] != tc.wantAddrs[i] {
					t.Fatalf("probed addrs = %v, want %v", gotAddrs, tc.wantAddrs)
				}
			}
		})
	}
}

func TestPropagateDECTHeadsetVariant(t *testing.T) {
	base := &jabra_DeviceInfo{deviceID: 0, productID: 0x1142, variantType: "00-1B", deviceConnection: deviceConnectionType_USB}
	other := &jabra_DeviceInfo{deviceID: 1, productID: 0x24c7, isDongle: true, variantType: "04-0B", deviceConnection: deviceConnectionType_USB}
	withDeviceState(t, devices{0: base, 1: other}, 0, 1)

	if propagateDECTHeadsetVariant(0, "00-1B") {
		t.Fatal("non-01 variant was propagated")
	}
	if propagateDECTHeadsetVariant(1, "01-48") {
		t.Fatal("non-Engage DECT parent was overwritten")
	}
	if !propagateDECTHeadsetVariant(0, "01-48") {
		t.Fatal("01-48 failed to propagate to Engage 75 SE base")
	}
	if got := deviceForID(0).variantType; got != "01-48" {
		t.Fatalf("base variant = %q, want 01-48", got)
	}
	// Already having a 01-xx headset variant must not be overwritten.
	if propagateDECTHeadsetVariant(0, "01-46") {
		t.Fatal("existing 01-xx variant on base was overwritten")
	}
	if got := deviceForID(0).variantType; got != "01-48" {
		t.Fatalf("base variant changed to %q, want 01-48", got)
	}
}

type fakeChildOtaTransport struct {
	mu      sync.Mutex
	pid     uint16
	name    string
	serial  string
	queries []byte
}

func (f *fakeChildOtaTransport) Write(report []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(report) < 7 {
		return errors.New("short report")
	}
	// Record sub-opcode and sequence to answer on next Read.
	f.queries = append(f.queries, report[6], report[3])
	return nil
}

func (f *fakeChildOtaTransport) Read(time.Duration) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queries) < 2 {
		return nil, errors.New("no pending query")
	}
	sub := f.queries[len(f.queries)-2]
	seq := f.queries[len(f.queries)-1]
	reply := make([]byte, 64)
	reply[0] = 0x05
	reply[1] = 0x00
	reply[2] = firmwaretool.GnpSrcDongle
	reply[3] = seq
	reply[5] = 0x02
	reply[6] = sub
	switch sub {
	case firmwaretool.DongleChildProductID:
		reply[4] = 0xc8
		reply[7] = byte(f.pid)
		reply[8] = byte(f.pid >> 8)
	case firmwaretool.DongleChildName:
		reply[4] = 0xc0 | byte(7+len(f.name))
		reply[7] = byte(len(f.name))
		copy(reply[8:], f.name)
	case firmwaretool.DongleChildSerial:
		reply[4] = 0xc0 | byte(7+len(f.serial))
		reply[7] = byte(len(f.serial))
		copy(reply[8:], f.serial)
	default:
		reply[4] = 0xc5
		reply[5] = 0xfe
		reply[6] = 0x17
	}
	return reply, nil
}

func (f *fakeChildOtaTransport) Close() error { return nil }

func TestQueryDongleChildIdentityCachesDECTNameAndSerial(t *testing.T) {
	parent := &jabra_DeviceInfo{deviceID: 0, productID: 0x1142, deviceConnection: deviceConnectionType_USB}
	tr := &fakeChildOtaTransport{pid: 0x1149, name: "Jabra Engage 75 SE Headset", serial: "SER12345"}
	baseTime := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// First poll with no existing child queries PID + Name (+ Serial if needed).
	pid, name, serial, refreshed, err := queryDongleChildIdentity(tr, parent, nil, baseTime)
	if err != nil || pid != 0x1149 || name != "Jabra Engage 75 SE Headset" || !refreshed {
		t.Fatalf("initial query = pid:%04x name:%q serial:%q refreshed:%v err:%v", pid, name, serial, refreshed, err)
	}
	initialCount := len(tr.queries) / 2
	if initialCount < 2 {
		t.Fatalf("expected at least PID+Name queries on first poll, got %d", initialCount)
	}

	existing := &jabra_DeviceInfo{
		productID:       pid,
		deviceName:      name,
		serialNumber:    serial,
		childIdentityAt: baseTime,
	}

	// Second poll within 30s with unchanged PID only queries PID (1 exchange).
	tr.queries = nil
	pid2, name2, serial2, refreshed2, err := queryDongleChildIdentity(tr, parent, existing, baseTime.Add(10*time.Second))
	if err != nil || pid2 != 0x1149 || name2 != name || serial2 != serial || refreshed2 {
		t.Fatalf("cached query = pid:%04x name:%q serial:%q refreshed:%v err:%v", pid2, name2, serial2, refreshed2, err)
	}
	if count := len(tr.queries) / 2; count != 1 {
		t.Fatalf("cached poll sent %d queries, want 1 (PID only)", count)
	}

	// Poll after 30s refreshes full identity again.
	tr.queries = nil
	_, _, _, refreshed3, err := queryDongleChildIdentity(tr, parent, existing, baseTime.Add(dectChildIdentityRefreshInterval))
	if err != nil || !refreshed3 {
		t.Fatalf("expired cache query = refreshed:%v err:%v", refreshed3, err)
	}
	if count := len(tr.queries) / 2; count != initialCount {
		t.Fatalf("expired poll sent %d queries, want %d", count, initialCount)
	}

	// Poll when child PID changes refreshes immediately even inside TTL.
	tr.queries = nil
	tr.pid = 0x1145
	tr.name = "Jabra Engage 75 SE Convertible"
	pid4, name4, _, refreshed4, err := queryDongleChildIdentity(tr, parent, existing, baseTime.Add(5*time.Second))
	if err != nil || pid4 != 0x1145 || name4 != "Jabra Engage 75 SE Convertible" || !refreshed4 {
		t.Fatalf("changed PID query = pid:%04x name:%q refreshed:%v err:%v", pid4, name4, refreshed4, err)
	}
	if count := len(tr.queries) / 2; count < 2 {
		t.Fatalf("changed PID poll sent %d queries, want >= 2", count)
	}
}

func TestSettingTransportAllowsDECTBaseChild(t *testing.T) {
	oldOpen := openHidrawRaw
	oldParent := controlUSBParent
	t.Cleanup(func() {
		openHidrawRaw = oldOpen
		controlUSBParent = oldParent
	})
	port := t.TempDir()
	for name, val := range map[string]string{"idVendor": "0b0e", "idProduct": "1142", "busnum": "1", "devnum": "2", "serial": "ENGAGE75_TEST_SERIAL"} {
		if err := os.WriteFile(port+"/"+name, []byte(val), 0600); err != nil {
			t.Fatal(err)
		}
	}
	controlUSBParent = func(string) (string, error) { return port, nil }
	openHidrawRaw = func(path string, _ *controlPermit) (*hidrawConn, error) {
		return &hidrawConn{path: path, reportSize: 64}, nil
	}

	base := &jabra_DeviceInfo{
		deviceID:         0,
		instance:         "base-instance",
		vendorID:         jabraVendorID,
		productID:        0x1142,
		isDongle:         false,
		deviceConnection: deviceConnectionType_USB,
		hidrawPath:       "fake-base-hidraw",
		usbDevicePath:    port,
		serialNumber:     "ENGAGE75_TEST_SERIAL",
	}
	child := &jabra_DeviceInfo{
		deviceID:         1,
		productID:        0x1149,
		deviceConnection: deviceConnectionType_BT,
		parentDeviceID:   0,
	}
	nonWirelessParent := &jabra_DeviceInfo{
		deviceID:         2,
		productID:        0x0422,
		isDongle:         false,
		deviceConnection: deviceConnectionType_USB,
		hidrawPath:       "fake-speak-hidraw",
	}
	orphanChild := &jabra_DeviceInfo{
		deviceID:         3,
		productID:        0x1149,
		deviceConnection: deviceConnectionType_BT,
		parentDeviceID:   2,
	}
	withDeviceState(t, devices{0: base, 1: child, 2: nonWirelessParent, 3: orphanChild}, 1, -1)

	h, dest, err := settingTransport(child)
	if err != nil {
		t.Fatalf("settingTransport(DECT child) failed: %v", err)
	}
	h.close()
	if dest != 4 {
		t.Fatalf("settingTransport(DECT child) destination = %d, want 4", dest)
	}

	if _, _, err := settingTransport(orphanChild); err == nil {
		t.Fatal("settingTransport unexpectedly succeeded for child behind non-wireless USB parent")
	}
}

func TestEngage75SmartRingerAndReverseStereoDefinitions(t *testing.T) {
	base := &jabra_DeviceInfo{productID: 0x1142, deviceConnection: deviceConnectionType_USB, gnpDestination: 1, gnpDestinationKnown: true}

	// Engage 75 SE catalog: baseSmartRingerEnabled -> Destination 1 (writable),
	// secondaryDeviceReversedStereoChannelsEnabled -> Destination 4 (read-only).
	engage75Catalog := &modelcatalog.Capabilities{
		PID:            0x1142,
		Variant:        "01-48",
		Firmware:       "5.20.1",
		DeviceFirmware: "5.20.1",
		Properties: map[string]modelcatalog.Property{
			"baseSmartRingerEnabled":                       {Name: "baseSmartRingerEnabled", Access: "ReadWrite", Kind: "Enum", PossibleValues: []string{"true", "false"}},
			"secondaryDeviceReversedStereoChannelsEnabled": {Name: "secondaryDeviceReversedStereoChannelsEnabled", Access: "ReadWrite", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		},
	}
	destinations := map[string]byte{}
	rows := readBoolSettingsSnapshot(base, settingScopeHeadset, engage75Catalog, nil, func(_ *jabra_DeviceInfo, def boolSettingDefinition) (bool, error) {
		destinations[def.Key] = def.Destination
		return true, nil
	})
	byKey := map[string]boolSettingValue{}
	for _, row := range rows {
		byKey[row.Definition.Key] = row
	}
	if smart, ok := byKey["smart-ringer"]; !ok || destinations["smart-ringer"] != 1 || !smart.Editable {
		t.Fatalf("Engage 75 smart-ringer = %+v dest=%d, want dest=1 editable=true", smart, destinations["smart-ringer"])
	}
	if rev, ok := byKey["reverse-stereo"]; !ok || destinations["reverse-stereo"] != 4 || rev.Editable {
		t.Fatalf("Engage 75 reverse-stereo = %+v dest=%d, want dest=4 editable=false", rev, destinations["reverse-stereo"])
	}

	// Engage 50 II catalog: smartRingerEnabled -> Destination 3 (writable).
	engage50Catalog := &modelcatalog.Capabilities{
		PID: 0x4012,
		Properties: map[string]modelcatalog.Property{
			"smartRingerEnabled": {Name: "smartRingerEnabled", Access: "ReadWrite", Kind: "Enum", PossibleValues: []string{"true", "false"}},
		},
	}
	destinations = map[string]byte{}
	rows = readBoolSettingsSnapshot(&jabra_DeviceInfo{productID: 0x4012}, settingScopeHeadset, engage50Catalog, nil, func(_ *jabra_DeviceInfo, def boolSettingDefinition) (bool, error) {
		destinations[def.Key] = def.Destination
		return true, nil
	})
	if len(rows) != 1 || rows[0].Definition.Key != "smart-ringer" || destinations["smart-ringer"] != 3 || !rows[0].Editable {
		t.Fatalf("Engage 50 II smart-ringer = %+v dest=%d, want dest=3 editable=true", rows, destinations["smart-ringer"])
	}
}

func TestControllerScopeSkipsDefinitionLookups(t *testing.T) {
	oldClient := deviceModelClient
	oldCache := deviceModelCache
	t.Cleanup(func() {
		deviceModelClient = oldClient
		deviceModelCache = oldCache
	})
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer server.Close()
	deviceModelClient = &modelcatalog.Client{
		HTTPClient: server.Client(), BundlesURL: server.URL + "/bundles.json",
		ModelsBaseURL: server.URL + "/models", ModelName: "Jabra SDK V4", SchemaVersion: "1.10.0",
	}
	deviceModelCache = map[string]modelCacheEntry{}

	// Non-control-part USB device with no hidraw: controller scope must skip
	// definition lookups (and thus never issue a model catalog HTTP lookup for definitions).
	dev := &jabra_DeviceInfo{deviceID: 0, productID: 0x24b7, deviceConnection: deviceConnectionType_USB}
	_ = readSupportedDeviceSettings(dev, settingScopeController)
	// readSupportedBoolSettings/ChoiceSettings calls lookupDeviceModel (cached after first failure),
	// whereas readDefinitionSettings must not run at all for settingScopeController.
	// Also verify readSupportedDeviceSettingsForScope with includeDefinitions=false never adds definition rows.
	if got := definitionCandidates(dev, settingScopeController, &modelcatalog.Capabilities{Properties: definitionTestProperties}); len(got) != 0 {
		t.Fatalf("controller scope produced %d definition candidates, want 0", len(got))
	}
}

func TestCatalogVariantNormalizationAndNegativeCache(t *testing.T) {
	// Engage DECT base strips non-01 component variants, keeps 01-xx; Pro 930 keeps 00-0E.
	if got := catalogVariantForDevice(0x1142, "03-04"); got != "" {
		t.Fatalf("catalogVariantForDevice(1142, 03-04) = %q, want empty", got)
	}
	if got := catalogVariantForDevice(0x1142, "00-1B"); got != "" {
		t.Fatalf("catalogVariantForDevice(1142, 00-1B) = %q, want empty", got)
	}
	if got := catalogVariantForDevice(0x1142, "01-48"); got != "01-48" {
		t.Fatalf("catalogVariantForDevice(1142, 01-48) = %q, want 01-48", got)
	}
	if got := catalogVariantForDevice(0x1018, "00-0E"); got != "00-0E" {
		t.Fatalf("catalogVariantForDevice(1018, 00-0E) = %q, want 00-0E", got)
	}

	// resolveCatalogVariant borrows attached child's 01-48 when base only knows 00-1B.
	base := &jabra_DeviceInfo{deviceID: 0, productID: 0x1142, variantType: "00-1B", firmwareVersion: "5.20.1", deviceConnection: deviceConnectionType_USB}
	child := &jabra_DeviceInfo{deviceID: 1, productID: 0x1149, variantType: "01-48", deviceConnection: deviceConnectionType_BT, parentDeviceID: 0}
	withDeviceState(t, devices{0: base, 1: child}, 0, -1)
	if got := resolveCatalogVariant(base); got != "01-48" {
		t.Fatalf("resolveCatalogVariant(base) = %q, want 01-48", got)
	}

	// Negative cache prevents repeated HTTP lookups until TTL expires.
	oldClient := deviceModelClient
	oldCache := deviceModelCache
	oldClock := modelClock
	t.Cleanup(func() {
		deviceModelClient = oldClient
		deviceModelCache = oldCache
		modelClock = oldClock
	})

	var failRequests atomic.Bool
	failRequests.Store(true)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failRequests.Load() {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/bundles.json":
			_, _ = fmt.Fprint(w, `{"bundles":[],"unbundledProducts":[{"productName":"Jabra Engage 75 SE","productGroupName":"Jabra Engage 75","deviceType":"OverTheEar","supportedProtocols":["GNP"],"variants":[{"vendorId":2830,"productId":4418,"variantType":"01-48","name":"Engage 75 SE Mono"}],"firmwareReleases":[{"version":"5.20.1","revoked":false}]}]}`)
		case "/models/vendors/2830/products/4418/variants/01-48/firmware-versions/5.20.1/device-models/Jabra SDK V4/schema-versions/1.10.0.json":
			_, _ = fmt.Fprint(w, `{"device":{"settings":[{"settingAccess":"ReadWrite","sdkProperties":["baseSmartRingerEnabled"]}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	now := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	modelClock = func() time.Time { return now }
	deviceModelCache = map[string]modelCacheEntry{}
	deviceModelClient = &modelcatalog.Client{
		HTTPClient: server.Client(), BundlesURL: server.URL + "/bundles.json",
		ModelsBaseURL: server.URL + "/models", ModelName: "Jabra SDK V4", SchemaVersion: "1.10.0",
	}

	if _, err := lookupDeviceModel(base); err == nil {
		t.Fatal("first offline lookup unexpectedly succeeded")
	}
	firstHits := hits.Load()
	if firstHits == 0 {
		t.Fatal("expected HTTP hit on first lookup")
	}
	// Second call inside TTL must return cached error without making any HTTP request.
	now = now.Add(10 * time.Second)
	if _, err := lookupDeviceModel(base); err == nil {
		t.Fatal("cached offline lookup unexpectedly succeeded")
	}
	if hits.Load() != firstHits {
		t.Fatalf("negative cache missed: hits = %d, want %d", hits.Load(), firstHits)
	}

	// After TTL expires and server recovers, lookup succeeds and caches positive result.
	failRequests.Store(false)
	now = now.Add(modelFailureCacheTTL)
	caps, err := lookupDeviceModel(base)
	if err != nil {
		t.Fatalf("recovery lookup failed: %v", err)
	}
	if caps.Variant != "01-48" || caps.ProductName != "Jabra Engage 75 SE" {
		t.Fatalf("recovered capabilities = %+v", caps)
	}
	afterSuccessHits := hits.Load()
	if caps2, err := lookupDeviceModel(base); err != nil || caps2 != caps || hits.Load() != afterSuccessHits {
		t.Fatalf("positive cache missed: hits=%d want %d err=%v", hits.Load(), afterSuccessHits, err)
	}
}

type engage75ModelCLIAPI struct{ cliOwnerTestAPI }

func (a *engage75ModelCLIAPI) ListDevices() []ipc.DeviceInfo {
	return []ipc.DeviceInfo{
		{ID: 0, PID: 0x1142, Name: "Jabra Engage 75 SE", Connection: "usb", Variant: "00-1B", Firmware: "5.20.1"},
		{ID: 1, PID: 0x1149, Name: "Jabra Engage 75 SE Headset", Connection: "dongle", ParentID: 0, Variant: "01-48", Firmware: "5.20.1"},
		{ID: 2, PID: 0x24c7, Name: "Jabra Link 380", IsDongle: true, Connection: "usb", Variant: "", Firmware: "1.16.0"},
		{ID: 3, PID: 0x24db, Name: "Jabra Evolve2 65", Connection: "dongle", ParentID: 2, Variant: "01-6D", Firmware: "1.11.7"},
	}
}

func TestServiceCLIModelNormalizesDECTBaseVariantUsingChild(t *testing.T) {
	oldClient := deviceModelClient
	t.Cleanup(func() { deviceModelClient = oldClient })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bundles.json":
			_, _ = fmt.Fprint(w, `{"bundles":[],"unbundledProducts":[`+
				`{"productName":"Jabra Engage 75 SE Mono","productGroupName":"Jabra Engage 75","deviceType":"OverTheEar","supportedProtocols":["GNP"],"variants":[{"vendorId":2830,"productId":4418,"variantType":"01-48","name":"Engage 75 SE Mono"},{"vendorId":2830,"productId":4418,"variantType":"01-46","name":"Engage 75 SE Stereo"}],"firmwareReleases":[{"version":"5.20.1","revoked":false}]},`+
				`{"productName":"Jabra Link 380","productGroupName":"Jabra Link 380","deviceType":"","supportedProtocols":["GNP"],"variants":[{"vendorId":2830,"productId":9415,"variantType":"04-0B","name":"Jabra Link 380a"}],"firmwareReleases":[{"version":"1.16.0","revoked":false}]}`+
				`]}`)
		case "/models/vendors/2830/products/4418/variants/01-48/firmware-versions/5.20.1/device-models/Jabra SDK V4/schema-versions/1.10.0.json":
			_, _ = fmt.Fprint(w, `{"device":{"settings":[{"settingAccess":"ReadWrite","sdkProperties":["baseSmartRingerEnabled"]}]}}`)
		case "/models/vendors/2830/products/9415/variants/04-0B/firmware-versions/1.16.0/device-models/Jabra SDK V4/schema-versions/1.10.0.json":
			_, _ = fmt.Fprint(w, `{"device":{"settings":[{"settingAccess":"ReadWrite","sdkProperties":["autoPairingEnabled"]}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	deviceModelClient = &modelcatalog.Client{
		HTTPClient: server.Client(), BundlesURL: server.URL + "/bundles.json",
		ModelsBaseURL: server.URL + "/models", ModelName: "Jabra SDK V4", SchemaVersion: "1.10.0",
	}

	listener, err := net.Listen("unix", t.TempDir()+"/model.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if conn, err := listener.Accept(); err == nil {
			ipc.HandleConnection(conn, &engage75ModelCLIAPI{})
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(); <-done }()

	var out bytes.Buffer
	if err := runServiceCLI(client, []string{"model"}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "Jabra Engage 75 SE (0b0e:1142)") || !strings.Contains(text, "Model: Jabra Engage 75 SE Mono") || !strings.Contains(text, "Variant: 01-48") || !strings.Contains(text, "Profile: 5.20.1; 1 properties") {
		t.Fatalf("unexpected CLI model output for Engage 75 SE:\n%s", text)
	}
	// Link 380 with empty variant must NOT borrow its paired headset's 01-6D variant.
	if !strings.Contains(text, "Jabra Link 380 (0b0e:24c7)\n  Model: Jabra Link 380\n  Variant: 04-0B\n  Profile: 1.16.0; 1 properties") {
		t.Fatalf("Link 380 unexpectedly borrowed child variant or failed lookup:\n%s", text)
	}
}
