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
	for _, pid := range []uint16{0x245d, 0x245e, 0x24ae, 0x24c7, 0x24c8, 0x24c9, 0x24ca, 0x24e9} {
		policy := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid})
		if !supportsValidatedPairingReads(pid) || !policy.SearchConnect || !policy.RememberedWrites || !policy.ForgetWrites || !supportsValidatedFactoryReset(pid) {
			t.Errorf("Link 370/380 %04x full controls missing by default: %+v", pid, policy)
		}
	}
	for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56, 0x2e57} {
		policy := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid})
		if !supportsValidatedPairingReads(pid) || !policy.SearchConnect || !policy.BoundSearch || policy.Wire != searchWireDualMode || !policy.RememberedWrites || !policy.ForgetWrites || !supportsExperimentalDongleWrites(pid) || !supportsRememberedForget(pid) || supportsValidatedFactoryReset(pid) {
			t.Errorf("Link 390 %04x controls mismatch: %+v", pid, policy)
		}
	}
	for _, pid := range []uint16{0x1131, 0xa345, 0xffff} {
		if supportsValidatedPairingReads(pid) || pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}).SearchConnect || supportsExperimentalDongleWrites(pid) || supportsValidatedFactoryReset(pid) {
			t.Errorf("unsupported dongle %04x pairing or writes enabled by default", pid)
		}
	}
}
