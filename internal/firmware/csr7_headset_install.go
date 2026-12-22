package firmware

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Some protocol-7 headsets (the Perform 45 SE, 55 and 75) ship one .bin in
// the same container as the Link 390 instead of a set of .gnv partitions.
// Jabra's DeviceInfo.xml lists them as protocol 7 at GNP address 8. This path
// is untested on hardware, so like the Link 390 one it is off unless the
// installing process opts in.
const csr7HeadsetFirmwareEnv = "JABRIDGE_ENABLE_CSR7_HEADSET_FIRMWARE"

var csr7HeadsetFirmwareEnabled = os.Getenv(csr7HeadsetFirmwareEnv) == link390FirmwareAck

// The headset path saves its own recovery phases: every protocol-7 "csr7-"
// phase belongs to the Link 390 (isLink390CSR7Recovery), whose checks refuse
// any other PID.
const (
	csr7HeadsetTransferring = "headset-csr7-transferring"
	csr7HeadsetCommitting   = "headset-csr7-committing"
)

// isCSR7HeadsetPID allows the Perform 75, 45 SE and 55 only.
func isCSR7HeadsetPID(pid uint16) bool {
	switch pid {
	case 0x2e58, 0x2e62, 0x2e68:
		return true
	}
	return false
}

func isCSR7HeadsetBinaryManifest(manifest *BuildVector) bool {
	if manifest == nil || isLink390BinaryManifest(manifest) || len(manifest.Files) != 1 {
		return false
	}
	pids, err := parseTargetPIDs(manifest.TargetUSBPIDs)
	if err != nil || len(pids) != 1 || !isCSR7HeadsetPID(pids[0]) {
		return false
	}
	file := manifest.Files[0]
	return strings.EqualFold(filepath.Ext(file.Name), ".bin") && file.Target == "headset" && file.Content == "firmware"
}

func loadCSR7HeadsetArchive(path string) (link390CSR7Image, error) {
	manifest, contents, err := parseGnVArchive(path)
	if err != nil {
		return link390CSR7Image{}, err
	}
	if !isCSR7HeadsetBinaryManifest(manifest) {
		return link390CSR7Image{}, errors.New("not a supported single-file headset package")
	}
	return csr7SingleImage(manifest, contents, "headset")
}

func validateCSR7HeadsetArchive(path string) error {
	_, err := loadCSR7HeadsetArchive(path)
	return err
}

func checkCSR7HeadsetFirmwareOptIn(protocol int, manifest *BuildVector, pid uint16) error {
	if protocol != 7 || !isCSR7HeadsetBinaryManifest(manifest) {
		return nil
	}
	if !isCSR7HeadsetPID(pid) {
		return errors.New("the single-file headset firmware does not match this device")
	}
	if !csr7HeadsetFirmwareEnabled {
		return firmwareHistoryError("opt-in-required", fmt.Errorf("this single-file headset firmware format is experimental and off by default; a test build requires %s=%s", csr7HeadsetFirmwareEnv, link390FirmwareAck))
	}
	return nil
}

// validateCSR7HeadsetConnection accepts only the selected headset, answering
// at GNP address 8 and listing protocol 7.
func validateCSR7HeadsetConnection(device USBDevice) func(csrExtendedConnection) error {
	return func(connection csrExtendedConnection) error {
		id := connection.Identity
		if !isCSR7HeadsetPID(device.ProductID) || connection.IO == nil || connection.Close == nil || connection.Address != 8 || (connection.ReportSize != 63 && connection.ReportSize != 64) || id.PID != device.ProductID || id.Port == "" || id.Attachment == "" || id.Serial == "" || id.Variant == "" || !containsProtocol(id.FirmwareProtocols, 7) {
			return errors.New("the headset update endpoint is not fully identified as protocol 7 at address 8")
		}
		_, err := parseVersionTriplet(id.Version)
		return err
	}
}

func csr7HeadsetTarget(device USBDevice) csr7SingleTarget {
	return csr7SingleTarget{validate: validateCSR7HeadsetConnection(device), label: "headset", transferring: csr7HeadsetTransferring, committing: csr7HeadsetCommitting}
}

func isCSR7HeadsetRecovery(state firmwareRecoveryState) bool {
	return state.Phase == csr7HeadsetTransferring || state.Phase == csr7HeadsetCommitting
}

// validCSR7HeadsetRecord checks a saved headset record without a device, as
// loadFirmwareRecoveryState does for the Link 390.
func validCSR7HeadsetRecord(state firmwareRecoveryState) error {
	if state.Protocol != 7 || !isCSR7HeadsetPID(state.RuntimePID) || state.USBPort == "" || state.Language != 0x409 || !isCSR7HeadsetRecovery(state) {
		return errors.New("invalid single-file headset firmware recovery state")
	}
	digest, err := hex.DecodeString(state.TargetIdentitySHA256)
	if err != nil || len(digest) != 32 {
		return errors.New("invalid single-file headset recovery identity")
	}
	return nil
}

func validCSR7HeadsetRecovery(state firmwareRecoveryState, device USBDevice) error {
	if err := validCSR7HeadsetRecord(state); err != nil {
		return err
	}
	if state.RuntimePID != device.ProductID {
		return errors.New("the single-file headset recovery belongs to another model")
	}
	return nil
}

func flashBoundCSR7Headset(snapshot *firmwareSnapshot, device USBDevice, prepared firmwareTransferPreparation, previous firmwareRecoveryState) error {
	if err := requireHardwareWrites(); err != nil {
		return err
	}
	if !csr7HeadsetFirmwareEnabled {
		return firmwareHistoryError("opt-in-required", errors.New("untested single-file headset firmware path is not enabled"))
	}
	if !isCSR7HeadsetPID(device.ProductID) {
		return errors.New("selected firmware target is not a single-file headset")
	}
	image, err := loadCSR7HeadsetArchive(snapshot.path)
	if err != nil {
		return err
	}
	phase, expected := "", ""
	if prepared.Recovery {
		if err := validCSR7HeadsetRecovery(previous, device); err != nil {
			return firmwareHistoryError("recovery-required", fmt.Errorf("%w; refusing to replay writes", err))
		}
		phase, expected = previous.Phase, previous.TargetIdentitySHA256
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	wanted := fmt.Sprintf("%d.%d.%d", image.Version[0], image.Version[1], image.Version[2])
	backend := &nativeLink390CSR7Backend{device: device, version: wanted, open: openCSR7HeadsetConnection}
	fmt.Fprintln(os.Stderr, "WARNING: untested single-file headset firmware path. Physical installation and recovery are not yet qualified.")
	lastPercent := -1
	err = runCSR7SingleImageUpdate(ctx, backend, image, phase, expected, func(identity csrExtendedIdentity, phase string) error {
		prepared.State.Protocol = 7
		prepared.State.RuntimePID = identity.PID
		prepared.State.TargetIdentitySHA256 = extendedRecoveryIdentity(identity)
		prepared.State.Language = image.Language
		prepared.State.Phase = phase
		return saveFirmwareRecoveryState(prepared.State)
	}, func(sent, total uint32) {
		percent := int(uint64(sent) * 100 / uint64(total))
		if percent != lastPercent {
			fmt.Fprintf(os.Stderr, "\rFirmware: %3d%%", percent)
			lastPercent = percent
			if sent == total {
				fmt.Fprintln(os.Stderr)
			}
		}
	}, csr7HeadsetTarget(device))
	if err == nil {
		fmt.Fprintf(os.Stderr, "Firmware %s read back from the same headset.\n", wanted)
	}
	return err
}
