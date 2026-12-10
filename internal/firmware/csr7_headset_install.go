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

func isCSR7HeadsetBinaryManifest(manifest *BuildVector) bool {
	if manifest == nil || isLink390BinaryManifest(manifest) || len(manifest.Files) != 1 {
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
	if pids, err := parseTargetPIDs(manifest.TargetUSBPIDs); err != nil || len(pids) == 0 {
		return link390CSR7Image{}, errors.New("the headset firmware target is missing")
	}
	return csr7SingleImage(manifest, contents, "headset")
}

func checkCSR7HeadsetFirmwareOptIn(protocol int, manifest *BuildVector) error {
	if protocol != 7 || !isCSR7HeadsetBinaryManifest(manifest) {
		return nil
	}
	if !csr7HeadsetFirmwareEnabled {
		return fmt.Errorf("this single-file headset firmware format is experimental and off by default; a test build requires %s=%s", csr7HeadsetFirmwareEnv, link390FirmwareAck)
	}
	return nil
}

// validateCSR7HeadsetConnection accepts only the selected headset, answering
// at GNP address 8 and listing protocol 7.
func validateCSR7HeadsetConnection(device USBDevice) func(csrExtendedConnection) error {
	return func(connection csrExtendedConnection) error {
		id := connection.Identity
		if connection.IO == nil || connection.Close == nil || connection.Address != 8 || (connection.ReportSize != 63 && connection.ReportSize != 64) || id.PID != device.ProductID || id.Port == "" || id.Attachment == "" || id.Serial == "" || id.Variant == "" || !containsProtocol(id.FirmwareProtocols, 7) {
			return errors.New("the headset update endpoint is not fully identified as protocol 7 at address 8")
		}
		_, err := parseVersionTriplet(id.Version)
		return err
	}
}

func validCSR7HeadsetRecovery(state firmwareRecoveryState, device USBDevice) error {
	if state.Protocol != 7 || state.RuntimePID != device.ProductID || state.USBPort == "" || state.Language != 0x409 || (state.Phase != csr7Transferring && state.Phase != csr7Committing) {
		return errors.New("invalid single-file headset firmware recovery state")
	}
	digest, err := hex.DecodeString(state.TargetIdentitySHA256)
	if err != nil || len(digest) != 32 {
		return errors.New("invalid single-file headset recovery identity")
	}
	return nil
}

func flashBoundCSR7Headset(snapshot *firmwareSnapshot, device USBDevice, prepared firmwareTransferPreparation, previous firmwareRecoveryState) error {
	if err := requireHardwareWrites(); err != nil {
		return err
	}
	if !csr7HeadsetFirmwareEnabled {
		return errors.New("untested single-file headset firmware path is not enabled")
	}
	image, err := loadCSR7HeadsetArchive(snapshot.path)
	if err != nil {
		return err
	}
	phase, expected := "", ""
	if prepared.Recovery {
		if err := validCSR7HeadsetRecovery(previous, device); err != nil {
			return fmt.Errorf("%w; refusing to replay writes", err)
		}
		phase, expected = previous.Phase, previous.TargetIdentitySHA256
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	wanted := fmt.Sprintf("%d.%d.%d", image.Version[0], image.Version[1], image.Version[2])
	fmt.Fprintln(os.Stderr, "WARNING: untested single-file headset firmware path. Physical installation and recovery are not yet qualified.")
	lastPercent := -1
	err = runCSR7SingleImageUpdate(ctx, &nativeExtendedCSRBackend{device: device}, image, phase, expected, func(identity csrExtendedIdentity, phase string) error {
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
	}, validateCSR7HeadsetConnection(device), "headset")
	if err == nil {
		fmt.Fprintf(os.Stderr, "Firmware %s read back from the same headset.\n", wanted)
	}
	return err
}
