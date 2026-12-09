package firmware

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Opt-in runtime GetInfo covers non-legacy Sitel DECT runtime bases
// (Engage 75/75 SE, Engage 65/65 SE, Engage 45 SE).
// GetInfo image IDs are not runtime PIDs or installation authorization.
func DECTImageInfoSupported(pid uint16) bool {
	profile, ok := sitelDECTProfileForPID(pid)
	return ok && profile.runtime(pid) && !profile.Legacy
}

type dectImageInfoTarget struct {
	role    string
	address byte
	image   uint16
}

func dectImageInfoTargets(profile sitelDECTProfile) []dectImageInfoTarget {
	targets := []dectImageInfoTarget{
		{role: "base", address: 1, image: profile.BootPID},
		{role: "headset", address: dectHeadsetAddress, image: profile.HeadsetImagePID},
	}
	if profile.MMIImagePID != 0 {
		targets = append(targets, dectImageInfoTarget{role: "display", address: engage75DisplayAddress, image: profile.MMIImagePID})
	}
	return targets
}

type dectInfoReadOnlyIO struct {
	next             csrStageIO
	validate         func() error
	allowedAddresses []byte
	changed          bool
}

func (g *dectInfoReadOnlyIO) Write(ctx context.Context, packet []byte) error {
	if g.changed {
		return managementNotSent(ErrDECTInspectionChanged)
	}
	allowed := g.allowedAddresses
	if len(allowed) == 0 {
		allowed = []byte{1, dectHeadsetAddress, engage75DisplayAddress}
	}
	if len(packet) != 64 || packet[0] != 5 || packet[2] != 0 || packet[3] == 0 ||
		packet[4] != 0x46 || packet[5] != 15 || packet[6] != 0 ||
		!slices.Contains(allowed, packet[1]) {
		return managementNotSent(errors.New("outside the runtime GetInfo read allowlist"))
	}
	for _, value := range packet[7:] {
		if value != 0 {
			return managementNotSent(errors.New("runtime GetInfo cannot carry arguments"))
		}
	}
	if err := ctx.Err(); err != nil {
		return managementNotSent(err)
	}
	if err := g.validate(); err != nil {
		g.changed = true
		return managementNotSent(ErrDECTInspectionChanged)
	}
	return g.next.Write(ctx, packet)
}

func (g *dectInfoReadOnlyIO) Read(ctx context.Context) ([]byte, error) {
	if g.changed {
		return nil, ErrDECTInspectionChanged
	}
	data, err := g.next.Read(ctx)
	if g.validate() != nil {
		g.changed = true
		return nil, ErrDECTInspectionChanged
	}
	return data, err
}

// InspectDECTImageInfo sends only existing device-info requests through the
// normal management connection. It never opens HP or changes device mode.
func InspectDECTImageInfo(ctx context.Context, binding *ControlBinding) ([]DECTComponentCheck, error) {
	if binding == nil || !DECTImageInfoSupported(binding.device.ProductID) ||
		binding.device.VendorID != JabraVendorID || binding.device.ViaDongle {
		return nil, errors.New("runtime GetInfo requires a bound Engage DECT runtime base")
	}
	if binding.Validate() != nil {
		return nil, ErrDECTInspectionChanged
	}
	transport, err := binding.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = transport.Close() }()
	runtime := sitelRuntimeFromManagement(transport)
	return inspectDECTImageInfo(ctx, binding.device, runtime.io, binding.Validate, 3*time.Second, 25*time.Second)
}

func inspectDECTImageInfo(ctx context.Context, device USBDevice, io csrStageIO, validate func() error, queryTimeout, totalTimeout time.Duration) ([]DECTComponentCheck, error) {
	profile, ok := sitelDECTProfileForPID(device.ProductID)
	if device.VendorID != JabraVendorID || device.ViaDongle || !ok || !profile.runtime(device.ProductID) || profile.Legacy || device.attachment == nil {
		return nil, errors.New("unsupported runtime GetInfo target")
	}
	if validate() != nil {
		return nil, ErrDECTInspectionChanged
	}
	bounded, cancel := context.WithTimeout(ctx, totalTimeout)
	defer cancel()
	targets := dectImageInfoTargets(profile)
	allowedAddresses := make([]byte, 0, len(targets))
	for _, target := range targets {
		allowedAddresses = append(allowedAddresses, target.address)
	}
	guard := &dectInfoReadOnlyIO{next: io, validate: validate, allowedAddresses: allowedAddresses}
	runtime := &sitelRuntime{io: guard}
	var checks []DECTComponentCheck
	for _, target := range targets {
		check := DECTComponentCheck{Role: target.role, Address: target.address, Query: "runtime GetInfo (0x0f/0x00)", Step: "opt-in image observation", State: "INFO"}
		if bounded.Err() != nil {
			check.State, check.Detail = "NOT TESTED", "check cancelled or time budget ended; no request sent"
			checks = append(checks, check)
			continue
		}
		start := time.Now()
		data, err := runtime.exchangeTimeout(bounded, target.address, 15, 0x40, []byte{0}, queryTimeout)
		check.ElapsedMS = time.Since(start).Milliseconds()
		if guard.changed || errors.Is(err, ErrDECTInspectionChanged) || validate() != nil {
			return nil, ErrDECTInspectionChanged
		}
		switch {
		case errors.Is(err, errSitelRejected):
			check.Detail = "request rejected; runtime GetInfo support is unknown"
		case errors.Is(err, context.DeadlineExceeded):
			check.Detail = "timeout; runtime GetInfo support is unknown"
		case errors.Is(err, context.Canceled):
			check.Detail = "cancelled; runtime GetInfo support is unknown"
		case err != nil:
			check.Detail = "transport or reply error; runtime GetInfo support is unknown"
		default:
			info, decodeErr := decodeSitelInfoForEndpoint(data, target.address == 1)
			if decodeErr != nil {
				check.State, check.Detail = "BLOCKED", fmt.Sprintf("invalid device-info (%d bytes or unsupported geometry/mode); no image ID established", len(data))
			} else {
				versionDetail := ""
				if info.VersionTriplet != "" {
					versionDetail = fmt.Sprintf("; version %s", info.VersionTriplet)
				}
				check.Detail = fmt.Sprintf("measured runtime GetInfo image ID %04x:%04x; mode %d; sector %d bytes; write block %d bytes%s; expected image %04x:%04x; observation only, not update approval", info.ID>>16, info.ID&0xffff, info.Mode, info.SectorSize, info.WriteSize, versionDetail, JabraVendorID, target.image)
				if info.ID != uint32(JabraVendorID)<<16|uint32(target.image) {
					check.State = "BLOCKED"
					check.Detail += "; does not match the expected image"
				}
			}
		}
		checks = append(checks, check)
	}
	if guard.changed || validate() != nil {
		return nil, ErrDECTInspectionChanged
	}
	return checks, nil
}
