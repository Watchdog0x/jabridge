package firmware

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"syscall"
	"time"
)

var (
	engage75HeadMainReturnTimeout     = 30 * time.Second
	engage75HeadMainReturnSettle      = time.Second
	engage75HeadMainReturnPollTimeout = 3 * time.Second
	engage75HeadMainReturnPollGap     = 100 * time.Millisecond

	engage75FinalRuntimeTimeout = 30 * time.Second
	engage75FinalRuntimePollGap = 200 * time.Millisecond
)

type engage75FinalRetryableError struct{ cause error }

func (e *engage75FinalRetryableError) Error() string { return e.cause.Error() }
func (e *engage75FinalRetryableError) Unwrap() error { return e.cause }

func isEngage75TransientFinalError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errSitelRejected) {
		return true
	}
	var errno syscall.Errno
	return errors.As(err, &errno)
}

func validateIfPresent(validate func() error) error {
	if validate == nil {
		return nil
	}
	return validate()
}

// Re-read the schema's selected fields after restart without forcing the
// previously unavailable IDENT fields into the old all-fields identity hash.
// Newly exposed DFU IDs must match measured boot evidence; upgraded 5.19.3
// headsets may expose their expected headset/archive PID at address 10, while
// an unqualified or display runtime PID stays unresolved.
func (r *sitelRuntime) verifyEngage75SelectedRuntime(ctx context.Context, device USBDevice, selected engage75SelectedIdentity, archive *sitelDECTArchive, validate func() error) error {
	if selected.validate() != nil || device.ProductID != selected.RuntimePID || device.VendorID != JabraVendorID || device.ViaDongle || device.Serial == "" || engage75Digest(device.Serial) != selected.USBSerialSHA256 || filepath.Base(device.SysPath) != selected.USBPort {
		return errors.New("engage 75 selected USB identity changed")
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return validate()
	}
	image := observeDECT(ctx, r, func() error { return validateIfPresent(validate) }, 10, 15, 0, func(data []byte) (sitelDeviceInfo, error) {
		return decodeSitelInfoForEndpoint(data, false)
	})
	if image.State != dectMeasured || image.Value.ID != 0x0b0e1116 || image.Value.Mode != 1 {
		err := fmt.Errorf("engage 75 final headset image/Main mode did not verify: %w", errors.Join(errors.New("missing or contradictory image observation"), image.cause))
		if (image.State == dectTimedOut || image.State == dectRejected || image.State == dectTransportFailed) &&
			!errors.Is(image.cause, ErrDECTInspectionChanged) && ctx.Err() == nil && validateIfPresent(validate) == nil {
			return &engage75FinalRetryableError{cause: err}
		}
		return err
	}
	query := func(address, op byte) ([]byte, error) {
		if err := check(); err != nil {
			return nil, fmt.Errorf("engage 75 final runtime check (address %d, op 0x%02x): %w", address, op, err)
		}
		data, err := r.query(ctx, address, op)
		if changed := check(); changed != nil {
			return nil, fmt.Errorf("engage 75 final runtime check (address %d, op 0x%02x): %w", address, op, changed)
		}
		if err != nil {
			wrapped := fmt.Errorf("engage 75 final runtime check (address %d, op 0x%02x): %w", address, op, err)
			if isEngage75TransientFinalError(err) {
				return nil, &engage75FinalRetryableError{cause: wrapped}
			}
			return nil, wrapped
		}
		return data, nil
	}
	for _, field := range []struct {
		address, op byte
		expected    uint16
	}{{1, 0x11, selected.RuntimePID}, {1, 0x13, selected.BootPID}} {
		data, err := query(field.address, field.op)
		if err != nil {
			return err
		}
		value, err := decodeDECTProductID(data)
		if err != nil || value != field.expected {
			return errors.New("engage 75 base identity did not verify")
		}
	}
	data, err := query(1, 0x14)
	if err != nil {
		return err
	}
	if err := validateDECTProtocols(data); err != nil {
		return err
	}
	for _, field := range []struct {
		address byte
		variant string
	}{{1, selected.BaseVariant}, {10, selected.HeadVariant}, {3, selected.DisplayVariant}} {
		data, err := query(field.address, 2)
		if err != nil {
			return err
		}
		value, err := decodeDECTVariant(data)
		if err != nil || value != field.variant {
			return errors.New("engage 75 component variant changed")
		}
	}
	data, err = query(10, 1)
	if err != nil {
		return err
	}
	serial, err := decodeDECTSerial(data)
	if err != nil || engage75Digest(serial) != selected.HeadSerialSHA256 {
		return errors.New("engage 75 docked headset changed")
	}
	// A new serial on the display is additional evidence, not a replacement for
	// original selected fields. Parsing it is mandatory when it becomes readable.
	data, err = query(3, 1)
	if err == nil {
		if _, err = decodeDECTSerial(data); err != nil {
			return err
		}
	} else if !errors.Is(err, errSitelRejected) {
		return err
	}
	for _, address := range []byte{10, 3} {
		data, err := query(address, 0x11)
		if err == nil {
			value, decodeErr := decodeDECTProductID(data)
			if decodeErr != nil {
				return fmt.Errorf("engage 75 final runtime check (address %d, op 0x11): %w", address, decodeErr)
			}
			expectedHeadset := address == 10 && (value == archive.Profile.HeadsetImagePID || SupportsWirelessFirmware(selected.RuntimePID, value))
			if !expectedHeadset {
				return fmt.Errorf("engage 75 address %d now exposes an unexpected runtime product ID (0x%04x); its mapping needs review", address, value)
			}
		} else if !errors.Is(err, errSitelRejected) {
			return err
		}
		data, err = query(address, 0x13)
		if err == nil {
			value, decodeErr := decodeDECTProductID(data)
			expected := archive.Profile.HeadsetImagePID
			if address == 3 {
				expected = archive.Profile.MMIImagePID
			}
			if decodeErr != nil || value != expected {
				return errors.New("engage 75 newly readable boot identity contradicts the measured image")
			}
		} else if !errors.Is(err, errSitelRejected) {
			return err
		}
	}
	// Check every firmware/resource version from actual runtime, including radio
	// and both sound prompt packs. Base reappearance alone is never completion.
	versions := engage75Versions{}
	for _, field := range []struct {
		address, op byte
		target      *string
	}{{1, 3, &versions.Base}, {10, 3, &versions.Head}, {3, 3, &versions.Display}, {2, 3, &versions.Radio}, {1, 9, &versions.Graphics}, {1, 6, &versions.Language}, {10, 0x21, &versions.HeadTunes}, {1, 0x21, &versions.BaseTunes}} {
		data, err := query(field.address, field.op)
		if err != nil {
			return err
		}
		*field.target, err = decodeDECTVersionObservation(data)
		if err != nil {
			return err
		}
	}
	identity := sitelDECTIdentity{Base: sitelIdentity{Version: versions.Base}, Headset: sitelIdentity{Version: versions.Head}, MMI: sitelIdentity{Version: versions.Display}, RadioVersion: versions.Radio, Graphics: versions.Graphics, Language: versions.Language, HeadsetTunes: versions.HeadTunes, BaseTunes: versions.BaseTunes}
	if !dectVersionsMatch(identity, archive) {
		return errors.New("engage 75 component versions did not verify after restart")
	}
	for _, field := range []struct{ address, op, expected byte }{{1, 7, selected.LanguageRegion}, {1, 0x22, selected.BaseRegion}, {10, 0x22, selected.HeadRegion}} {
		data, err := query(field.address, field.op)
		if err != nil {
			return err
		}
		value, err := decodeDECTRegion(data)
		if err != nil || value != field.expected {
			return errors.New("engage 75 firmware region changed")
		}
	}
	return check()
}

func (nativeSitelDECTBackend) previewEnter(ctx context.Context, device USBDevice) error {
	if err := requireHardwareWrites(); err != nil {
		return managementNotSent(err)
	}
	r, closeConnection, err := openSitelRuntime(device)
	if err != nil {
		return managementNotSent(err)
	}
	defer func() { _ = closeConnection() }()
	// Unlike the old entry adapter, keep an absent reply as ambiguous. The
	// executor may observe the expected attachment, but never replay this entry.
	_, err = r.exchange(ctx, 1, 7, 0x80, nil)
	return err
}

func retryEngage75PreviewVerifyRuntime(ctx context.Context, timeout, gap time.Duration, validate func() error, attempt func(context.Context) error, sleep func(context.Context, time.Duration) error) error {
	if sleep == nil {
		sleep = waitDFU
	}
	ready, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateIfPresent(validate); err != nil {
			return err
		}
		if err := ready.Err(); err != nil {
			if last != nil {
				return fmt.Errorf("engage 75 final runtime did not become ready within %s: %w", timeout, last)
			}
			return err
		}
		err := attempt(ready)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if valErr := validateIfPresent(validate); valErr != nil {
			return valErr
		}
		var retryable *engage75FinalRetryableError
		if !errors.As(err, &retryable) {
			return err
		}
		last = err
		if ready.Err() != nil {
			return fmt.Errorf("engage 75 final runtime did not become ready within %s: %w", timeout, last)
		}
		if sleepErr := sleep(ready, gap); sleepErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("engage 75 final runtime did not become ready within %s: %w", timeout, last)
		}
	}
}

func (nativeSitelDECTBackend) previewVerifyRuntime(ctx context.Context, device USBDevice, selected engage75SelectedIdentity, archive *sitelDECTArchive) error {
	validate := func() error { return validateUSBDevice(device) }
	return retryEngage75PreviewVerifyRuntime(ctx, engage75FinalRuntimeTimeout, engage75FinalRuntimePollGap, validate, func(attemptCtx context.Context) error {
		r, closeConnection, err := openSitelRuntime(device)
		if err != nil {
			if valErr := validate(); valErr != nil {
				return valErr
			}
			return &engage75FinalRetryableError{cause: err}
		}
		defer func() { _ = closeConnection() }()
		return r.verifyEngage75SelectedRuntime(attemptCtx, device, selected, archive, validate)
	}, waitDFU)
}

// An ACK confirms delivery, not the resulting program. Wait briefly for the
// headset to restart into Main and poll op=0 on the still-bound base transport
// before issuing the base return command. Never resend op=5, and do not compare
// loader geometry with Main geometry; firmware can change it.
func verifyEngage75HeadMain(ctx context.Context, peer sitelRequest, validate func() error, sleep func(context.Context, time.Duration) error) error {
	if sleep == nil {
		sleep = waitDFU
	}
	ready, cancel := context.WithTimeout(ctx, engage75HeadMainReturnTimeout)
	defer cancel()
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateIfPresent(validate); err != nil {
			return err
		}
		return ready.Err()
	}
	if err := check(); err != nil {
		return err
	}
	if engage75HeadMainReturnSettle > 0 {
		if err := sleep(ready, engage75HeadMainReturnSettle); err != nil {
			if valErr := validateIfPresent(validate); valErr != nil {
				return valErr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("engage 75 headset Main settle wait (address 10): %w", err)
		}
	}
	var lastMode byte
	haveMode := false
	for {
		if err := check(); err != nil {
			if haveMode && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return fmt.Errorf("engage 75 headset did not verify in Main after return (still mode %d); base return was not sent", lastMode)
			}
			return err
		}
		reqCtx, stopPoll := context.WithTimeout(ready, engage75HeadMainReturnPollTimeout)
		raw, err := peer.request(reqCtx, 0, nil)
		stopPoll()
		if valErr := validateIfPresent(validate); valErr != nil {
			return valErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errSitelRejected)) && ready.Err() == nil {
				if sleepErr := sleep(ready, engage75HeadMainReturnPollGap); sleepErr != nil {
					if valErr := validateIfPresent(validate); valErr != nil {
						return valErr
					}
					if ctx.Err() != nil {
						return ctx.Err()
					}
					return fmt.Errorf("engage 75 headset Main check (address 10, op 0x00): %w", err)
				}
				continue
			}
			return fmt.Errorf("engage 75 headset Main check (address 10, op 0x00): %w", err)
		}
		info, err := decodeSitelInfoForEndpoint(raw, false)
		if err != nil || info.ID != 0x0b0e1116 || info.Mode > 1 {
			return errors.New("engage 75 headset did not verify in Main after return; base return was not sent")
		}
		if info.Mode == 1 {
			return nil
		}
		lastMode, haveMode = info.Mode, true
		if sleepErr := sleep(ready, engage75HeadMainReturnPollGap); sleepErr != nil {
			if valErr := validateIfPresent(validate); valErr != nil {
				return valErr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("engage 75 headset did not verify in Main after return; base return was not sent")
		}
	}
}
