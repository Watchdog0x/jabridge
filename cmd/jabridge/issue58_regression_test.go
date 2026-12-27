package main

import "testing"

func TestIssue58Link380CPairingEnabledByDefault(t *testing.T) {
	for _, value := range []string{"", "yes", "I_ACCEPT_UNTESTED_PAIRING"} {
		t.Setenv("JABRIDGE_ENABLE_LINK380C_SEARCH_CONNECT", value)
		for _, pid := range []uint16{0x24c9, 0x24ca, 0x24e9} {
			policy := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid})
			if !isKnownDonglePID(pid) || !policy.Reads || !policy.SearchConnect || !policy.RememberedWrites || !policy.ForgetWrites || !policy.BoundSearch || policy.Wire != searchWireLegacy {
				t.Fatalf("Link 380c %04x pairing incomplete for old option %q: %+v", pid, value, policy)
			}
			if !supportsExperimentalDongleWrites(pid) || !supportsRememberedForget(pid) || !supportsValidatedFactoryReset(pid) {
				t.Fatalf("Link 380c %04x controls missing", pid)
			}
		}
	}
}

func TestIssue58DirectPairingUsesServicePolicy(t *testing.T) {
	withMenuState(t)
	withDeviceState(t, devices{0: {deviceID: 0, isDongle: true, productID: 0x24c9}}, -1, 0)
	old := currentTUIBackend()
	setTUIBackend(nil)
	t.Cleanup(func() { setTUIBackend(old) })
	if !pairingUIAllowed(deviceForID(0)) || searchPreviewIsReadOnly() || rememberedPreviewIsReadOnly() || !canForgetRememberedDevices() {
		t.Fatal("direct mode must allow full Link 380c pairing controls")
	}
}
