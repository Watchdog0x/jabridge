package main

import (
	"strings"
	"testing"
)

func TestStableReleaseDefaultsDoNotEnableUnconfirmedFeatures(t *testing.T) {
	definition, ok := findBoolSettingDefinition(settingScopeHeadset, "power-saving")
	if !ok {
		t.Fatal("power-saving read definition missing")
	}
	if err := writeBoolSetting(&jabra_DeviceInfo{}, definition, true); err == nil || !strings.Contains(err.Error(), "attachment identity is unavailable") {
		t.Error("power saving wrote without an attachment identity", err)
	}
	if !supportsValidatedPairingReads(0x24c9) || supportsExperimentalDongleWrites(0x24c9) || supportsValidatedFactoryReset(0x24c9) {
		t.Error("Link 380c fresh pairing must work without enabling other writes")
	}
	policy2e56 := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: 0x2e56})
	if !supportsValidatedPairingReads(0x2e56) || !policy2e56.SearchConnect || !policy2e56.BoundSearch || policy2e56.Wire != searchWireDualMode || policy2e56.RememberedWrites || supportsExperimentalDongleWrites(0x2e56) || supportsValidatedFactoryReset(0x2e56) {
		t.Error("Link 390 2e56 fresh pairing must work without enabling other writes")
	}
	for _, pid := range []uint16{0x2e50, 0x2e51} {
		if supportsValidatedPairingReads(pid) || pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}).SearchConnect || supportsExperimentalDongleWrites(pid) || supportsValidatedFactoryReset(pid) {
			t.Errorf("untested Link 390 %04x pairing or writes enabled by default", pid)
		}
	}
}
