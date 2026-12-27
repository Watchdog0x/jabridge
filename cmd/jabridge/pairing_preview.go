package main

func rememberedPreviewIsReadOnly() bool {
	dongle, exists := selectedDongleSnapshot()
	return exists && !supportsExperimentalDongleWrites(dongle.productID)
}

func canForgetRememberedDevices() bool {
	dongle, exists := selectedDongleSnapshot()
	return exists && supportsRememberedForget(dongle.productID)
}

// The service owns pairing permission. Direct mode uses the same policy table.
func dongleSearchConnectAllowed(device *jabra_DeviceInfo) bool {
	if device == nil || !device.isDongle {
		return false
	}
	if currentTUIBackend() != nil {
		return device.searchConnect
	}
	return pairingPolicyFor(device).SearchConnect
}

func requiresAdvertisedSearchConnect(pid uint16) bool {
	switch pid {
	case 0x245d, 0x24ae, 0x24c9, 0x24ca, 0x24e9, 0x2e50, 0x2e51, 0x2e56:
		return true
	}
	return false
}

// Legacy writable variants keep working with older services that omit the
// fresh pairing permission. Newer variants require the advertised value.
func searchPreviewIsReadOnly() bool {
	dongle, exists := selectedDongleSnapshot()
	if !exists {
		return false
	}
	if requiresAdvertisedSearchConnect(dongle.productID) {
		return !dongleSearchConnectAllowed(dongle)
	}
	return !supportsExperimentalDongleWrites(dongle.productID) && !dongleSearchConnectAllowed(dongle)
}

// Service permission is display data here, never backend authorization.
func pairingUIAllowed(device *jabra_DeviceInfo) bool {
	if device == nil || !device.isDongle {
		return false
	}
	if requiresAdvertisedSearchConnect(device.productID) {
		return dongleSearchConnectAllowed(device)
	}
	return supportsValidatedPairingReads(device.productID)
}
