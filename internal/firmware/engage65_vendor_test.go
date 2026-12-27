package firmware

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// setEngage65VendorSequence sets the Engage 45 SE opt in flag for one test.
func setEngage65VendorSequence(t *testing.T, enabled bool) {
	t.Helper()
	old := engage65VendorSequenceEnabled
	t.Cleanup(func() { engage65VendorSequenceEnabled = old })
	engage65VendorSequenceEnabled = enabled
}

func dectProfileFor(t *testing.T, pid uint16) sitelDECTProfile {
	t.Helper()
	profile, ok := sitelDECTProfileForPID(pid)
	if !ok {
		t.Fatalf("no DECT profile for 0x%04x", pid)
	}
	return profile
}

func TestEngage65VendorSequenceDefaultAndEngage45OptIn(t *testing.T) {
	engage65, engage45 := dectProfileFor(t, engage65BootPID), dectProfileFor(t, engage45SEBootPID)
	pro9450, pro920 := dectProfileFor(t, 0x1020), dectProfileFor(t, 0x1015)
	for _, enabled := range []bool{false, true} {
		setEngage65VendorSequence(t, enabled)
		for _, tc := range []struct {
			archive *sitelDECTArchive
			want    bool
		}{
			{&sitelDECTArchive{Profile: engage75Profile, Engage75: &engage75Archive{}}, true},
			// A package for the Engage 75 update mode PID without the Engage 75
			// plan stays on the default sequence, as before.
			{&sitelDECTArchive{Profile: engage75Profile}, false},
			{&sitelDECTArchive{Profile: engage65}, true},
			{&sitelDECTArchive{Profile: engage45}, enabled},
			{&sitelDECTArchive{Profile: pro9450}, false},
			{&sitelDECTArchive{Profile: pro920}, false},
		} {
			if got := tc.archive.vendorSequence(); got != tc.want {
				t.Fatalf("env %v: %s (Engage 75 plan %v) vendorSequence = %v, want %v", enabled, tc.archive.Profile.Name, tc.archive.Engage75 != nil, got, tc.want)
			}
		}
		for _, tc := range []struct {
			profile sitelDECTProfile
			want    bool
		}{{engage75Profile, true}, {engage65, true}, {engage45, enabled}, {pro9450, false}, {pro920, false}} {
			if got := tc.profile.vendorLink(); got != tc.want {
				t.Fatalf("env %v: %s vendorLink = %v, want %v", enabled, tc.profile.Name, got, tc.want)
			}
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

func TestEngage65UpdateModeCommandCarriesOp0ByDefault(t *testing.T) {
	engage65, engage45 := dectProfileFor(t, engage65BootPID), dectProfileFor(t, engage45SEBootPID)
	for _, enabled := range []bool{false, true} {
		setEngage65VendorSequence(t, enabled)
		// Engage 65 / 65 SE runtime PIDs always send op 0 when vendor is true.
		for _, pid := range engage65.RuntimePIDs {
			if body := dectEnterBody(true, pid); !bytes.Equal(body, []byte{0}) {
				t.Fatalf("env %v: Engage 65 dectEnterBody(true, 0x%04x) = %x, want 00", enabled, pid, body)
			}
			if body := dectEnterBody(false, pid); body != nil {
				t.Fatalf("env %v: Engage 65 dectEnterBody(false, 0x%04x) = %x, want nil", enabled, pid, body)
			}
		}
		// Engage 45 SE runtime PIDs stay gated behind the environment variable.
		var want45 []byte
		length45 := byte(5)
		if enabled {
			want45, length45 = []byte{0}, 6
		}
		for _, pid := range engage45.RuntimePIDs {
			if body := dectEnterBody(true, pid); !bytes.Equal(body, want45) {
				t.Fatalf("env %v: Engage 45 SE dectEnterBody(true, 0x%04x) = %x, want %x", enabled, pid, body, want45)
			}
			if body := dectEnterBody(false, pid); body != nil {
				t.Fatalf("env %v: Engage 45 SE dectEnterBody(false, 0x%04x) = %x, want nil", enabled, pid, body)
			}
		}
		// Engage 75 keeps op 0; update mode PIDs and legacy Pro bases get none.
		for _, pid := range engage75Profile.RuntimePIDs {
			if body := dectEnterBody(true, pid); !bytes.Equal(body, []byte{0}) {
				t.Fatalf("env %v: Engage 75 dectEnterBody(true, 0x%04x) = %x, want 00", enabled, pid, body)
			}
		}
		for _, pid := range []uint16{engage75Profile.BootPID, engage65BootPID, engage45SEBootPID, 0x1040, 0x1021, 0x1016} {
			if body := dectEnterBody(true, pid); body != nil {
				t.Fatalf("env %v: dectEnterBody(true, 0x%04x) = %x, want nil", enabled, pid, body)
			}
		}
		// On the wire, Engage 65 always sends length 6 while Engage 45 SE sends
		// length 5 by default and length 6 when enabled.
		for _, tc := range []struct {
			pid    uint16
			length byte
		}{{0x1123, 6}, {0x1126, length45}} {
			capture := &entryCaptureIO{}
			if _, err := (&sitelRuntime{io: capture}).exchange(context.Background(), 1, 7, 0x80, dectEnterBody(true, tc.pid)); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("env %v: unanswered update mode command for 0x%04x returned %v", enabled, tc.pid, err)
			}
			if len(capture.packets) != 1 || !bytes.Equal(capture.packets[0][:7], []byte{5, 1, 0, 1, 0x80 | tc.length, 7, 0}) {
				t.Fatalf("env %v: update mode command for 0x%04x = % x, want length %d", enabled, tc.pid, capture.packets, tc.length)
			}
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

func TestEngage65UpdateModeResendDefaultAndEngage45OptIn(t *testing.T) {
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

	// Engage 65 resends the update mode command by default with env var OFF.
	engage65 := dectProfileFor(t, engage65BootPID)
	setEngage65VendorSequence(t, false)
	if backend, err := run(engage65, 1); err != nil || backend.entries != 2 || backend.probed != 1 {
		t.Fatalf("%s by default: %d update mode commands after %d probes (%v), want 2 after 1", engage65.Name, backend.entries, backend.probed, err)
	}
	if _, err := run(engage65, engage75EntryAttempts); err == nil || !strings.Contains(err.Error(), "did not reconnect") {
		t.Fatalf("%s install passed after every update mode tick was missed: %v", engage65.Name, err)
	}

	// Engage 45 SE stays on the default sequence until enabled.
	engage45 := dectProfileFor(t, engage45SEBootPID)
	setEngage65VendorSequence(t, false)
	if backend, err := run(engage45, 1); err == nil || backend.entries != 1 || backend.probed != 0 {
		t.Fatalf("%s with env OFF: %d update mode commands, %d probes, error %v; want 1, 0 and a failure", engage45.Name, backend.entries, backend.probed, err)
	}
	setEngage65VendorSequence(t, true)
	if backend, err := run(engage45, 1); err != nil || backend.entries != 2 || backend.probed != 1 {
		t.Fatalf("%s with env ON: %d update mode commands after %d probes (%v), want 2 after 1", engage45.Name, backend.entries, backend.probed, err)
	}
	if _, err := run(engage45, engage75EntryAttempts); err == nil || !strings.Contains(err.Error(), "did not reconnect") {
		t.Fatalf("%s install passed after every update mode tick was missed: %v", engage45.Name, err)
	}

	// Legacy Pro models never use the vendor resend sequence even with env ON.
	pro9450 := dectProfileFor(t, 0x1020)
	if backend, err := run(pro9450, 1); err == nil || backend.entries != 1 || backend.probed != 0 {
		t.Fatalf("%s with env ON: %d update mode commands, %d probes, error %v; want 1, 0 and a failure", pro9450.Name, backend.entries, backend.probed, err)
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

func TestEngage65PostRestartRetriesDefaultAndEngage45OptIn(t *testing.T) {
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

	// Engage 65 gets post restart retries by default with env var OFF.
	engage65 := dectProfileFor(t, engage65BootPID)
	setEngage65VendorSequence(t, false)
	backend, err := run(engage65, engage75PostRestartAttempts-1)
	if err != nil || backend.failed != engage75PostRestartAttempts-1 || backend.head.version != backend.archive.Manifest.Version {
		t.Fatalf("%s by default failed while the headset registered again: %d failures, headset %s, error %v", engage65.Name, backend.failed, backend.head.version, err)
	}
	if backend, err := run(engage65, 0); err != nil || backend.calls != 1 {
		t.Fatalf("%s post restart identity reads = %d (%v), want 1", engage65.Name, backend.calls, err)
	}
	if _, err := run(engage65, engage75PostRestartAttempts); err == nil || !strings.Contains(err.Error(), "post-restart DECT runtime identity") {
		t.Fatalf("%s install passed after every identity window failed: %v", engage65.Name, err)
	}

	// Engage 45 SE stays on single attempt by default and retries when enabled.
	engage45 := dectProfileFor(t, engage45SEBootPID)
	setEngage65VendorSequence(t, false)
	if backend, err := run(engage45, 1); err == nil || !strings.Contains(err.Error(), "post-restart DECT runtime identity") || backend.calls != 1 {
		t.Fatalf("%s with env OFF: %d post restart identity reads, error %v; want 1 and a failure", engage45.Name, backend.calls, err)
	}
	setEngage65VendorSequence(t, true)
	backend, err = run(engage45, engage75PostRestartAttempts-1)
	if err != nil || backend.failed != engage75PostRestartAttempts-1 || backend.head.version != backend.archive.Manifest.Version {
		t.Fatalf("%s with env ON failed while the headset registered again: %d failures, headset %s, error %v", engage45.Name, backend.failed, backend.head.version, err)
	}
	if backend, err := run(engage45, 0); err != nil || backend.calls != 1 {
		t.Fatalf("%s post restart identity reads = %d (%v), want 1", engage45.Name, backend.calls, err)
	}
	if _, err := run(engage45, engage75PostRestartAttempts); err == nil || !strings.Contains(err.Error(), "post-restart DECT runtime identity") {
		t.Fatalf("%s install passed after every identity window failed: %v", engage45.Name, err)
	}

	// Legacy Pro models never use vendor post restart retries even with env ON.
	pro9450 := dectProfileFor(t, 0x1020)
	if backend, err := run(pro9450, 1); err == nil || !strings.Contains(err.Error(), "post-restart DECT runtime identity") || backend.calls != 1 {
		t.Fatalf("%s with env ON: %d post restart identity reads, error %v; want 1 and a failure", pro9450.Name, backend.calls, err)
	}
}

func TestEngage65VendorPreflight(t *testing.T) {
	setEngage65VendorSequence(t, false)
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
