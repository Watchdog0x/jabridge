package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/btsearch"
)

func TestPairingPolicyKeepsPermissionsSeparate(t *testing.T) {
	tests := []struct {
		pid   uint16
		want  pairingPolicy
		reset bool
	}{
		{0x245d, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}, true},
		{0x245e, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}, true},
		{0x24ae, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}, true},
		{0x24c7, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}, true},
		{0x24c8, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}, true},
		{0x24c9, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true}, true},
		{0x24ca, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true}, true},
		{0x24e9, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true}, true},
		{0x2e50, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true, Wire: searchWireDualMode}, false},
		{0x2e51, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true, Wire: searchWireDualMode}, false},
		{0x2e56, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true, Wire: searchWireDualMode}, false},
		{0x2e57, pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true, Wire: searchWireDualMode}, false},
		{0x1131, pairingPolicy{}, false},
		{0xa345, pairingPolicy{}, false},
		{0xffff, pairingPolicy{}, false},
	}
	for _, value := range []string{"", "yes", "true", "I_ACCEPT_UNTESTED_PAIRING"} {
		t.Setenv("JABRIDGE_ENABLE_LINK380C_SEARCH_CONNECT", value)
		t.Setenv("JABRIDGE_ENABLE_LINK390_2E56_SEARCH_CONNECT", value)
		for _, test := range tests {
			got := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: test.pid})
			if got != test.want {
				t.Fatalf("wrong policy for %04x and retired option %q: %+v, want %+v", test.pid, value, got, test.want)
			}
			if supportsExperimentalDongleWrites(test.pid) != test.want.RememberedWrites ||
				supportsRememberedForget(test.pid) != test.want.ForgetWrites ||
				supportsValidatedFactoryReset(test.pid) != test.reset {
				t.Fatal("pairing policy mismatch", test.pid)
			}
		}
	}
	t.Setenv(experimentalWritesEnv, experimentalWritesAck)
	for _, pid := range []uint16{0x1131, 0xa345, 0xffff} {
		if p := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}); p != (pairingPolicy{}) {
			t.Fatalf("retired write option enabled unsupported dongle %04x: %+v", pid, p)
		}
	}
	if pairingPolicyFor(nil) != (pairingPolicy{}) ||
		pairingPolicyFor(&jabra_DeviceInfo{productID: 0x24c9}) != (pairingPolicy{}) ||
		pairingPolicyFor(&jabra_DeviceInfo{productID: 0x2e50}) != (pairingPolicy{}) ||
		pairingPolicyFor(&jabra_DeviceInfo{productID: 0x2e51}) != (pairingPolicy{}) ||
		pairingPolicyFor(&jabra_DeviceInfo{productID: 0x2e56}) != (pairingPolicy{}) {
		t.Fatal("a non dongle was granted dongle permissions")
	}
	// Link 370 0x245e opens full remembered controls including Forget.
	withDeviceState(t, devices{0: {deviceID: 0, instance: "link370", productID: 0x245e, isDongle: true, hidrawPath: "synthetic-no-device"}}, -1, 0)
	if !canForgetRememberedDevices() {
		t.Fatal("Link 370 0x245e should offer Forget in the TUI")
	}
}

func TestIssue59Link390PairingEnabledByDefault(t *testing.T) {
	for _, value := range []string{"", "yes", "I_ACCEPT_UNTESTED_PAIRING"} {
		t.Setenv("JABRIDGE_ENABLE_LINK390_2E56_SEARCH_CONNECT", value)
		for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56, 0x2e57} {
			policy := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid})
			if !isKnownDonglePID(pid) || !policy.Reads || !policy.SearchConnect || !policy.RememberedWrites || !policy.ForgetWrites || !policy.BoundSearch || policy.Wire != searchWireDualMode {
				t.Fatalf("Link 390 %04x pairing incomplete for old option %q: %+v", pid, value, policy)
			}
			if !supportsExperimentalDongleWrites(pid) || !supportsRememberedForget(pid) || supportsValidatedFactoryReset(pid) {
				t.Fatalf("Link 390 %04x policy flags mismatch", pid)
			}
		}
	}
}

func TestIssue59DirectPairingUsesServicePolicy(t *testing.T) {
	for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56, 0x2e57} {
		withMenuState(t)
		withDeviceState(t, devices{0: {deviceID: 0, isDongle: true, productID: pid}}, -1, 0)
		old := currentTUIBackend()
		setTUIBackend(nil)
		t.Cleanup(func() { setTUIBackend(old) })
		if !pairingUIAllowed(deviceForID(0)) || searchPreviewIsReadOnly() || rememberedPreviewIsReadOnly() || !canForgetRememberedDevices() {
			t.Fatalf("direct mode must allow full Link 390 %04x pairing controls", pid)
		}
	}
}

func TestLink3902E56UIUsesDaemonPermission(t *testing.T) {
	for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56} {
		withMenuState(t)
		withDeviceState(t, make(devices), -1, -1)
		old := currentTUIBackend()
		setTUIBackend(&tuiIPCBackend{})
		t.Cleanup(func() { setTUIBackend(old) })
		for _, allowed := range []bool{false, true} {
			info := ipc.DeviceInfo{ID: 7, Instance: "candidate", IsDongle: true, PID: pid, Name: "Link 390", Selected: true, SearchConnect: allowed}
			replaceTUIDeviceState([]ipc.DeviceInfo{info}, nil, ipc.FeatureInfo{})
			updateStartMenu()
			found := false
			for _, item := range startMenu {
				found = found || item.id == 0 && item.label == "Find headset"
			}
			if found != allowed || pairingUIAllowed(deviceForID(7)) != allowed || searchPreviewIsReadOnly() == allowed || rememberedPreviewIsReadOnly() {
				t.Fatalf("daemon permission broke %04x UI policy: allowed=%t found=%t", pid, allowed, found)
			}
		}
	}
}

func TestLink3902E56ServerAdvertisesEffectivePairingPolicy(t *testing.T) {
	for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56, 0x2e57} {
		withDeviceState(t, devices{0: {deviceID: 0, instance: "candidate", isDongle: true, productID: pid}}, -1, 0)
		list := (&jabraAPIBridge{}).ListDevices()
		if len(list) != 1 || !list[0].SearchConnect {
			t.Fatalf("default %04x service pairing permission missing: %+v", pid, list)
		}
	}
}

func TestLink380CUIUsesDaemonPermission(t *testing.T) {
	withMenuState(t)
	withDeviceState(t, make(devices), -1, -1)
	old := currentTUIBackend()
	setTUIBackend(&tuiIPCBackend{})
	t.Cleanup(func() { setTUIBackend(old) })
	for _, pid := range []uint16{0x24c9, 0x24ca, 0x24e9} {
		for _, allowed := range []bool{false, true} {
			info := ipc.DeviceInfo{ID: 7, Instance: "candidate", IsDongle: true, PID: pid, Name: "Link 380c", Selected: true, SearchConnect: allowed}
			replaceTUIDeviceState([]ipc.DeviceInfo{info}, nil, ipc.FeatureInfo{})
			if searchPreviewIsReadOnly() == allowed || rememberedPreviewIsReadOnly() {
				t.Fatal("client ignored daemon search permission", pid, allowed)
			}
		}
	}
}

func TestLink380CServerAdvertisesEffectivePairingPolicy(t *testing.T) {
	for _, pid := range []uint16{0x24c9, 0x24ca, 0x24e9} {
		withDeviceState(t, devices{0: {deviceID: 0, instance: "candidate", isDongle: true, productID: pid}}, -1, 0)
		list := (&jabraAPIBridge{}).ListDevices()
		if len(list) != 1 || !list[0].SearchConnect {
			t.Fatalf("default service pairing permission missing for %04x: %+v", pid, list)
		}
	}
}

func TestUnsupportedPairingConnectRefusedBeforeStop(t *testing.T) {
	dongle := &jabra_DeviceInfo{deviceID: 0, instance: "candidate", productID: 0xa345, isDongle: true, hidrawPath: "synthetic-no-device", searchConnect: true}
	withDeviceState(t, devices{0: dongle}, -1, 0)
	io := &previewSearchCounter{}
	session, err := btsearch.Start(context.Background(), io, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Stop() })
	nativeSearch.Lock()
	oldSession, oldTarget, oldToken := nativeSearch.session, nativeSearch.target, nativeSearch.token
	nativeSearch.session, nativeSearch.target, nativeSearch.token = session, dongle, strings.Repeat("c", 32)
	nativeSearch.Unlock()
	t.Cleanup(func() {
		nativeSearch.Lock()
		nativeSearch.session, nativeSearch.target, nativeSearch.token = oldSession, oldTarget, oldToken
		nativeSearch.Unlock()
	})
	if err := connectSearchDeviceBound(0, strings.Repeat("c", 32)); err == nil || !strings.Contains(err.Error(), "not enabled") || io.stops.Load() != 0 {
		t.Fatal("client advertised permission bypassed daemon policy or stopped discovery", err, io.stops.Load())
	}
}

func TestUnsupportedDongleOperationsRefusedAtPolicyGate(t *testing.T) {
	t.Setenv(experimentalWritesEnv, "")
	for _, pid := range []uint16{0x1131, 0xa345, 0xffff} {
		withDeviceState(t, devices{0: {deviceID: 0, instance: "unsupported", productID: pid, isDongle: true, hidrawPath: "synthetic-no-device"}}, -1, 0)
		for _, test := range []struct {
			action  func() error
			message string
		}{
			{func() error { return connectRememberedDevice(0) }, "not enabled"},
			{func() error { return disconnectRememberedDevice(0) }, "not enabled"},
			{func() error { return forgetRememberedDevice(0) }, "not enabled"},
			{func() error { return setDongleInBTPairing(true) }, "not enabled"},
			{func() error { return factoryResetConfirmed(0) }, "not enabled"},
		} {
			if err := test.action(); err == nil || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("%04x unsupported dongle passed policy gate: %v", pid, err)
			}
		}
	}
	// Link 390 uses bound reset rather than legacy factoryResetConfirmed.
	for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56, 0x2e57} {
		withDeviceState(t, devices{0: {deviceID: 0, instance: "link390", productID: pid, variantType: "04-10", firmwareVersion: "3.0.0", isDongle: true, hidrawPath: "synthetic-no-device"}}, -1, 0)
		if err := factoryResetConfirmed(0); err == nil || !strings.Contains(err.Error(), "not enabled") {
			t.Fatalf("Link 390 %04x unexpectedly allowed legacy factoryResetConfirmed: %v", pid, err)
		}
		for _, definition := range settingDefinitions(settingScopeDongle) {
			if !canEditBoolSetting(deviceForID(0), definition) {
				t.Fatalf("%04x dongle setting unexpectedly read only: %s", pid, definition.Key)
			}
		}
	}
}

type previewSearchCounter struct{ stops atomic.Int32 }

func (*previewSearchCounter) Start(context.Context) error  { return nil }
func (p *previewSearchCounter) Stop(context.Context) error { p.stops.Add(1); return nil }
func (*previewSearchCounter) Close() error                 { return nil }
func (*previewSearchCounter) Read(ctx context.Context) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestLink380CBoundIdentityChecksRejectChangesBeforeOpeningUSB(t *testing.T) {
	for _, change := range []string{"instance", "path", "pid", "usb-path", "serial", "selection"} {
		t.Run(change, func(t *testing.T) {
			d := &jabra_DeviceInfo{deviceID: 0, instance: "first", productID: 0x24c9, vendorID: jabraVendorID, isDongle: true, hidrawPath: "synthetic", usbDevicePath: "/sys/synthetic", serialNumber: "first-serial"}
			other := &jabra_DeviceInfo{deviceID: 1, instance: "other", productID: 0x24c9, isDongle: true, hidrawPath: "other"}
			withDeviceState(t, devices{0: d, 1: other}, -1, 0)
			link := &searchLink{device: deviceForID(0), pairing: true}
			deviceStateMu.Lock()
			switch change {
			case "instance":
				deviceManager[0].instance = "replacement"
			case "path":
				deviceManager[0].hidrawPath = "replacement"
			case "pid":
				deviceManager[0].productID = 0x24ca
			case "usb-path":
				deviceManager[0].usbDevicePath = "/sys/other"
			case "serial":
				deviceManager[0].serialNumber = "replacement"
			case "selection":
				selectedDongle = 1
			}
			deviceStateMu.Unlock()
			if err := link.Valid(); err == nil || !strings.Contains(err.Error(), "changed") {
				t.Fatal("stale attachment reached USB binding", change, err)
			}
		})
	}
}
