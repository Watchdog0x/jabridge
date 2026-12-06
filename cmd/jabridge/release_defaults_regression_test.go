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
	if err := writeBoolSetting(&jabra_DeviceInfo{}, definition, true); err == nil || !strings.Contains(err.Error(), "firmware profile is unavailable") {
		t.Error("power saving wrote without a bound firmware profile", err)
	}
	if !supportsValidatedPairingReads(0x24c9) || supportsExperimentalDongleWrites(0x24c9) || supportsValidatedFactoryReset(0x24c9) {
		t.Error("Link 380c fresh pairing must work without enabling other writes")
	}
	if supportsValidatedPairingReads(0x2e56) || pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: 0x2e56}).SearchConnect || supportsExperimentalDongleWrites(0x2e56) || supportsValidatedFactoryReset(0x2e56) {
		t.Error("untested Link 390 2e56 pairing or writes enabled by default")
	}
}
