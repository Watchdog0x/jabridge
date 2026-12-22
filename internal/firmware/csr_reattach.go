package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"
)

// csrOTACommitting marks a generic CSR recovery record whose commit may have
// been sent. TargetIdentitySHA256 then holds the USB attachment fingerprint
// captured just before the commit, so a later run can tell whether the device
// has reconnected since. The name avoids the Link 390 "csr7-" phases.
const csrOTACommitting = "csr-ota-committing"

// errCSRCommitUnconfirmed marks a transfer whose commit was sent but whose new
// firmware version has not been read back. The recovery record is kept.
var errCSRCommitUnconfirmed = errors.New("firmware commit is unconfirmed")

// csrReattachSteps are the observations made while waiting for the device to
// return after a commit. verifyCSRReattach fills them from sysfs and the bound
// hidraw interface; tests can swap them out.
type csrReattachSteps struct {
	originalGone func() bool
	enumerate    func() ([]USBDevice, error)
	readVersion  func(device USBDevice, timeout time.Duration) (string, error)
	wait         func(ctx context.Context) error
}

func verifyCSRReattach(original USBDevice, address byte, wanted string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return awaitCSRReattach(ctx, original, wanted, csrReattachSteps{
		// A still-present original attachment is not evidence of a reboot.
		originalGone: func() bool { return validateUSBDevice(original) != nil },
		enumerate:    enumerateBoundUSB,
		readVersion: func(device USBDevice, timeout time.Duration) (string, error) {
			return readBoundFirmwareVersion(device, address, timeout)
		},
		wait: func(ctx context.Context) error { return waitDFU(ctx, 100*time.Millisecond) },
	})
}

func awaitCSRReattach(ctx context.Context, original USBDevice, wanted string, steps csrReattachSteps) error {
	returned := false
	var lastErr error
	for {
		if steps.originalGone() {
			devices, err := steps.enumerate()
			if err != nil {
				return err
			}
			for _, device := range devices {
				if device.SysPath != original.SysPath || device.VendorID != original.VendorID || device.ProductID != original.ProductID {
					continue
				}
				if original.Serial != "" && device.Serial != original.Serial {
					return firmwareHistoryError("identity-changed", errors.New("reconnected firmware target has a different serial identity"))
				}
				returned = true
				readTimeout := time.Second
				if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
					readTimeout = min(readTimeout, max(time.Millisecond, time.Until(deadline)))
				}
				version, err := steps.readVersion(device, readTimeout)
				if err != nil {
					// udev may still be applying the access rule to the new
					// node, so keep trying, but report the cause at the deadline.
					lastErr = err
					continue
				}
				if version != wanted {
					return firmwareHistoryError("version-mismatch", fmt.Errorf("installed firmware reads %s, expected %s", version, wanted))
				}
				fmt.Printf("Firmware %s installed and read back from the selected USB port.\n", version)
				return nil
			}
		}
		if err := steps.wait(ctx); err != nil {
			if returned && lastErr != nil {
				return unreadableAfterCommit(wanted, lastErr)
			}
			return fmt.Errorf("%w: selected device did not reboot and return firmware %s: %w", errCSRCommitUnconfirmed, wanted, err)
		}
	}
}

// unreadableAfterCommit reports a device that came back but could not be
// queried, instead of claiming that it never returned.
func unreadableAfterCommit(wanted string, err error) error {
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w: the device came back on the same USB port, but this user cannot open it to confirm firmware %s; install Jabridge's device access rule (jabridge setup) and reconnect USB: %w", errCSRCommitUnconfirmed, wanted, err)
	}
	return fmt.Errorf("%w: the device came back on the same USB port, but its firmware version could not be read to confirm %s: %w", errCSRCommitUnconfirmed, wanted, err)
}

func readBoundFirmwareVersion(device USBDevice, address byte, timeout time.Duration) (string, error) {
	transport, err := openBoundManagement(device)
	if err != nil {
		return "", err
	}
	defer func() { _ = transport.Close() }()
	return QueryFirmwareVersion(transport, address, 1, timeout)
}

// confirmCSRCommitRecord settles a committing-phase record without writing.
// It returns true when the device has reconnected since the commit and reads
// the wanted version, and false when it reconnected with other firmware, where
// replaying the archive repeats the first attempt.
func confirmCSRCommitRecord(previous firmwareRecoveryState, attachment string, readVersion func() (string, error), wanted string) (bool, error) {
	if attachment == "" {
		return false, fmt.Errorf("%w: firmware target has no captured attachment", errCSRCommitUnconfirmed)
	}
	if attachment == previous.TargetIdentitySHA256 {
		return false, firmwareHistoryError("recovery-required", fmt.Errorf("%w and the device has not reconnected since; no commands were repeated; reconnect USB and run the same install again", errCSRCommitUnconfirmed))
	}
	version, err := readVersion()
	if err != nil {
		return false, unreadableAfterCommit(wanted, err)
	}
	return version == wanted, nil
}

func validCSROTACommitRecovery(state firmwareRecoveryState) error {
	if state.Phase != csrOTACommitting || state.Protocol != 0 || state.USBPort == "" {
		return errors.New("invalid CSR commit recovery state")
	}
	digest, err := hex.DecodeString(state.TargetIdentitySHA256)
	if err != nil || len(digest) != sha256.Size {
		return errors.New("invalid CSR commit attachment identity")
	}
	return nil
}
