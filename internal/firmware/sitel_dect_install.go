package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/Watchdog0x/jabridge/internal/history"
)

const (
	sitelIdentityFieldPID     uint8 = 1 << 0
	sitelIdentityFieldSerial  uint8 = 1 << 1
	sitelIdentityFieldVariant uint8 = 1 << 2
	sitelIdentityFieldMask    uint8 = sitelIdentityFieldPID | sitelIdentityFieldSerial | sitelIdentityFieldVariant
)

var errDECTNothingToUpdate = errors.New("nothing to update")

type sitelDECTRecovery struct {
	BaseIdentityWithoutSerialSHA256 string `json:"baseIdentityWithoutSerialSha256,omitempty"`
	HeadsetIdentitySHA256           string `json:"headsetIdentitySha256"`
	HeadsetImagePID                 uint16 `json:"headsetImagePid"`
	HeadsetDeferredFields           uint8  `json:"headsetDeferredFields,omitempty"`
	USBIdentitySHA256               string `json:"usbIdentitySha256,omitempty"`
	USBDeferredFields               uint8  `json:"usbDeferredFields,omitempty"`
	BaseRegion                      byte   `json:"baseRegion,omitempty"`
	HeadsetRegion                   byte   `json:"headsetRegion,omitempty"`
	MMIIdentitySHA256               string `json:"mmiIdentitySha256,omitempty"`
	MMIDeferredFields               uint8  `json:"mmiDeferredFields,omitempty"`
	RadioRevision                   uint16 `json:"radioRevision,omitempty"`
	SettingsVerified                bool   `json:"settingsVerified,omitempty"`
	LanguageRegion                  byte   `json:"languageRegion,omitempty"`
}

func sitelBaseIdentityWithoutSerialHash(base sitelIdentity) string {
	return sitelIdentityHash(sitelIdentity{
		PID:     base.PID,
		Port:    base.Port,
		Variant: base.Variant,
	})
}

func sitelDeferredIdentityFields(id sitelIdentity) uint8 {
	var deferred uint8
	if id.PID == 0 {
		deferred |= sitelIdentityFieldPID
	}
	if id.Serial == "" {
		deferred |= sitelIdentityFieldSerial
	}
	if id.Variant == "" {
		deferred |= sitelIdentityFieldVariant
	}
	return deferred
}

func sitelIdentityMatchesDeferred(savedHash string, deferred uint8, current sitelIdentity) bool {
	masked := current
	if deferred&sitelIdentityFieldPID != 0 {
		masked.PID = 0
	}
	if deferred&sitelIdentityFieldSerial != 0 {
		masked.Serial = ""
	}
	if deferred&sitelIdentityFieldVariant != 0 {
		masked.Variant = ""
	}
	return sitelIdentityHash(masked) == savedHash
}

func validSitelDECTRecovery(state firmwareRecoveryState) error {
	if state.Protocol != 4 || state.SitelDECT == nil || state.USBPort == "" || state.ControllerIdentitySHA256 != "" {
		return errors.New("invalid DECT recovery identity")
	}
	if state.SitelDECT.HeadsetDeferredFields&^sitelIdentityFieldMask != 0 ||
		state.SitelDECT.USBDeferredFields&^sitelIdentityFieldMask != 0 ||
		state.SitelDECT.MMIDeferredFields&^sitelIdentityFieldMask != 0 {
		return errors.New("invalid DECT deferred identity mask")
	}
	pids, err := parseTargetPIDs(state.TargetUSBPIDs)
	if err != nil || len(pids) != 1 {
		return errors.New("invalid DECT recovery identity")
	}
	if state.USBSerialSHA256 != "" {
		decoded, err := hex.DecodeString(state.USBSerialSHA256)
		if err != nil || len(decoded) != 32 {
			return errors.New("invalid DECT USB identity digest")
		}
	}
	if state.RuntimePID == 0 {
		// Direct bootloader recovery starts without runtime management reads;
		// identity hashes and regions must all be absent until post-flash runtime.
		profile, ok := sitelDECTProfileForPID(state.BootPID)
		if !ok || state.BootPID != profile.BootPID || state.SitelDECT.HeadsetImagePID != profile.HeadsetImagePID || pids[0] != profile.BootPID {
			return errors.New("invalid DECT recovery identity")
		}
		if state.TargetIdentitySHA256 != "" || state.SitelDECT.BaseIdentityWithoutSerialSHA256 != "" ||
			state.SitelDECT.HeadsetIdentitySHA256 != "" ||
			state.SitelDECT.USBIdentitySHA256 != "" || state.SitelDECT.MMIIdentitySHA256 != "" ||
			state.SitelDECT.BaseRegion != 0 || state.SitelDECT.HeadsetRegion != 0 ||
			state.SitelDECT.HeadsetDeferredFields != 0 || state.SitelDECT.USBDeferredFields != 0 || state.SitelDECT.MMIDeferredFields != 0 {
			return errors.New("unexpected partial DECT recovery identity in direct bootloader mode")
		}
		if profile.MMIImagePID != 0 {
			if state.SitelDECT.LanguageRegion != 7 {
				return errors.New("missing Engage 75 display or language identity")
			}
			revision := state.SitelDECT.RadioRevision
			if revision != 0 && byte(revision) != 0x28 && byte(revision) != 0x35 || state.SitelDECT.SettingsVerified && revision == 0 {
				return errors.New("invalid Engage 75 radio recovery identity")
			}
		} else if state.SitelDECT.RadioRevision != 0 || state.SitelDECT.SettingsVerified || state.SitelDECT.LanguageRegion != 0 {
			return errors.New("unexpected Engage 75 recovery fields")
		}
		switch state.Phase {
		case "flashing", "booting-runtime":
		default:
			return errors.New("invalid DECT recovery phase")
		}
		return nil
	}
	profile, ok := sitelDECTProfileForPID(state.RuntimePID)
	if !ok || !profile.runtime(state.RuntimePID) || state.BootPID != profile.BootPID || state.SitelDECT.HeadsetImagePID != profile.HeadsetImagePID || pids[0] != profile.BootPID {
		return errors.New("invalid DECT recovery identity")
	}
	for _, value := range []string{state.TargetIdentitySHA256, state.SitelDECT.HeadsetIdentitySHA256} {
		decoded, err := hex.DecodeString(value)
		if err != nil || len(decoded) != 32 {
			return errors.New("incomplete DECT recovery identity")
		}
	}
	if state.SitelDECT.BaseIdentityWithoutSerialSHA256 != "" {
		decoded, err := hex.DecodeString(state.SitelDECT.BaseIdentityWithoutSerialSHA256)
		if err != nil || len(decoded) != sha256.Size {
			return errors.New("invalid DECT base identity digest")
		}
	}
	if profile.USBImagePID != 0 {
		value, err := hex.DecodeString(state.SitelDECT.USBIdentitySHA256)
		if err != nil || len(value) != sha256.Size {
			return errors.New("DECT USB controller recovery identity is missing")
		}
	} else if state.SitelDECT.USBIdentitySHA256 != "" || state.SitelDECT.USBDeferredFields != 0 {
		return errors.New("unexpected DECT USB controller recovery identity")
	}
	if profile.Legacy && (state.SitelDECT.BaseRegion != 0 || state.SitelDECT.HeadsetRegion != 0) || !profile.Legacy && state.SitelDECT.BaseRegion == 0 {
		return errors.New("invalid DECT recovery regions")
	}
	if profile.MMIImagePID != 0 {
		value, err := hex.DecodeString(state.SitelDECT.MMIIdentitySHA256)
		if err != nil || len(value) != sha256.Size || state.SitelDECT.LanguageRegion != 7 {
			return errors.New("missing Engage 75 display or language identity")
		}
		revision := state.SitelDECT.RadioRevision
		if revision != 0 && byte(revision) != 0x28 && byte(revision) != 0x35 || state.SitelDECT.SettingsVerified && revision == 0 {
			return errors.New("invalid Engage 75 radio recovery identity")
		}
	} else if state.SitelDECT.MMIIdentitySHA256 != "" || state.SitelDECT.MMIDeferredFields != 0 || state.SitelDECT.RadioRevision != 0 || state.SitelDECT.SettingsVerified || state.SitelDECT.LanguageRegion != 0 {
		return errors.New("unexpected Engage 75 recovery fields")
	}
	switch state.Phase {
	case "entering-bootloader", "flashing", "booting-runtime":
	default:
		return errors.New("invalid DECT recovery phase")
	}
	return nil
}

func bindSitelDECTRecovery(state *firmwareRecoveryState, identity sitelDECTIdentity, device USBDevice, archive *sitelDECTArchive) error {
	if state == nil || identity.Base.BootPID != archive.Profile.BootPID ||
		(identity.Headset.BootPID != 0 && identity.Headset.BootPID != archive.Profile.HeadsetImagePID) ||
		!archive.Profile.runtime(identity.Base.PID) || identity.Headset.Address != 10 {
		return firmwareHistoryError("identity-changed", errors.New("DECT component identity does not match the archive"))
	}
	if archive.Engage75 != nil && (identity.MMI.Address != 3 || (identity.MMI.BootPID != 0 && identity.MMI.BootPID != 0x1117) || identity.LanguageRegion != 7) {
		return firmwareHistoryError("identity-changed", errors.New("engage 75 display or language changed"))
	}
	baseHash, headHash := sitelIdentityHash(identity.Base), sitelIdentityHash(identity.Headset)
	baseWithoutSerialHash := sitelBaseIdentityWithoutSerialHash(identity.Base)
	usbHash := ""
	if archive.Profile.USBImagePID != 0 {
		if identity.USB.Address != 2 || (identity.USB.BootPID != 0 && identity.USB.BootPID != archive.Profile.USBImagePID) {
			return firmwareHistoryError("identity-changed", errors.New("DECT USB controller does not match its archive"))
		}
		usbHash = sitelIdentityHash(identity.USB)
	}
	port := filepath.Base(device.SysPath)
	headImagePID := identity.Headset.BootPID
	if headImagePID == 0 {
		headImagePID = archive.Profile.HeadsetImagePID
	}
	if state.Protocol != 0 && state.RuntimePID != 0 {
		if err := validSitelDECTRecovery(*state); err != nil {
			return firmwareHistoryError("recovery-required", err)
		}
		// When the USB sysfs serial is transiently empty on reconnect,
		// `identifyDECT` falls back to GNP query `0x01` for `identity.Base.Serial`.
		// Pre flash and incomplete recovery keep strict USB serial and full base
		// identity matching. Verified post restart completion (`booting-runtime`
		// with matching target versions and, on Engage 75, verified settings) may
		// accept a changed non empty base serial across a firmware upgrade while
		// still enforcing USB port, runtime PID, base variant, docked headset,
		// child controllers, and regions.
		serial := device.Serial
		if serial == "" {
			serial = identity.Base.Serial
		}
		postRestartVerified := state.Phase == "booting-runtime" &&
			dectVersionsMatch(identity, archive) &&
			(archive.Engage75 == nil || state.SitelDECT.SettingsVerified)
		if !postRestartVerified {
			if state.USBSerialSHA256 != "" && state.USBSerialSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(serial))) {
				return firmwareHistoryError("identity-changed", errors.New("DECT USB serial changed during recovery"))
			}
		} else if (state.USBSerialSHA256 != "" || !archive.Profile.Legacy) && serial == "" {
			return firmwareHistoryError("identity-changed", errors.New("DECT USB serial changed during recovery"))
		}
		headMatch := sitelIdentityMatchesDeferred(state.SitelDECT.HeadsetIdentitySHA256, state.SitelDECT.HeadsetDeferredFields, identity.Headset)
		if headMatch && state.SitelDECT.HeadsetDeferredFields&sitelIdentityFieldPID != 0 && identity.Headset.PID != 0 {
			headMatch = identity.Headset.PID == archive.Profile.HeadsetImagePID || SupportsWirelessFirmware(identity.Base.PID, identity.Headset.PID)
		}
		usbMatch := state.SitelDECT.USBIdentitySHA256 == ""
		if archive.Profile.USBImagePID != 0 {
			usbMatch = sitelIdentityMatchesDeferred(state.SitelDECT.USBIdentitySHA256, state.SitelDECT.USBDeferredFields, identity.USB)
			if usbMatch && state.SitelDECT.USBDeferredFields&sitelIdentityFieldPID != 0 && identity.USB.PID != 0 {
				usbMatch = identity.USB.PID == archive.Profile.USBImagePID || archive.Profile.runtime(identity.USB.PID)
			}
		}
		headRegionMatch := state.SitelDECT.HeadsetRegion == identity.HeadsetRegion ||
			(state.SitelDECT.HeadsetRegion == 0 && !archive.Profile.Legacy)
		baseWithoutSerialMatch := state.SitelDECT.BaseIdentityWithoutSerialSHA256 == "" ||
			state.SitelDECT.BaseIdentityWithoutSerialSHA256 == baseWithoutSerialHash
		baseMatch := state.RuntimePID == identity.Base.PID && baseWithoutSerialMatch &&
			(state.TargetIdentitySHA256 == baseHash || postRestartVerified)
		if state.USBPort != port || !baseMatch || !headMatch || !usbMatch || state.SitelDECT.BaseRegion != identity.BaseRegion || !headRegionMatch {
			return firmwareHistoryError("identity-changed", errors.New("DECT base, docked headset or region changed during recovery"))
		}
		if archive.Engage75 != nil {
			mmiMatch := sitelIdentityMatchesDeferred(state.SitelDECT.MMIIdentitySHA256, state.SitelDECT.MMIDeferredFields, identity.MMI)
			if mmiMatch && state.SitelDECT.MMIDeferredFields&sitelIdentityFieldPID != 0 && identity.MMI.PID != 0 {
				mmiMatch = identity.MMI.PID == archive.Profile.MMIImagePID
			}
			if !mmiMatch || state.SitelDECT.LanguageRegion != identity.LanguageRegion {
				return firmwareHistoryError("identity-changed", errors.New("engage 75 display changed during recovery"))
			}
		}
		return nil
	}
	if state.Protocol != 0 {
		// Direct bootloader recovery observing its first post-flash runtime identity.
		// Preserve Phase, RadioRevision and SettingsVerified while verifying USB port.
		if err := validSitelDECTRecovery(*state); err != nil {
			return firmwareHistoryError("recovery-required", err)
		}
		if state.BootPID != archive.Profile.BootPID || state.USBPort != port {
			return firmwareHistoryError("identity-changed", errors.New("DECT base, docked headset or region changed during recovery"))
		}
		state.RuntimePID = identity.Base.PID
		state.TargetIdentitySHA256 = baseHash
		state.SitelDECT.BaseIdentityWithoutSerialSHA256 = baseWithoutSerialHash
		if device.Serial != "" && state.USBSerialSHA256 == "" {
			state.USBSerialSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(device.Serial)))
		}
		state.SitelDECT.HeadsetIdentitySHA256 = headHash
		state.SitelDECT.HeadsetImagePID = headImagePID
		state.SitelDECT.HeadsetDeferredFields = sitelDeferredIdentityFields(identity.Headset)
		state.SitelDECT.USBIdentitySHA256 = usbHash
		if archive.Profile.USBImagePID != 0 {
			state.SitelDECT.USBDeferredFields = sitelDeferredIdentityFields(identity.USB)
		}
		state.SitelDECT.BaseRegion = identity.BaseRegion
		state.SitelDECT.HeadsetRegion = identity.HeadsetRegion
		if archive.Engage75 != nil {
			state.SitelDECT.MMIIdentitySHA256 = sitelIdentityHash(identity.MMI)
			state.SitelDECT.MMIDeferredFields = sitelDeferredIdentityFields(identity.MMI)
			state.SitelDECT.LanguageRegion = identity.LanguageRegion
		}
		return validSitelDECTRecovery(*state)
	}
	state.Protocol, state.RuntimePID, state.BootPID = 4, identity.Base.PID, archive.Profile.BootPID
	state.USBPort, state.TargetIdentitySHA256, state.Phase = port, baseHash, "entering-bootloader"
	if device.Serial != "" {
		state.USBSerialSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(device.Serial)))
	}
	state.SitelDECT = &sitelDECTRecovery{
		BaseIdentityWithoutSerialSHA256: baseWithoutSerialHash,
		HeadsetIdentitySHA256:           headHash,
		HeadsetImagePID:                 headImagePID,
		HeadsetDeferredFields:           sitelDeferredIdentityFields(identity.Headset),
		USBIdentitySHA256:               usbHash,
		BaseRegion:                      identity.BaseRegion,
		HeadsetRegion:                   identity.HeadsetRegion,
	}
	if archive.Profile.USBImagePID != 0 {
		state.SitelDECT.USBDeferredFields = sitelDeferredIdentityFields(identity.USB)
	}
	if archive.Engage75 != nil {
		state.SitelDECT.MMIIdentitySHA256 = sitelIdentityHash(identity.MMI)
		state.SitelDECT.MMIDeferredFields = sitelDeferredIdentityFields(identity.MMI)
		state.SitelDECT.LanguageRegion = identity.LanguageRegion
	}
	return validSitelDECTRecovery(*state)
}

func dectComponentVersion(identity sitelDECTIdentity, file GnVFile) string {
	if file.SitelHidTargetID == "23" || file.SitelHidTargetID == "24" {
		return identity.RadioVersion
	}
	if file.GNPAddress == "3" {
		return identity.MMI.Version
	}
	if file.Content == "langpack" {
		return identity.Language
	}
	if file.Content == "graphics" {
		return identity.Graphics
	}
	if file.GNPAddress == "2" {
		return identity.USB.Version
	}
	if file.Target == "headset" {
		if file.Content == "tunepack" {
			return identity.HeadsetTunes
		}
		return identity.Headset.Version
	}
	if file.Content == "tunepack" {
		return identity.BaseTunes
	}
	return identity.Base.Version
}
func dectVersionsMatch(identity sitelDECTIdentity, archive *sitelDECTArchive) bool {
	if archive.Engage75 != nil && identity.RadioVersion != archive.Manifest.Version {
		return false
	}
	for _, image := range archive.Images {
		observed := dectComponentVersion(identity, image.File)
		if image.File.Target == "headset" && image.File.Content == "tunepack" && observed == "" {
			continue
		}
		if observed != image.File.Version {
			return false
		}
	}
	return true
}

type sitelDECTPrepared struct {
	Image sitelPreparedImage
	Info  sitelDeviceInfo
	Peer  sitelRequest
}

var (
	sitelDECTModeSwitchTimeout        = 60 * time.Second
	sitelDECTModeSwitchRequestTimeout = 10 * time.Second
	sitelDECTModeSwitchSettle         = time.Second
	sitelDECTModeSwitchPollTimeout    = 3 * time.Second
	sitelDECTModeSwitchPollGap        = 100 * time.Millisecond
)

func dectInstallPhase(phase string) string {
	if phase == "" {
		return "initial"
	}
	return phase
}

func prepareSitelDECTTransfer(ctx context.Context, backend sitelDECTBackend, connection *sitelDECTConnection, archive *sitelDECTArchive) ([]sitelDECTPrepared, error) {
	return prepareSitelDECTTransferPolicy(ctx, backend, connection, archive, false)
}

func prepareSitelDECTTransferPolicy(ctx context.Context, backend sitelDECTBackend, connection *sitelDECTConnection, archive *sitelDECTArchive, preview bool) ([]sitelDECTPrepared, error) {
	verified := map[byte]sitelDECTImageObservation{}
	if archive.Engage75 != nil {
		observations, err := collectEngage75ImageInfo(ctx, connection)
		if err != nil {
			return nil, fmt.Errorf("prepare DECT transfer (collect Engage 75 image info, op 0x00): %w", err)
		}
		for _, observation := range observations {
			verified[observation.Address] = observation
		}
	}
	byTarget := map[byte]sitelDECTPrepared{}
	vendor := archive.Engage75 != nil && !preview
	addresses := archive.Profile.endpoints()
	vendorInfo := map[byte]sitelDeviceInfo{}
	if vendor {
		// Jabra's updater discovers the base, then the display, then the
		// headset. Read all three before any area request, so a changed image
		// stops preparation before anything else is sent.
		addresses = []byte{1, engage75DisplayAddress, dectHeadsetAddress}
		for _, address := range addresses {
			peer := connection.peer(address)
			if observation, ok := verified[address]; ok {
				peer = observation.peer
			}
			info, err := engage75VendorEndpointInfo(ctx, backend, peer, address, uint32(JabraVendorID)<<16|uint32(dectImagePID(archive.Profile, address)))
			if err != nil {
				return nil, err
			}
			vendorInfo[address] = info
		}
	}
	for _, address := range addresses {
		peer := connection.peer(address)
		expectedPID := dectImagePID(archive.Profile, address)
		var info sitelDeviceInfo
		observation, haveInfo := verified[address]
		if haveInfo {
			// Keep the peer's sequence, but never treat an earlier image or
			// mode observation as current authorization for an effect.
			peer = observation.peer
		}
		rawPeer := peer
		if preview {
			peer = engage75PreviewPeer{next: peer, address: address, transitionFrom: 1}
		}
		if vendor {
			info = vendorInfo[address]
		} else {
			ready, cancel := context.WithTimeout(ctx, sitelDECTModeSwitchTimeout)
			switched := false
			for {
				reqCtx := ready
				var stopPoll context.CancelFunc
				if switched {
					reqCtx, stopPoll = context.WithTimeout(ready, sitelDECTModeSwitchPollTimeout)
				}
				data, err := peer.request(reqCtx, 0, nil)
				if stopPoll != nil {
					stopPoll()
				}
				if err != nil {
					if switched && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errSitelRejected)) && ready.Err() == nil && ctx.Err() == nil {
						if sleepErr := backend.sleep(ready, sitelDECTModeSwitchPollGap); sleepErr != nil {
							cancel()
							return nil, fmt.Errorf("prepare DECT endpoint (address %d, wait after mode-switch poll retry, op 0x00): %w", address, sleepErr)
						}
						continue
					}
					cancel()
					stage := "bootloader GetInfo"
					if switched {
						stage = "bootloader mode-switch poll"
					}
					return nil, fmt.Errorf("prepare DECT endpoint (address %d, %s, op 0x00): %w", address, stage, err)
				}
				info, err = decodeSitelInfoForEndpoint(data, address == 1)
				if err != nil {
					cancel()
					return nil, fmt.Errorf("prepare DECT endpoint (address %d, decode op 0x00): %w", address, err)
				}
				if info.ID != uint32(JabraVendorID)<<16|uint32(expectedPID) {
					cancel()
					return nil, firmwareHistoryError("identity-changed", fmt.Errorf("prepare DECT endpoint (address %d, op 0x00): DECT bootloader component image ID mismatch", address))
				}
				if preview && info.Mode > 1 {
					cancel()
					return nil, fmt.Errorf("prepare DECT endpoint (address %d, op 0x00): unsupported Engage 75 preview program mode", address)
				}
				if info.Mode != 1 {
					break
				}
				if address == archive.Profile.carrier() {
					cancel()
					return nil, fmt.Errorf("prepare DECT endpoint (address %d, op 0x00): DECT base is still in application mode", address)
				}
				// Like Jabra's updater and the Engage 75 path, re-send the
				// switch for non-legacy DECT headsets while they still report
				// Main mode. Legacy Pro models and preview stay single-send.
				resend := !preview && address == dectHeadsetAddress && !archive.Profile.Legacy
				delay := sitelDECTModeSwitchPollGap
				if !switched || resend {
					switchCtx, stopSwitch := context.WithTimeout(ready, sitelDECTModeSwitchRequestTimeout)
					_, err = peer.request(switchCtx, 5, []byte{3})
					stopSwitch()
					if err != nil && (!switched || (!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, errSitelRejected)) || ready.Err() != nil || ctx.Err() != nil) {
						cancel()
						return nil, fmt.Errorf("prepare DECT endpoint (address %d, mode switch, op 0x05): %w", address, err)
					}
					switched = true
					delay = sitelDECTModeSwitchSettle
				}
				if err := backend.sleep(ready, delay); err != nil {
					cancel()
					return nil, fmt.Errorf("prepare DECT endpoint (address %d, wait for bootloader mode): %w", address, err)
				}
			}
			cancel()
		}
		if preview {
			peer = engage75PreviewPeer{next: rawPeer, address: address, loaderInfo: &info}
		}
		var images []sitelPlannedImage
		for _, image := range archive.Images {
			if image.File.GNPAddress == strconv.Itoa(int(address)) {
				images = append(images, image)
			}
		}
		prepared, err := prepareSitelTargets(ctx, peer, images, info, 3, strconv.Itoa(int(address)))
		if err != nil {
			return nil, fmt.Errorf("prepare DECT targets (address %d): %w", address, err)
		}
		for _, image := range prepared {
			byTarget[image.Target] = sitelDECTPrepared{Image: image, Info: info, Peer: peer}
		}
	}
	var ordered []sitelDECTPrepared
	for _, target := range archive.Profile.Targets {
		if archive.Engage75 != nil && (target == 23 || target == 24) {
			continue
		}
		image, ok := byTarget[target]
		if !ok {
			return nil, errors.New("DECT component was not prepared")
		}
		ordered = append(ordered, image)
	}
	return ordered, nil
}

func runSitelDECTInstall(ctx context.Context, backend sitelDECTBackend, device USBDevice, archive *sitelDECTArchive, state *firmwareRecoveryState, save func() error, progress func(byte, int, int)) (resultErr error) {
	if backend == nil || state == nil || save == nil || state.ArchiveSHA256 == "" || device.attachment == nil || device.VendorID != JabraVendorID || device.ViaDongle {
		return errors.New("incomplete DECT installation plan")
	}
	stage := "sitel-plan"
	finish := history.Begin(history.Event{Component: "firmware", Action: stage, USBProduct: device.ProductID, Connection: "usb"})
	nextStage := func(action string) {
		finish(nil)
		stage = action
		finish = history.Begin(history.Event{Component: "firmware", Action: stage, USBProduct: device.ProductID, Connection: "usb"})
	}
	defer func() {
		if value := recover(); value != nil {
			finish(history.ErrPanic)
			panic(value)
		}
		finish(resultErr)
	}()
	if err := archive.validate(); err != nil {
		return err
	}
	checkpoint := func(phase string) error { state.Phase = phase; return save() }
	profile := archive.Profile
	// A base in update mode or after a transient USB reconnect can report an
	// empty sysfs serial. Compare any present USB serial immediately except when
	// resuming verified post restart completion (`booting-runtime` in runtime
	// mode), where `bindSitelDECTRecovery` enforces strict matching unless the
	// target firmware version and every remaining device anchor match.
	allowPostRestartSerialChange := state.Phase == "booting-runtime" && profile.runtime(device.ProductID) &&
		(archive.Engage75 == nil || (state.SitelDECT != nil && state.SitelDECT.SettingsVerified))
	if !allowPostRestartSerialChange && state.USBSerialSHA256 != "" && device.Serial != "" && state.USBSerialSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(device.Serial))) {
		return firmwareHistoryError("identity-changed", errors.New("DECT USB serial changed during recovery"))
	}
	if profile.runtime(device.ProductID) {
		nextStage("sitel-identify")
		identity, err := backend.runtime(ctx, device, archive)
		if err != nil {
			return fmt.Errorf("DECT runtime identity (phase %s): %w", dectInstallPhase(state.Phase), err)
		}
		if archive.Engage75 != nil && identity.RadioVersion == "" && (state.Protocol != 4 || state.SitelDECT == nil || state.SitelDECT.RadioRevision == 0 || state.Phase == "entering-bootloader") {
			return firmwareHistoryError("recovery-required", errors.New("engage 75 radio version is unavailable without a bound recovery record"))
		}
		fresh := state.Protocol == 0
		candidate := *state
		if state.SitelDECT != nil {
			copyDECT := *state.SitelDECT
			candidate.SitelDECT = &copyDECT
		}
		if err := bindSitelDECTRecovery(&candidate, identity, device, archive); err != nil {
			return fmt.Errorf("bind DECT recovery state (phase %s): %w", dectInstallPhase(state.Phase), err)
		}
		if candidate.Phase == "booting-runtime" && dectVersionsMatch(identity, archive) && (archive.Engage75 == nil || candidate.SitelDECT.SettingsVerified) {
			*state = candidate
			return nil
		}
		for _, image := range archive.Images {
			if compareVersions(dectComponentVersion(identity, image.File), image.File.Version) > 0 {
				return firmwareHistoryError("version-mismatch", errors.New("a DECT component is newer than this archive; refusing a downgrade"))
			}
		}
		if archive.Engage75 != nil && compareVersions(identity.RadioVersion, archive.Manifest.Version) > 0 {
			return firmwareHistoryError("version-mismatch", errors.New("engage 75 radio is newer than this archive; refusing a downgrade"))
		}
		if archive.Engage75 != nil && fresh && dectVersionsMatch(identity, archive) {
			// Jabra's command-line updater stops once the base runs the
			// archive version, but Jabra Direct always passes -alltargets,
			// which skips that stop. Jabridge keeps it only when every
			// component is current, so a headset behind its base still updates.
			return fmt.Errorf("engage 75 already runs %s on every component; %w", archive.Manifest.Version, errDECTNothingToUpdate)
		}
		*state = candidate
		if err := checkpoint("entering-bootloader"); err != nil {
			return fmt.Errorf("save DECT checkpoint (phase %s): %w", dectInstallPhase(state.Phase), err)
		}
		nextStage("sitel-enter")
		if err := backend.enter(ctx, device, identity.Base.Address); err != nil {
			return fmt.Errorf("enter DECT bootloader (phase %s, address %d, class 0x07, op 0x80): %w", dectInstallPhase(state.Phase), identity.Base.Address, err)
		}
		nextStage("sitel-wait-boot")
		var next USBDevice
		if archive.vendorSequence() {
			next, err = enterEngage75Bootloader(ctx, backend, device, identity.Base.Address, profile.BootPID)
		} else {
			wait, cancel := context.WithTimeout(ctx, 45*time.Second)
			next, err = backend.wait(wait, device, profile.BootPID)
			cancel()
		}
		if err != nil {
			return fmt.Errorf("wait for DECT bootloader USB 0x%04x (phase %s): %w", profile.BootPID, dectInstallPhase(state.Phase), err)
		}
		device = next
	} else {
		if device.ProductID != profile.BootPID {
			return firmwareHistoryError("identity-changed", errors.New("DECT firmware does not match this USB device"))
		}
		if state.Protocol != 0 || state.RuntimePID != 0 {
			if err := validSitelDECTRecovery(*state); err != nil {
				return firmwareHistoryError("recovery-required", err)
			}
			if state.BootPID != profile.BootPID {
				return firmwareHistoryError("identity-changed", errors.New("DECT recovery record belongs to another model"))
			}
			if state.USBPort != filepath.Base(device.SysPath) {
				return firmwareHistoryError("recovery-required", errors.New("DECT recovery needs its original USB port"))
			}
		} else {
			// Direct bootloader recovery (matching SitelHidUpdater::handleDfuAdd):
			// every component's 32-bit DeviceId and .hex metadata are verified in
			// bootloader mode before any erase is sent.
			state.Protocol, state.BootPID = 4, profile.BootPID
			state.USBPort = filepath.Base(device.SysPath)
			state.SitelDECT = &sitelDECTRecovery{HeadsetImagePID: profile.HeadsetImagePID}
			if archive.Engage75 != nil {
				state.SitelDECT.LanguageRegion = 7
			}
		}
	}
	if err := checkpoint("flashing"); err != nil {
		return fmt.Errorf("save DECT checkpoint (phase %s): %w", dectInstallPhase(state.Phase), err)
	}
	nextStage("sitel-open-boot")
	connection, err := backend.boot(ctx, device)
	if err != nil {
		return fmt.Errorf("open DECT bootloader HP link (phase %s): %w", dectInstallPhase(state.Phase), err)
	}
	defer func() {
		if connection != nil {
			_ = connection.Close()
		}
	}()
	nextStage("sitel-prepare")
	carrier := profile.carrier()
	data, err := connection.peer(carrier).request(ctx, 0, nil)
	if err != nil {
		return fmt.Errorf("read DECT base bootloader info (phase %s, address %d, op 0x00): %w", dectInstallPhase(state.Phase), carrier, err)
	}
	info, err := decodeSitelInfoForEndpoint(data, carrier == 1)
	if err != nil {
		return fmt.Errorf("decode DECT base bootloader info (phase %s, address %d, op 0x00): %w", dectInstallPhase(state.Phase), carrier, err)
	}
	if info.ID != uint32(JabraVendorID)<<16|uint32(profile.BootPID) {
		return firmwareHistoryError("identity-changed", fmt.Errorf("DECT base bootloader identity mismatch (phase %s, address %d, op 0x00)", dectInstallPhase(state.Phase), carrier))
	}
	if info.Mode == 1 {
		nextStage("sitel-restart-boot")
		_, err := connection.peer(carrier).request(ctx, 5, []byte{3})
		if err != nil && (!connection.Root.link.lastWriteComplete || !sitelDisconnect(err)) {
			return fmt.Errorf("switch DECT base to bootloader (phase %s, address %d, op 0x05): %w", dectInstallPhase(state.Phase), carrier, err)
		}
		_ = connection.Close()
		connection = nil
		nextStage("sitel-wait-boot")
		wait, cancel := context.WithTimeout(ctx, 45*time.Second)
		next, err := backend.wait(wait, device, profile.BootPID)
		cancel()
		if err != nil {
			return fmt.Errorf("wait for DECT base bootloader reconnect 0x%04x (phase %s): %w", profile.BootPID, dectInstallPhase(state.Phase), err)
		}
		device = next
		nextStage("sitel-open-boot")
		connection, err = backend.boot(ctx, device)
		if err != nil {
			return fmt.Errorf("reopen DECT bootloader HP link (phase %s): %w", dectInstallPhase(state.Phase), err)
		}
		nextStage("sitel-prepare")
	}
	prepared, err := prepareSitelDECTTransfer(ctx, backend, connection, archive)
	if err != nil {
		return fmt.Errorf("prepare DECT transfer (phase %s): %w", dectInstallPhase(state.Phase), err)
	}
	nextStage("sitel-transfer")
	if archive.Engage75 != nil {
		if err := transferEngage75Components(ctx, backend, connection, archive, prepared, state, save, progress); err != nil {
			return fmt.Errorf("transfer Engage 75 components (phase %s): %w", dectInstallPhase(state.Phase), err)
		}
	} else {
		for _, image := range prepared {
			if err := transferDECTPrepared(ctx, image, progress); err != nil {
				return fmt.Errorf("transfer DECT target %d (phase %s): %w", image.Image.Target, dectInstallPhase(state.Phase), err)
			}
		}
	}
	nextStage("sitel-verify")
	for _, image := range prepared {
		if err := verifySitelImage(ctx, image.Peer, image.Image, image.Info.SectorSize); err != nil {
			return fmt.Errorf("verify DECT target %d (phase %s): %w", image.Image.Target, dectInstallPhase(state.Phase), err)
		}
	}
	if err := checkpoint("booting-runtime"); err != nil {
		return fmt.Errorf("save DECT checkpoint (phase %s): %w", dectInstallPhase(state.Phase), err)
	}
	nextStage("sitel-start-runtime")
	// Jabra's FwuBootNormal boots the docked headset (address 10) first and
	// then the DECT base at address 1 (including Pro 920/930 where carrier is 2).
	if _, err := connection.peer(10).request(ctx, 5, []byte{3}); err != nil {
		return fmt.Errorf("boot DECT headset to runtime (phase %s, address 10, op 0x05): %w", dectInstallPhase(state.Phase), err)
	}
	_, err = connection.peer(1).request(ctx, 5, []byte{3})
	if err != nil && (!connection.Root.link.lastWriteComplete || !sitelDisconnect(err)) {
		return fmt.Errorf("boot DECT base to runtime (phase %s, address 1, op 0x05): %w", dectInstallPhase(state.Phase), err)
	}
	_ = connection.Close()
	connection = nil
	nextStage("sitel-wait-runtime")
	wait, cancel := context.WithTimeout(ctx, 90*time.Second)
	device, err = backend.wait(wait, device, state.RuntimePID)
	cancel()
	if err != nil {
		if state.RuntimePID == 0 {
			return fmt.Errorf("wait for DECT runtime USB (phase %s): %w", dectInstallPhase(state.Phase), err)
		}
		return fmt.Errorf("wait for DECT runtime USB 0x%04x (phase %s): %w", state.RuntimePID, dectInstallPhase(state.Phase), err)
	}
	nextStage("sitel-identify")
	post := afterRestart(backend)
	identity, err := post.runtime(ctx, device, archive)
	// The headset and radio re-register with the base after both restart; give
	// them a few identity windows before calling the restart a failure. The
	// Engage 65 and 45 SE have no radio to wait for.
	for attempt := 1; archive.vendorSequence() && attempt < engage75PostRestartAttempts && ctx.Err() == nil; attempt++ {
		if err != nil {
			if errors.Is(err, ErrDECTInspectionChanged) {
				break
			}
		} else if archive.Engage75 == nil || identity.RadioVersion != "" {
			break
		} else if sleepErr := backend.sleep(ctx, engage75PostRestartRadioDelay); sleepErr != nil {
			err = sleepErr
			break
		}
		identity, err = post.runtime(ctx, device, archive)
	}
	if err != nil {
		return fmt.Errorf("post-restart DECT runtime identity (phase %s): %w", dectInstallPhase(state.Phase), err)
	}
	if err := bindSitelDECTRecovery(state, identity, device, archive); err != nil {
		return fmt.Errorf("bind post-restart DECT identity (phase %s): %w", dectInstallPhase(state.Phase), err)
	}
	if !dectVersionsMatch(identity, archive) {
		return firmwareHistoryError("version-mismatch", errors.New("DECT component versions did not verify after restart"))
	}
	return nil
}

func verifySitelDECTRelease(ctx context.Context, path string, archive *sitelDECTArchive, pid uint16) error {
	if !archive.Profile.runtime(pid) {
		return errors.New("DECT release target is not a known runtime variant")
	}
	evidence, err := firmwareModelCatalog.FirmwareRelease(ctx, pid, archive.Manifest.Version)
	if err != nil {
		return err
	}
	digest, err := firmwareFileMD5(path)
	if err != nil {
		return err
	}
	if !firmwareReleaseMatchesDevice(digest, pid, evidence) || evidence.HasUnspecifiedFirmwareProtocol || len(evidence.FirmwareProtocols) != 1 || evidence.FirmwareProtocols[0] != 4 {
		return errors.New("DECT firmware requires matching official protocol-4 metadata and checksum")
	}
	return nil
}

func installSitelDECTChecked(snapshot *firmwareSnapshot, accepted bool, validateTarget func() error, preferredPID uint16) (resultErr error) {
	archive, err := loadSitelDECTArchive(snapshot.path)
	if err != nil {
		return err
	}
	prepared, err := prepareFirmwareTransfer(snapshot.path, archive.Manifest)
	if err != nil {
		return err
	}
	state := prepared.State
	if prepared.Recovery {
		previous, err := loadFirmwareRecoveryState()
		if err != nil {
			return err
		}
		if err := validSitelDECTRecovery(previous); err != nil {
			return firmwareHistoryError("recovery-required", err)
		}
		previous.Attempt = state.Attempt
		state = previous
	}
	devices, err := enumerateBoundUSB()
	if err != nil {
		return err
	}
	var matches []USBDevice
	for _, device := range devices {
		if preferredPID != 0 && device.ProductID != preferredPID {
			continue
		}
		if prepared.Recovery && state.USBPort != filepath.Base(device.SysPath) {
			continue
		}
		if archive.Profile.runtime(device.ProductID) || device.ProductID == archive.Profile.BootPID {
			matches = append(matches, device)
		}
	}
	if len(matches) != 1 {
		return fmt.Errorf("connect one matching %s base and dock its headset; found %d bases", archive.Profile.Name, len(matches))
	}
	device := matches[0]
	finishInstall := beginFirmwareInstallHistory("firmware-install", device.ProductID, "usb")
	defer history.EndDeferred(finishInstall, &resultErr)
	lookup := device.ProductID
	if lookup == archive.Profile.BootPID {
		lookup = state.RuntimePID
		if lookup == 0 && len(archive.Profile.RuntimePIDs) > 0 {
			lookup = archive.Profile.RuntimePIDs[0]
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	metadata, finish := context.WithTimeout(ctx, MetadataTimeout)
	err = verifySitelDECTRelease(metadata, snapshot.path, archive, lookup)
	finish()
	if err != nil {
		return err
	}
	if !accepted {
		word := "INSTALL"
		if prepared.Recovery {
			word = "RECOVER"
		}
		fmt.Fprintf(os.Stderr, "Firmware: %s %s\nKeep the base connected and the headset docked until the update finishes. End calls and close other Jabra tools first.\n", archive.Profile.Name, archive.Manifest.Version)
		if !confirmFirmwareAction(os.Stdin, os.Stderr, word) {
			return firmwareHistoryError("cancelled", errors.New("DECT firmware install cancelled"))
		}
	}
	if validateTarget != nil {
		if err := validateTarget(); err != nil {
			return err
		}
	}
	commandLineRiskAccepted.Store(true)
	defer commandLineRiskAccepted.Store(false)
	if err := requireHardwareWrites(); err != nil {
		return err
	}
	lastTarget, lastPercent := byte(0), -1
	err = runSitelDECTInstall(ctx, nativeSitelDECTBackend{vendor: true}, device, archive, &state, func() error { return saveFirmwareRecoveryState(state) }, func(target byte, done, total int) {
		percent := done * 100 / total
		if target != lastTarget || percent != lastPercent {
			fmt.Fprintf(os.Stderr, "\r%s: %3d%%", dectComponentLabel(target), percent)
			lastTarget, lastPercent = target, percent
			if done == total {
				fmt.Fprintln(os.Stderr)
			}
		}
	})
	if errors.Is(err, errDECTNothingToUpdate) {
		// Nothing was entered or saved, so there is nothing to recover.
		return err
	}
	if err != nil {
		return fmt.Errorf("DECT update stopped; keep this archive, base and headset for recovery: %w", err)
	}
	if err := clearFirmwareRecoveryState(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s firmware installed and verified.\n", archive.Profile.Name)
	return nil
}

func dectComponentLabel(target byte) string {
	switch target {
	case 1:
		return "Headset firmware"
	case 28:
		return "Headset sounds"
	case 23:
		return "Bluetooth firmware"
	case 24:
		return "Bluetooth settings"
	case 22:
		return "Display firmware"
	case 3, 6, 21:
		return "Base firmware"
	case 7:
		return "USB controller firmware"
	case 5:
		return "Language files"
	case 4:
		return "Graphics"
	case 27:
		return "Base sounds"
	default:
		return "Firmware"
	}
}
