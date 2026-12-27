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
	case 0x245e: // Link 370 (tested with Evolve2 65 Flex and Evolve 75; forget stays off)
		return pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true}
	case 0x24c7, 0x24c8:
		return pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true}
	case 0x24c9:
		return pairingPolicy{Reads: true, SearchConnect: true, BoundSearch: true}
	case 0x2e57:
		return pairingPolicy{Reads: true, SearchConnect: true, RememberedWrites: true, ForgetWrites: true, BoundSearch: true, Wire: searchWireDualMode}
	case 0x2e50, 0x2e51, 0x2e56:
		return pairingPolicy{Reads: true, SearchConnect: true, BoundSearch: true, Wire: searchWireDualMode}
	}
	return pairingPolicy{}
}

// Recognition, pairing reads, fresh pairing, remembered-device connect/disconnect,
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

// Reset has its own hardware qualification and is never granted by discovery
// or fresh-pairing support.
func supportsValidatedFactoryReset(pid uint16) bool {
	return pid == 0x24c7 || pid == 0x24c8
}
