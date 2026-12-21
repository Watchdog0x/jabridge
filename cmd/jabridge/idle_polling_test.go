package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/internal/btsearch"
	"golang.org/x/sys/unix"
)

type pollRecorder struct {
	scans            int
	childProbes      int
	fullWithChild    int
	fullWithoutChild int
	onChild          func()
	onFull           func(includeChild bool)
}

func newTestPollScheduler(rec *pollRecorder) *devicePollScheduler {
	s := newDevicePollScheduler()
	s.scan = func() {
		rec.scans++
	}
	s.refreshChild = func() {
		rec.childProbes++
		if rec.onChild != nil {
			rec.onChild()
		}
	}
	s.refreshData = func(includeChild bool) {
		if includeChild {
			rec.fullWithChild++
		} else {
			rec.fullWithoutChild++
		}
		if rec.onFull != nil {
			rec.onFull(includeChild)
		}
	}
	return s
}

func TestIdleDongleDefersFullPollWhileKeepingTwoSecondChildProbes(t *testing.T) {
	dongle := &jabra_DeviceInfo{
		deviceID: 0, productID: 0x24c8, isDongle: true,
		hidrawPath: "/dev/hidraw-test", featureFlags: &featureFlags{},
	}
	withDeviceState(t, devices{0: dongle}, -1, 0)

	rec := &pollRecorder{}
	sched := newTestPollScheduler(rec)
	t0 := time.Unix(1000, 0)
	sched.init(t0)

	if rec.scans != 1 || rec.fullWithChild != 1 || rec.fullWithoutChild != 0 || rec.childProbes != 0 {
		t.Fatalf("after init: %+v", rec)
	}

	// Nine 2-second ticks (2s..18s): only child probes, no full pairing refresh.
	for i := 1; i <= 9; i++ {
		sched.step(t0.Add(time.Duration(i*2) * time.Second))
	}
	if rec.childProbes != 9 || rec.fullWithChild != 1 || rec.fullWithoutChild != 0 {
		t.Fatalf("during 18s idle window: %+v, want 9 child probes and 1 full refresh", rec)
	}

	// 20s boundary runs a full refresh (including child probe).
	sched.step(t0.Add(20 * time.Second))
	if rec.childProbes != 9 || rec.fullWithChild != 2 || rec.fullWithoutChild != 0 {
		t.Fatalf("at 20s boundary: %+v, want 2 full refreshes", rec)
	}

	// Next 18s stay deferred again, then refresh at 40s.
	for i := 11; i <= 19; i++ {
		sched.step(t0.Add(time.Duration(i*2) * time.Second))
	}
	if rec.childProbes != 18 || rec.fullWithChild != 2 {
		t.Fatalf("during second idle window: %+v", rec)
	}
	sched.step(t0.Add(40 * time.Second))
	if rec.fullWithChild != 3 {
		t.Fatalf("at 40s boundary: %+v, want 3 full refreshes", rec)
	}
}

func TestIdleHeadsetPowerOnRefreshesSameTickWithoutDuplicateChildProbe(t *testing.T) {
	dongle := &jabra_DeviceInfo{
		deviceID: 0, productID: 0x24c8, isDongle: true,
		hidrawPath: "/dev/hidraw-test", featureFlags: &featureFlags{},
	}
	withDeviceState(t, devices{0: dongle}, -1, 0)

	discoverOnNextProbe := false
	rec := &pollRecorder{}
	rec.onChild = func() {
		if discoverOnNextProbe {
			discoverOnNextProbe = false
			upsertDongleChild(0, 0x24b7, "Jabra Evolve2 65")
		}
	}
	sched := newTestPollScheduler(rec)
	t0 := time.Unix(2000, 0)
	sched.init(t0)

	// Idle tick at t0+2s: no headset yet.
	sched.step(t0.Add(2 * time.Second))
	if rec.childProbes != 1 || rec.fullWithChild != 1 || rec.fullWithoutChild != 0 {
		t.Fatalf("idle tick: %+v", rec)
	}

	// Headset powers on during t0+4s child probe: must fetch pairing+battery on
	// this exact same tick with includeChild=false (no 2s delay, no duplicate probe).
	discoverOnNextProbe = true
	sched.step(t0.Add(4 * time.Second))
	if rec.childProbes != 2 || rec.fullWithChild != 1 || rec.fullWithoutChild != 1 {
		t.Fatalf("power-on tick: %+v, want childProbes=2 fullWithChild=1 fullWithoutChild=1", rec)
	}
	if _, exists := selectedHeadsetSnapshot(); !exists {
		t.Fatal("newly discovered wireless headset was not selected")
	}

	// Next tick (t0+6s) stays on fast 2s full polling while headset is connected.
	sched.step(t0.Add(6 * time.Second))
	if rec.childProbes != 2 || rec.fullWithChild != 2 || rec.fullWithoutChild != 1 {
		t.Fatalf("active tick after power-on: %+v", rec)
	}
}

func TestIdleFullRefreshTriggersImmediatelyOnTransitions(t *testing.T) {
	t.Run("HeadsetDetach", func(t *testing.T) {
		dongle := &jabra_DeviceInfo{
			deviceID: 0, productID: 0x24c8, isDongle: true,
			hidrawPath: "/dev/hidraw-test", featureFlags: &featureFlags{},
		}
		child := &jabra_DeviceInfo{
			deviceID: 1, productID: 0x24b7, deviceName: "Jabra Evolve2 65",
			deviceConnection: deviceConnectionType_BT, parentDeviceID: 0,
			hidrawPath: "/dev/hidraw-test", featureFlags: &featureFlags{},
		}
		withDeviceState(t, devices{0: dongle, 1: child}, 1, 0)

		misses := false
		rec := &pollRecorder{}
		rec.onFull = func(includeChild bool) {
			if includeChild && misses {
				removeDongleChildAfterMiss()
			}
		}
		sched := newTestPollScheduler(rec)
		t0 := time.Unix(3000, 0)
		sched.init(t0)

		misses = true
		// Tick 1: miss #1, child still attached.
		sched.step(t0.Add(2 * time.Second))
		if _, exists := selectedHeadsetSnapshot(); !exists {
			t.Fatal("headset detached on first miss")
		}
		// Tick 2: miss #2 inside refreshData(true) removes child after pairing read.
		sched.step(t0.Add(4 * time.Second))
		if _, exists := selectedHeadsetSnapshot(); exists {
			t.Fatal("headset did not detach on second miss")
		}
		beforeFollowUp := rec.fullWithChild
		// Tick 3: even though selectedHeadset is now -1, must run an immediate
		// follow-up full refresh (not defer 20s) so bt.list/TUI updates Connected=false.
		sched.step(t0.Add(6 * time.Second))
		if rec.fullWithChild != beforeFollowUp+1 || rec.childProbes != 0 {
			t.Fatalf("post-detach tick did not run immediate full refresh: %+v", rec)
		}
		// Tick 4: settles back into 20s idle deferral.
		sched.step(t0.Add(8 * time.Second))
		if rec.fullWithChild != beforeFollowUp+1 || rec.childProbes != 1 {
			t.Fatalf("did not return to idle after post-detach refresh: %+v", rec)
		}
	})

	t.Run("DeviceSelect", func(t *testing.T) {
		dongleA := &jabra_DeviceInfo{deviceID: 0, productID: 0x24c7, deviceName: "Link A", isDongle: true, featureFlags: &featureFlags{}}
		dongleB := &jabra_DeviceInfo{deviceID: 2, productID: 0x24c8, deviceName: "Link B", isDongle: true, featureFlags: &featureFlags{}}
		withDeviceState(t, devices{0: dongleA, 2: dongleB}, -1, 0)

		rec := &pollRecorder{}
		sched := newTestPollScheduler(rec)
		t0 := time.Unix(4000, 0)
		sched.init(t0)

		sched.step(t0.Add(2 * time.Second))
		if rec.fullWithChild != 1 || rec.childProbes != 1 {
			t.Fatalf("idle tick before device.select: %+v", rec)
		}
		if _, _, _, err := selectRegistryDeviceState(2); err != nil {
			t.Fatal(err)
		}
		sched.step(t0.Add(4 * time.Second))
		if rec.fullWithChild != 2 || rec.childProbes != 1 {
			t.Fatalf("device.select did not trigger immediate full refresh: %+v", rec)
		}
		sched.step(t0.Add(6 * time.Second))
		if rec.fullWithChild != 2 || rec.childProbes != 2 {
			t.Fatalf("did not resume idle after device.select refresh: %+v", rec)
		}
	})

	t.Run("FactoryResetConfirmed", func(t *testing.T) {
		dongle := &jabra_DeviceInfo{
			deviceID: 0, productID: 0x24c7, isDongle: true,
			hidrawPath: "/dev/hidraw-test", featureFlags: &featureFlags{},
		}
		withDeviceState(t, devices{0: dongle}, -1, 0)

		rec := &pollRecorder{}
		sched := newTestPollScheduler(rec)
		t0 := time.Unix(5000, 0)
		sched.init(t0)

		sched.step(t0.Add(2 * time.Second))
		if rec.fullWithChild != 1 || rec.childProbes != 1 {
			t.Fatalf("idle tick before factory reset: %+v", rec)
		}

		// Failed reset (NAK) must not trigger a full poll refresh.
		runMockFactoryReset(t, false)
		sched.step(t0.Add(4 * time.Second))
		if rec.fullWithChild != 1 || rec.childProbes != 2 {
			t.Fatalf("failed factory reset unexpectedly forced full refresh: %+v", rec)
		}

		// Successful Link 380 factory reset must force an immediate full refresh.
		runMockFactoryReset(t, true)
		sched.step(t0.Add(6 * time.Second))
		if rec.fullWithChild != 2 || rec.childProbes != 2 {
			t.Fatalf("factory reset did not trigger immediate full refresh: %+v", rec)
		}
		sched.step(t0.Add(8 * time.Second))
		if rec.fullWithChild != 2 || rec.childProbes != 3 {
			t.Fatalf("did not resume idle after factory reset refresh: %+v", rec)
		}
	})

	t.Run("BoundSearchPair", func(t *testing.T) {
		dongle := &jabra_DeviceInfo{
			deviceID: 0, productID: 0x2e57, isDongle: true,
			hidrawPath: "/dev/hidraw-test", featureFlags: &featureFlags{},
		}
		withDeviceState(t, devices{0: dongle}, -1, 0)

		rec := &pollRecorder{}
		sched := newTestPollScheduler(rec)
		t0 := time.Unix(6000, 0)
		sched.init(t0)

		sched.step(t0.Add(2 * time.Second))
		if rec.fullWithChild != 1 || rec.childProbes != 1 {
			t.Fatalf("idle tick before bound pair: %+v", rec)
		}

		// Failed pair must not trigger a full poll refresh.
		if err := completeBoundSearchPair(context.Background(), func(context.Context, btsearch.PairIO, btsearch.Device) error {
			return errors.New("pair failed")
		}, nil, btsearch.Device{}); err == nil {
			t.Fatal("expected pair failure")
		}
		sched.step(t0.Add(4 * time.Second))
		if rec.fullWithChild != 1 || rec.childProbes != 2 {
			t.Fatalf("failed bound pair unexpectedly forced full refresh: %+v", rec)
		}

		// Successful bound pair must trigger immediate full refresh even if child
		// address 4 does not answer yet.
		if err := completeBoundSearchPair(context.Background(), func(context.Context, btsearch.PairIO, btsearch.Device) error {
			return nil
		}, nil, btsearch.Device{}); err != nil {
			t.Fatal(err)
		}
		sched.step(t0.Add(6 * time.Second))
		if rec.fullWithChild != 2 || rec.childProbes != 2 {
			t.Fatalf("bound search pair did not trigger immediate full refresh: %+v", rec)
		}
		sched.step(t0.Add(8 * time.Second))
		if rec.fullWithChild != 2 || rec.childProbes != 3 {
			t.Fatalf("did not resume idle after bound pair refresh: %+v", rec)
		}
	})
}

func runMockFactoryReset(t *testing.T, ack bool) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := &hidrawConn{f: os.NewFile(uintptr(fds[0]), "link380-sim"), path: "synthetic", reportSize: 64}
	peer := os.NewFile(uintptr(fds[1]), "link380-device")
	defer func() { _ = peer.Close() }()

	done := make(chan error, 1)
	go func() {
		packet := make([]byte, 64)
		n, err := peer.Read(packet)
		if err != nil {
			done <- err
			return
		}
		if n != 64 || packet[0] != gnpReportID || packet[1] != gnpSrcDongle || packet[5] != gnpClassPairingDevice || packet[6] != gnpOpFactoryDefaultBT {
			done <- fmt.Errorf("unexpected factory reset packet: %x", packet[:n])
			return
		}
		var reply []byte
		if ack {
			reply, err = buildGNPReport(0, packet[3], 0xc0, 0xff, 0, nil)
		} else {
			reply, err = buildGNPReport(0, packet[3], 0xc0, 0xfe, 0x01, nil)
		}
		if err == nil {
			reply[2] = gnpSrcDongle
			_, err = peer.Write(reply)
		}
		done <- err
	}()

	resetErr := factoryResetConfirmedWith(0, func(*jabra_DeviceInfo) *hidrawConn { return h })
	select {
	case peerErr := <-done:
		if peerErr != nil {
			t.Fatal(peerErr)
		}
	case <-time.After(time.Second):
		t.Fatal("simulated Link 380 factory reset timed out")
	}
	if ack && resetErr != nil {
		t.Fatalf("factoryResetConfirmedWith ACK failed: %v", resetErr)
	}
	if !ack && resetErr == nil {
		t.Fatal("factoryResetConfirmedWith NAK unexpectedly succeeded")
	}
}

func TestMultiDeviceDongleAndNonDongleStaysOnFastPolling(t *testing.T) {
	dongle := &jabra_DeviceInfo{
		deviceID: 0, productID: 0x24c8, isDongle: true,
		featureFlags: &featureFlags{},
	}
	directHeadset := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x0422, deviceName: "Jabra SPEAK 510 USB",
		deviceConnection: deviceConnectionType_USB,
		featureFlags:     &featureFlags{},
	}
	withDeviceState(t, devices{0: dongle, 1: directHeadset}, 1, 0)

	rec := &pollRecorder{}
	sched := newTestPollScheduler(rec)
	t0 := time.Unix(7000, 0)
	sched.init(t0)

	for i := 1; i <= 10; i++ {
		sched.step(t0.Add(time.Duration(i*2) * time.Second))
	}
	if rec.fullWithChild != 11 || rec.fullWithoutChild != 0 || rec.childProbes != 0 {
		t.Fatalf("multi-device setup throttled unexpectedly: %+v", rec)
	}
}

func TestRegisterUSBDeviceSkipsHardwareLookupsForKnownDevice(t *testing.T) {
	withDeviceState(t, devices{}, -1, -1)

	oldHidraw := lookupHidrawForPID
	oldPower := lookupPowerSupplyPath
	t.Cleanup(func() {
		lookupHidrawForPID = oldHidraw
		lookupPowerSupplyPath = oldPower
	})

	hidrawCalls := 0
	powerCalls := 0
	lookupHidrawForPID = func(vid, pid uint16) string {
		hidrawCalls++
		return "/dev/hidraw99"
	}
	lookupPowerSupplyPath = func(vid, pid uint16, serial string) string {
		powerCalls++
		return "/sys/class/power_supply/test-jabra"
	}

	usb := usbDev{
		sysPath:   "/sys/bus/usb/devices/1-9",
		vendorID:  jabraVendorID,
		productID: 0x24c8,
		product:   "Jabra Link 380",
		serial:    "SERIAL123",
	}

	dev, added := registerUSBDevice(usb)
	if !added || dev == nil {
		t.Fatal("first registerUSBDevice did not add new device")
	}
	if hidrawCalls != 1 || powerCalls != 1 {
		t.Fatalf("first registration lookups = hidraw:%d power:%d, want 1/1", hidrawCalls, powerCalls)
	}
	if dev.hidrawPath != "/dev/hidraw99" || dev.powerSupply != "/sys/class/power_supply/test-jabra" {
		t.Fatalf("registered paths = hidraw:%q power:%q", dev.hidrawPath, dev.powerSupply)
	}

	if dup, addedAgain := registerUSBDevice(usb); addedAgain || dup != nil {
		t.Fatalf("known USB device was registered twice: %+v added=%v", dup, addedAgain)
	}
	if hidrawCalls != 1 || powerCalls != 1 {
		t.Fatalf("known USB device triggered hardware lookups: hidraw:%d power:%d, want 1/1", hidrawCalls, powerCalls)
	}
}
