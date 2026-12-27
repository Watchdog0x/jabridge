package firmware

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func dectProfileFor(t *testing.T, pid uint16) sitelDECTProfile {
	t.Helper()
	profile, ok := sitelDECTProfileForPID(pid)
	if !ok {
		t.Fatalf("no DECT profile for 0x%04x", pid)
	}
	return profile
}

func TestEngage65And45SEVendorSequenceByDefault(t *testing.T) {
	t.Setenv("JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE", "")
	engage65, engage45 := dectProfileFor(t, engage65BootPID), dectProfileFor(t, engage45SEBootPID)
	pro9450, pro920 := dectProfileFor(t, 0x1020), dectProfileFor(t, 0x1015)
	for _, tc := range []struct {
		archive *sitelDECTArchive
		want    bool
	}{
		{&sitelDECTArchive{Profile: engage75Profile, Engage75: &engage75Archive{}}, true},
		// A package for the Engage 75 update mode PID without the Engage 75
		// plan stays on the default sequence, as before.
		{&sitelDECTArchive{Profile: engage75Profile}, false},
		{&sitelDECTArchive{Profile: engage65}, true},
		{&sitelDECTArchive{Profile: engage45}, true},
		{&sitelDECTArchive{Profile: pro9450}, false},
		{&sitelDECTArchive{Profile: pro920}, false},
	} {
		if got := tc.archive.vendorSequence(); got != tc.want {
			t.Fatalf("%s (Engage 75 plan %v) vendorSequence = %v, want %v", tc.archive.Profile.Name, tc.archive.Engage75 != nil, got, tc.want)
		}
	}
	for _, tc := range []struct {
		profile sitelDECTProfile
		want    bool
	}{{engage75Profile, true}, {engage65, true}, {engage45, true}, {pro9450, false}, {pro920, false}} {
		if got := tc.profile.vendorLink(); got != tc.want {
			t.Fatalf("%s vendorLink = %v, want %v", tc.profile.Name, got, tc.want)
		}
	}
}

// entryCaptureIO keeps the management packets it is sent and never answers.
type entryCaptureIO struct{ packets [][]byte }

func (c *entryCaptureIO) Write(_ context.Context, packet []byte) error {
	c.packets = append(c.packets, append([]byte(nil), packet...))
	return nil
}

func (c *entryCaptureIO) Read(context.Context) ([]byte, error) {
	return nil, context.DeadlineExceeded
}

func TestEngage65And45SEUpdateModeCommandCarriesOp0ByDefault(t *testing.T) {
	t.Setenv("JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE", "")
	engage65, engage45 := dectProfileFor(t, engage65BootPID), dectProfileFor(t, engage45SEBootPID)
	// Engage 65, Engage 65 SE, and Engage 45 SE runtime PIDs send op 0 when vendor is true.
	for _, pid := range append(append([]uint16(nil), engage65.RuntimePIDs...), engage45.RuntimePIDs...) {
		if body := dectEnterBody(true, pid); !bytes.Equal(body, []byte{0}) {
			t.Fatalf("dectEnterBody(true, 0x%04x) = %x, want 00", pid, body)
		}
		if body := dectEnterBody(false, pid); body != nil {
			t.Fatalf("dectEnterBody(false, 0x%04x) = %x, want nil", pid, body)
		}
	}
	// Engage 75 keeps op 0; update mode PIDs and legacy Pro bases get none.
	for _, pid := range engage75Profile.RuntimePIDs {
		if body := dectEnterBody(true, pid); !bytes.Equal(body, []byte{0}) {
			t.Fatalf("Engage 75 dectEnterBody(true, 0x%04x) = %x, want 00", pid, body)
		}
	}
	for _, pid := range []uint16{engage75Profile.BootPID, engage65BootPID, engage45SEBootPID, 0x1040, 0x1021, 0x1016} {
		if body := dectEnterBody(true, pid); body != nil {
			t.Fatalf("dectEnterBody(true, 0x%04x) = %x, want nil", pid, body)
		}
	}
	// On the wire, Engage 65 and Engage 45 SE both send length 6 by default.
	for _, pid := range []uint16{0x1123, 0x1126} {
		capture := &entryCaptureIO{}
		if _, err := (&sitelRuntime{io: capture}).exchange(context.Background(), 1, 7, 0x80, dectEnterBody(true, pid)); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unanswered update mode command for 0x%04x returned %v", pid, err)
		}
		if len(capture.packets) != 1 || !bytes.Equal(capture.packets[0][:7], []byte{5, 1, 0, 1, 0x80 | 6, 7, 0}) {
			t.Fatalf("update mode command for 0x%04x = % x, want length 6", pid, capture.packets)
		}
	}
}

// stubbornEntryDECTBackend keeps the base in its application for the first
// update mode ticks, then hands over to the simulated world.
type stubbornEntryDECTBackend struct {
	*sitelDECTWorld
	refuse, probed int
}

func (b *stubbornEntryDECTBackend) wait(ctx context.Context, previous USBDevice, pid uint16) (USBDevice, error) {
	if pid == b.archive.Profile.BootPID && b.refuse > 0 {
		b.refuse--
		return USBDevice{}, context.DeadlineExceeded
	}
	if b.archive.Profile.runtime(pid) && b.saved != nil && b.saved.Phase == "entering-bootloader" {
		b.probed++
		return previous, nil
	}
	return b.sitelDECTWorld.wait(ctx, previous, pid)
}

func TestEngage65And45SEUpdateModeResendByDefault(t *testing.T) {
	t.Setenv("JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE", "")
	previous := commandLineRiskAccepted.Swap(true)
	defer commandLineRiskAccepted.Store(previous)
	run := func(profile sitelDECTProfile, refuse int) (*stubbornEntryDECTBackend, error) {
		w := makeSitelDECTWorld(profile)
		backend := &stubbornEntryDECTBackend{sitelDECTWorld: w, refuse: refuse}
		state := dectTestState(w)
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error {
			w.saved = &state
			return nil
		}, nil)
		return backend, err
	}

	for _, bootPID := range []uint16{engage65BootPID, engage45SEBootPID} {
		profile := dectProfileFor(t, bootPID)
		if backend, err := run(profile, 1); err != nil || backend.entries != 2 || backend.probed != 1 {
			t.Fatalf("%s by default: %d update mode commands after %d probes (%v), want 2 after 1", profile.Name, backend.entries, backend.probed, err)
		}
		if _, err := run(profile, engage75EntryAttempts); err == nil || !strings.Contains(err.Error(), "did not reconnect") {
			t.Fatalf("%s install passed after every update mode tick was missed: %v", profile.Name, err)
		}
	}

	// Legacy Pro models stay on the default sequence.
	pro9450 := dectProfileFor(t, 0x1020)
	if backend, err := run(pro9450, 1); err == nil || backend.entries != 1 || backend.probed != 0 {
		t.Fatalf("%s: %d update mode commands, %d probes, error %v; want 1, 0 and a failure", pro9450.Name, backend.entries, backend.probed, err)
	}
}

// flakyRestartDECTBackend fails the first identity reads after the restart,
// as a headset that is still registering with the base would.
type flakyRestartDECTBackend struct {
	*sitelDECTWorld
	failures, failed, calls int
}

func (b *flakyRestartDECTBackend) runtime(ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
	if b.saved != nil && b.saved.Phase == "booting-runtime" {
		b.calls++
		if b.failed < b.failures {
			b.failed++
			return sitelDECTIdentity{}, errors.New("headset still registering")
		}
	}
	return b.sitelDECTWorld.runtime(ctx, device, archive)
}

func TestEngage65And45SEPostRestartRetriesByDefault(t *testing.T) {
	t.Setenv("JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE", "")
	previous := commandLineRiskAccepted.Swap(true)
	defer commandLineRiskAccepted.Store(previous)
	run := func(profile sitelDECTProfile, failures int) (*flakyRestartDECTBackend, error) {
		w := makeSitelDECTWorld(profile)
		backend := &flakyRestartDECTBackend{sitelDECTWorld: w, failures: failures}
		state := dectTestState(w)
		err := runSitelDECTInstall(context.Background(), backend, w.base.device(), w.archive, &state, func() error {
			w.saved = &state
			return nil
		}, nil)
		return backend, err
	}

	for _, bootPID := range []uint16{engage65BootPID, engage45SEBootPID} {
		profile := dectProfileFor(t, bootPID)
		backend, err := run(profile, engage75PostRestartAttempts-1)
		if err != nil || backend.failed != engage75PostRestartAttempts-1 || backend.head.version != backend.archive.Manifest.Version {
			t.Fatalf("%s by default failed while the headset registered again: %d failures, headset %s, error %v", profile.Name, backend.failed, backend.head.version, err)
		}
		if backend, err := run(profile, 0); err != nil || backend.calls != 1 {
			t.Fatalf("%s post restart identity reads = %d (%v), want 1", profile.Name, backend.calls, err)
		}
		if _, err := run(profile, engage75PostRestartAttempts); err == nil || !strings.Contains(err.Error(), "post-restart DECT runtime identity") {
			t.Fatalf("%s install passed after every identity window failed: %v", profile.Name, err)
		}
	}

	// Legacy Pro models stay on single post restart attempt.
	pro9450 := dectProfileFor(t, 0x1020)
	if backend, err := run(pro9450, 1); err == nil || !strings.Contains(err.Error(), "post-restart DECT runtime identity") || backend.calls != 1 {
		t.Fatalf("%s: %d post restart identity reads, error %v; want 1 and a failure", pro9450.Name, backend.calls, err)
	}
}

func TestEngage65VendorPreflight(t *testing.T) {
	preflight := func(dockNAK bool) *vendorPreflightIO {
		return &vendorPreflightIO{handler: func(_ context.Context, _, class, _ byte) ([]byte, bool, error) {
			switch class {
			case engage75StatusClass:
				return []byte{0, 0}, false, nil
			case engage75CameraClass:
				return nil, true, nil
			}
			return []byte{0}, dockNAK, nil
		}}
	}
	for _, tc := range []struct {
		pid   uint16
		model string
	}{{0x1123, "engage 65"}, {0x1126, "engage 45 se"}, {0x1113, "engage 75"}} {
		model := dectProfileFor(t, tc.pid).vendorModel()
		err := (&sitelRuntime{io: preflight(false)}).dectVendorPreflight(context.Background(), model)
		if err == nil || err.Error() != tc.model+" headset is not docked; dock the headset in its base" {
			t.Fatalf("0x%04x undocked preflight = %v", tc.pid, err)
		}
		// A refused dock read stops the update too, as in Jabra's updater.
		err = (&sitelRuntime{io: preflight(true)}).dectVendorPreflight(context.Background(), model)
		if !errors.Is(err, errSitelRejected) || !strings.HasPrefix(err.Error(), tc.model+" headset dock state (class 0x0d, op 0x1c)") {
			t.Fatalf("0x%04x refused dock read = %v", tc.pid, err)
		}
	}
	err := (&sitelRuntime{io: preflight(false)}).engage75VendorPreflight(context.Background())
	if err == nil || err.Error() != "engage 75 headset is not docked; dock the headset in its base" {
		t.Fatalf("Engage 75 undocked preflight = %v", err)
	}
}
