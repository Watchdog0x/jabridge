package firmware

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"time"
)

// Jabra's own updater (GNFwuManager in Jabra Firmware Update 2.24.5) checks that
// the Engage 75 base is not busy and that the headset is docked, re-sends the
// update-mode command while the base stays in its application, never switches
// the display, and gives the headset a slower mode switch than Jabridge did.
// The vendor path below follows that sequence for the ordinary installer.
//
// Jabra's updater runs the Engage 65 through the same sequence: its target
// builder takes the same branch for update-mode PIDs 0x1111 and 0x1119, and
// its device table gives every Engage 65 PID the same update entries as the
// Engage 75 (gnp_write entry, dockable headset). The Engage 65 has no display
// and no Bluetooth radio, so only the base and headset steps apply to it.
//
// The Engage 45 SE (update-mode PID 0x1125) gets the same treatment. Jabra's
// target builder sends it down its generic branch rather than the 0x1111 and
// 0x1119 one, but that ends with the same four targets at the same addresses,
// its device table entry matches the Engage 65's, and nothing else in the
// sequence checks its PID.
//
// Engage 65 / 65 SE has been verified on physical hardware (issue #68) and
// uses the vendor sequence by default. Engage 45 SE has not been tested on
// hardware yet, so it stays behind this environment variable (kept under its
// existing name for backwards compatibility) and otherwise uses the default
// sequence.
const engage65VendorSequenceEnv = "JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE"

var engage65VendorSequenceEnabled = os.Getenv(engage65VendorSequenceEnv) == link390FirmwareAck

// engage65BootPID is the Engage 65 / 65 SE update mode PID.
const engage65BootPID uint16 = 0x1119

// engage45SEBootPID is the Engage 45 SE update mode PID.
const engage45SEBootPID uint16 = 0x1125

// engage65VendorSequence reports whether this profile uses the vendor sequence
// outside Engage 75: Engage 65 / 65 SE uses it by default, while Engage 45 SE
// requires `JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE`.
func (p sitelDECTProfile) engage65VendorSequence() bool {
	return p.BootPID == engage65BootPID || (engage65VendorSequenceEnabled && p.BootPID == engage45SEBootPID)
}

// vendorSequence reports whether this archive runs the sequence below.
func (a *sitelDECTArchive) vendorSequence() bool {
	return a.Engage75 != nil || a.Profile.engage65VendorSequence()
}

// vendorLink reports whether a loader session for this model gets the link
// handling of Jabra's updater.
func (p sitelDECTProfile) vendorLink() bool {
	return p.BootPID == engage75Profile.BootPID || p.engage65VendorSequence()
}

// engage65VendorRuntime reports whether pid is an Engage 65 / 65 SE base, or
// an enabled Engage 45 SE base, running in its application.
func engage65VendorRuntime(pid uint16) bool {
	profile, ok := sitelDECTProfileForPID(pid)
	return ok && profile.runtime(pid) && profile.engage65VendorSequence()
}

// vendorModel names a model on that sequence in its errors.
func (p sitelDECTProfile) vendorModel() string {
	switch p.BootPID {
	case engage65BootPID:
		return "engage 65"
	case engage45SEBootPID:
		return "engage 45 se"
	}
	return "engage 75"
}

const (
	engage75DockedClass byte = 0x0d
	engage75DockedOp    byte = 0x1c
	engage75StatusClass byte = 0x12
	engage75StatusOp    byte = 0x00
	engage75BusyBit          = 0x0004
	// Jabra's busy check also reads GNP_VIDEO_CAMERA_STATUS on every device.
	engage75CameraClass byte = 0x26
	engage75CameraOp    byte = 0x1d
	// Jabra's updater gives up on the third update-mode tick.
	engage75EntryAttempts = 3
	// Each runtime identity window is 15 s, so four give the headset about a
	// minute to re-register after the restart.
	engage75PostRestartAttempts = 4
)

// Jabra's timings, kept as variables so tests can shorten them: the
// update-mode command is re-sent every 30 s while the base is still in its
// application, every FWU request has a 10 s timer, and the headset has the
// 60 s device-present budget to reach its loader.
var (
	engage75EntryTick             = 30 * time.Second
	engage75EntryProbe            = 500 * time.Millisecond
	engage75FWURequestTimeout     = 10 * time.Second
	engage75HeadsetSwitchBudget   = 60 * time.Second
	engage75HeadsetSwitchSettle   = time.Second
	engage75PostRestartRadioDelay = 2 * time.Second
)

type sitelDECTAttachmentChecker interface {
	stillAttached(USBDevice) bool
}

// engage75VendorPreflight runs the checks Jabra's updater makes before an
// Engage 75 update: the base must not report itself busy, and the headset must
// be docked.
func (r *sitelRuntime) engage75VendorPreflight(ctx context.Context) error {
	return r.dectVendorPreflight(ctx, "engage 75")
}

// dectVendorPreflight is the same check for any model on Jabra's sequence;
// model names it in the errors.
func (r *sitelRuntime) dectVendorPreflight(ctx context.Context, model string) error {
	const base byte = 1
	busy, err := r.exchange(ctx, base, engage75StatusClass, 0x40, []byte{engage75StatusOp})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && len(busy) >= 2 && binary.LittleEndian.Uint16(busy)&engage75BusyBit != 0 {
		return firmwareHistoryError("device-busy", fmt.Errorf("%s base is busy; end calls and stop audio first", model))
	}
	// Jabra's IsBusy then reads the camera status at addresses 1 and 2: a
	// non-zero first byte means busy, and a failed read ends the check as not
	// busy.
	for _, address := range []byte{base, 2} {
		camera, err := r.exchange(ctx, address, engage75CameraClass, 0x40, []byte{engage75CameraOp})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			break
		}
		if len(camera) >= 1 && camera[0] != 0 {
			return firmwareHistoryError("device-busy", fmt.Errorf("%s base is busy; end calls and stop audio first", model))
		}
	}
	docked, err := r.exchange(ctx, base, engage75DockedClass, 0x40, []byte{engage75DockedOp})
	if err != nil {
		return fmt.Errorf("%s headset dock state (class 0x%02x, op 0x%02x): %w", model, engage75DockedClass, engage75DockedOp, err)
	}
	if len(docked) < 1 || docked[0] == 0 {
		return firmwareHistoryError("not-docked", fmt.Errorf("%s headset is not docked; dock the headset in its base", model))
	}
	return nil
}

// afterRestart returns the backend for the identity read after the restart.
// Jabra's updater makes no busy or dock check after the reboot, so the vendor
// preflight is dropped there; the identity and version checks still run.
func afterRestart(backend sitelDECTBackend) sitelDECTBackend {
	if native, ok := backend.(nativeSitelDECTBackend); ok {
		native.vendor = false
		return native
	}
	return backend
}

// enterEngage75Bootloader waits for the base to come back as the bootloader at
// the same USB location. Like Jabra's updater it re-sends the update-mode
// command when the base is still in its application after a tick.
func enterEngage75Bootloader(ctx context.Context, backend sitelDECTBackend, device USBDevice, address byte, bootPID uint16) (USBDevice, error) {
	var last error
	for attempt := 1; attempt <= engage75EntryAttempts; attempt++ {
		wait, cancel := context.WithTimeout(ctx, engage75EntryTick)
		next, err := backend.wait(wait, device, bootPID)
		cancel()
		if err == nil {
			return next, nil
		}
		if ctx.Err() != nil {
			return USBDevice{}, ctx.Err()
		}
		last = err
		if attempt == engage75EntryAttempts {
			break
		}
		runtime := device
		attached := false
		if checker, ok := backend.(sitelDECTAttachmentChecker); ok {
			attached = checker.stillAttached(device)
		}
		if !attached {
			probe, cancel := context.WithTimeout(ctx, engage75EntryProbe)
			var probeErr error
			runtime, probeErr = backend.wait(probe, device, device.ProductID)
			cancel()
			if probeErr != nil {
				if ctx.Err() != nil {
					return USBDevice{}, ctx.Err()
				}
				continue
			}
			device = runtime
		}
		if err := backend.enter(ctx, runtime, address); err != nil {
			if ctx.Err() != nil {
				return USBDevice{}, ctx.Err()
			}
			if sitelDisconnect(err) {
				continue
			}
			return USBDevice{}, fmt.Errorf("re-send DECT update-mode command (attempt %d): %w", attempt+1, err)
		}
	}
	return USBDevice{}, fmt.Errorf("DECT base did not reconnect as USB 0x%04x after %d tries: %w", bootPID, engage75EntryAttempts, last)
}

// switchEngage75Headset moves the docked headset into its loader the way
// Jabra's updater does. It waits for the mode-switch reply, or 10 s without
// one, then 1 s, then polls one GetInfo at a time with a 10 s timeout. A
// headset still in Main mode gets the switch again. A refused poll means the
// headset is gone.
func switchEngage75Headset(ctx context.Context, backend sitelDECTBackend, peer sitelRequest, info sitelDeviceInfo, expected uint32) (sitelDeviceInfo, error) {
	budget, cancel := context.WithTimeout(ctx, engage75HeadsetSwitchBudget)
	defer cancel()
	for info.Mode == 1 {
		request, stop := context.WithTimeout(budget, engage75FWURequestTimeout)
		_, err := peer.request(request, 5, []byte{3})
		stop()
		switch {
		case err == nil:
			if err := backend.sleep(budget, engage75HeadsetSwitchSettle); err != nil {
				return info, fmt.Errorf("prepare DECT endpoint (address %d, wait after mode switch): %w", dectHeadsetAddress, err)
			}
		case errors.Is(err, context.DeadlineExceeded) && budget.Err() == nil:
			// No mode-switch reply within 10 s: Jabra's updater polls anyway.
		default:
			return info, fmt.Errorf("prepare DECT endpoint (address %d, mode switch, op 0x05): %w", dectHeadsetAddress, err)
		}
		for {
			request, stop := context.WithTimeout(budget, engage75FWURequestTimeout)
			data, err := peer.request(request, 0, nil)
			stop()
			if errors.Is(err, context.DeadlineExceeded) && budget.Err() == nil {
				continue
			}
			if errors.Is(err, errSitelRejected) {
				return info, fmt.Errorf("prepare DECT endpoint (address %d, bootloader mode-switch poll, op 0x00): headset not connected: %w", dectHeadsetAddress, err)
			}
			if err != nil {
				return info, fmt.Errorf("prepare DECT endpoint (address %d, bootloader mode-switch poll, op 0x00): %w", dectHeadsetAddress, err)
			}
			if info, err = decodeSitelInfoForEndpoint(data, false); err != nil {
				return info, fmt.Errorf("prepare DECT endpoint (address %d, decode op 0x00): %w", dectHeadsetAddress, err)
			}
			if info.ID != expected {
				return info, firmwareHistoryError("identity-changed", fmt.Errorf("prepare DECT endpoint (address %d, op 0x00): DECT bootloader component image ID mismatch", dectHeadsetAddress))
			}
			break
		}
	}
	return info, nil
}

// engage75VendorEndpointInfo reads one component in the bootloader session the
// way Jabra's updater does: one GetInfo with a 10 s timeout, a mode switch only
// for a headset still in Main mode, and never one for the display.
func engage75VendorEndpointInfo(ctx context.Context, backend sitelDECTBackend, peer sitelRequest, address byte, expected uint32) (sitelDeviceInfo, error) {
	request, stop := context.WithTimeout(ctx, engage75FWURequestTimeout)
	data, err := peer.request(request, 0, nil)
	stop()
	if err != nil {
		return sitelDeviceInfo{}, fmt.Errorf("prepare DECT endpoint (address %d, bootloader GetInfo, op 0x00): %w", address, err)
	}
	info, err := decodeSitelInfoForEndpoint(data, address == 1)
	if err != nil {
		return info, fmt.Errorf("prepare DECT endpoint (address %d, decode op 0x00): %w", address, err)
	}
	if info.ID != expected {
		return info, firmwareHistoryError("identity-changed", fmt.Errorf("prepare DECT endpoint (address %d, op 0x00): DECT bootloader component image ID mismatch", address))
	}
	switch {
	case address == dectHeadsetAddress && info.Mode == 1:
		return switchEngage75Headset(ctx, backend, peer, info, expected)
	case address == 1 && info.Mode == 1:
		return info, fmt.Errorf("prepare DECT endpoint (address %d, op 0x00): DECT base is still in application mode", address)
	}
	return info, nil
}

// dectImagePID is the update-mode image ID expected at a DECT GNP address.
func dectImagePID(profile sitelDECTProfile, address byte) uint16 {
	switch address {
	case dectHeadsetAddress:
		return profile.HeadsetImagePID
	case engage75DisplayAddress:
		return profile.MMIImagePID
	case engage75RadioAddress:
		return profile.USBImagePID
	}
	return profile.BootPID
}
