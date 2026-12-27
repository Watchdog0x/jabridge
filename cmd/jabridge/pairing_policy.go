package main

type searchWire int

const (
	searchWireLegacy searchWire = iota
	searchWireDualMode
)

type pairingPolicy struct {
	Reads, SearchConnect, RememberedWrites, ForgetWrites, BoundSearch bool
	Wire                                                              searchWire
}

func pairingPolicyFor(device *jabra_DeviceInfo) pairingPolicy {
	if device == nil || !device.isDongle {
		return pairingPolicy{}
	}
	switch device.productID {
	case 0x245d, 0x245e, 0x24ae: // Link 370
		return pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}
	case 0x24c7, 0x24c8: // Link 380 USB A
		return pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}
	case 0x24c9, 0x24ca, 0x24e9: // Link 380 USB C
		return pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true}
	case 0x2e50, 0x2e51, 0x2e56, 0x2e57: // Link 390
		return pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true, Wire: searchWireDualMode}
	}
	return pairingPolicy{}
}

// Recognition, pairing reads, fresh pairing, remembered device connect/disconnect,
// and forgetting remembered devices are separate permissions.
func supportsValidatedPairingReads(pid uint16) bool {
	return pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}).Reads
}

func supportsExperimentalDongleWrites(pid uint16) bool {
	return pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}).RememberedWrites
}

func supportsRememberedForget(pid uint16) bool {
	return pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}).ForgetWrites
}

// Factory reset for Link 370 and Link 380 uses the legacy reset command.
// Link 390 uses the bound reset flow instead.
func supportsValidatedFactoryReset(pid uint16) bool {
	switch pid {
	case 0x245d, 0x245e, 0x24ae, 0x24c7, 0x24c8, 0x24c9, 0x24ca, 0x24e9:
		return true
	}
	return false
}
