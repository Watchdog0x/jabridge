package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	shellcompletion "github.com/Watchdog0x/jabridge/internal/completion"
	"github.com/Watchdog0x/jabridge/internal/history"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"golang.org/x/sys/unix"
)

func TestGNPDateTimeEncodeDecodeRoundTripAndSundayMapping(t *testing.T) {
	// Verify Monday=1 through Sunday=7 (including Go Sunday=0 -> wire 7),
	// leap day, and year bounds 2000..2099.
	cases := []struct {
		name    string
		when    time.Time
		wantRaw []byte
		wantDOW int
	}{
		{
			name:    "monday",
			when:    time.Date(2026, 12, 7, 8, 9, 10, 0, time.UTC),
			wantRaw: []byte{10, 9, 8, 1, 7, 12, 26},
			wantDOW: 1,
		},
		{
			name:    "tuesday",
			when:    time.Date(2026, 12, 8, 23, 45, 59, 0, time.UTC),
			wantRaw: []byte{59, 45, 23, 2, 8, 12, 26},
			wantDOW: 2,
		},
		{
			name:    "wednesday",
			when:    time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC),
			wantRaw: []byte{0, 0, 0, 3, 9, 12, 26},
			wantDOW: 3,
		},
		{
			name:    "thursday-leap-day",
			when:    time.Date(2024, 2, 29, 12, 34, 56, 0, time.UTC),
			wantRaw: []byte{56, 34, 12, 4, 29, 2, 24},
			wantDOW: 4,
		},
		{
			name:    "friday",
			when:    time.Date(2026, 12, 11, 15, 0, 1, 0, time.UTC),
			wantRaw: []byte{1, 0, 15, 5, 11, 12, 26},
			wantDOW: 5,
		},
		{
			name:    "saturday-min-year",
			when:    time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
			wantRaw: []byte{0, 0, 0, 6, 1, 1, 0},
			wantDOW: 6,
		},
		{
			name:    "sunday-maps-to-7",
			when:    time.Date(2026, 12, 6, 19, 30, 45, 0, time.UTC),
			wantRaw: []byte{45, 30, 19, 7, 6, 12, 26},
			wantDOW: 7,
		},
		{
			name:    "max-year-2099",
			when:    time.Date(2099, 12, 31, 23, 59, 59, 0, time.UTC),
			wantRaw: []byte{59, 59, 23, 4, 31, 12, 99},
			wantDOW: 4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := encodeGNPDateTime(tc.when)
			if err != nil {
				t.Fatalf("encodeGNPDateTime(%v) error: %v", tc.when, err)
			}
			if !bytes.Equal(encoded, tc.wantRaw) {
				t.Fatalf("encoded = %v, want %v", encoded, tc.wantRaw)
			}
			decoded, err := decodeGNPDateTime(encoded)
			if err != nil {
				t.Fatalf("decodeGNPDateTime(%v) error: %v", encoded, err)
			}
			if decoded.DayOfWeek != tc.wantDOW || decoded.Format() != tc.when.Format("2006-01-02 15:04:05") {
				t.Fatalf("decoded = %+v, want %s dow=%d", decoded, tc.when.Format("2006-01-02 15:04:05"), tc.wantDOW)
			}
		})
	}
}

func TestGNPDateTimeValidationRejectsInvalidValues(t *testing.T) {
	for _, badTime := range []time.Time{
		time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC),
		time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		if _, err := encodeGNPDateTime(badTime); err == nil {
			t.Fatalf("encodeGNPDateTime(%v) unexpectedly succeeded", badTime)
		}
	}

	invalidPayloads := []struct {
		name    string
		payload []byte
	}{
		{"empty", nil},
		{"short-6", []byte{0, 0, 0, 1, 1, 1}},
		{"long-8", []byte{0, 0, 0, 1, 1, 1, 26, 0}},
		{"sec-60", []byte{60, 0, 0, 1, 1, 1, 26}},
		{"min-60", []byte{0, 60, 0, 1, 1, 1, 26}},
		{"hour-24", []byte{0, 0, 24, 1, 1, 1, 26}},
		{"dow-0", []byte{0, 0, 12, 0, 1, 1, 26}},
		{"dow-8", []byte{0, 0, 12, 8, 1, 1, 26}},
		{"day-0", []byte{0, 0, 12, 1, 0, 1, 26}},
		{"day-32", []byte{0, 0, 12, 1, 32, 1, 26}},
		{"apr-31", []byte{0, 0, 12, 4, 31, 4, 26}},
		{"non-leap-feb-29", []byte{0, 0, 12, 6, 29, 2, 25}},
		{"month-0", []byte{0, 0, 12, 1, 1, 0, 26}},
		{"month-13", []byte{0, 0, 12, 1, 1, 13, 26}},
		{"year-100", []byte{0, 0, 12, 1, 1, 1, 100}},
	}
	for _, tc := range invalidPayloads {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeGNPDateTime(tc.payload); err == nil {
				t.Fatalf("decodeGNPDateTime(%v) unexpectedly succeeded", tc.payload)
			}
		})
	}
}

func TestVerifyClockReadbackToleranceAndRollover(t *testing.T) {
	target := time.Date(2026, 12, 6, 23, 59, 59, 0, time.UTC) // Sunday

	// Midnight rollover +2s into Monday passes.
	rollover := gnpDateTime{Seconds: 1, Minutes: 0, Hours: 0, DayOfWeek: 1, DayOfMonth: 7, Month: 12, Year: 2026}
	if delta, err := verifyClockReadback(target, rollover); err != nil || delta != 2 {
		t.Fatalf("rollover verify = (%d, %v), want (2, nil)", delta, err)
	}

	// Exactly +/-5s passes.
	plus5 := gnpDateTime{Seconds: 4, Minutes: 0, Hours: 0, DayOfWeek: 1, DayOfMonth: 7, Month: 12, Year: 2026}
	if delta, err := verifyClockReadback(target, plus5); err != nil || delta != 5 {
		t.Fatalf("+5s verify = (%d, %v), want (5, nil)", delta, err)
	}
	minus5 := gnpDateTime{Seconds: 54, Minutes: 59, Hours: 23, DayOfWeek: 7, DayOfMonth: 6, Month: 12, Year: 2026}
	if delta, err := verifyClockReadback(target, minus5); err != nil || delta != -5 {
		t.Fatalf("-5s verify = (%d, %v), want (-5, nil)", delta, err)
	}

	// +6s and -6s fail.
	plus6 := gnpDateTime{Seconds: 5, Minutes: 0, Hours: 0, DayOfWeek: 1, DayOfMonth: 7, Month: 12, Year: 2026}
	if _, err := verifyClockReadback(target, plus6); err == nil || !strings.Contains(err.Error(), "clock readback mismatch") {
		t.Fatalf("+6s unexpectedly passed: %v", err)
	}
	minus6 := gnpDateTime{Seconds: 53, Minutes: 59, Hours: 23, DayOfWeek: 7, DayOfMonth: 6, Month: 12, Year: 2026}
	if _, err := verifyClockReadback(target, minus6); err == nil || !strings.Contains(err.Error(), "clock readback mismatch") {
		t.Fatalf("-6s unexpectedly passed: %v", err)
	}

	// Wrong weekday fails even when date/time match.
	badDOW := gnpDateTime{Seconds: 59, Minutes: 59, Hours: 23, DayOfWeek: 2, DayOfMonth: 6, Month: 12, Year: 2026}
	if _, err := verifyClockReadback(target, badDOW); err == nil || !strings.Contains(err.Error(), "weekday") {
		t.Fatalf("wrong weekday unexpectedly passed: %v", err)
	}
}

func TestClockCapabilityGating(t *testing.T) {
	engage75PIDs := []uint16{0x1110, 0x1112, 0x1113, 0x111d, 0x111e, 0x111f, 0x1120, 0x1140, 0x1141, 0x1142, 0x114a, 0x114b, 0x114c, 0x114d}
	for _, pid := range engage75PIDs {
		dev := &jabra_DeviceInfo{vendorID: jabraVendorID, productID: pid, deviceConnection: deviceConnectionType_USB}
		if !clockCapableBase(dev, nil) {
			t.Fatalf("Engage 75 PID 0x%04x was rejected", pid)
		}
	}

	// Non-clock models, dongles, BT children, and non-Jabra vendors must be rejected.
	blocked := []*jabra_DeviceInfo{
		nil,
		{vendorID: jabraVendorID, productID: 0x1123, deviceConnection: deviceConnectionType_USB}, // Engage 65
		{vendorID: jabraVendorID, productID: 0x24c7, isDongle: true, deviceConnection: deviceConnectionType_USB},
		{vendorID: jabraVendorID, productID: 0x2e56, isDongle: true, deviceConnection: deviceConnectionType_USB},
		{vendorID: jabraVendorID, productID: 0x24db, deviceConnection: deviceConnectionType_USB},
		{vendorID: jabraVendorID, productID: 0x0422, deviceConnection: deviceConnectionType_USB},
		{vendorID: jabraVendorID, productID: 0x1149, deviceConnection: deviceConnectionType_BT},
		{vendorID: jabraVendorID, productID: 0x1142, deviceConnection: deviceConnectionType_BT},
		{vendorID: jabraVendorID, productID: 0x1142, isDongle: true, deviceConnection: deviceConnectionType_USB},
		{vendorID: 0x1234, productID: 0x1142, deviceConnection: deviceConnectionType_USB},
	}
	for _, dev := range blocked {
		if clockCapableBase(dev, nil) {
			t.Fatalf("non-clock device was accepted: %+v", dev)
		}
	}

	// Catalog timeFormat / 24HourFormat enables direct USB non-dongle devices only.
	for _, prop := range []string{"timeFormat", "24HourFormat"} {
		caps := &modelcatalog.Capabilities{Properties: map[string]modelcatalog.Property{prop: {Name: prop}}}
		usbBase := &jabra_DeviceInfo{vendorID: jabraVendorID, productID: 0x9999, deviceConnection: deviceConnectionType_USB}
		if !clockCapableBase(usbBase, caps) {
			t.Fatalf("USB device with catalog %s was rejected", prop)
		}
		dongle := &jabra_DeviceInfo{vendorID: jabraVendorID, productID: 0x9999, isDongle: true, deviceConnection: deviceConnectionType_USB}
		if clockCapableBase(dongle, caps) {
			t.Fatalf("dongle with catalog %s was accepted", prop)
		}
		btChild := &jabra_DeviceInfo{vendorID: jabraVendorID, productID: 0x9999, deviceConnection: deviceConnectionType_BT}
		if clockCapableBase(btChild, caps) {
			t.Fatalf("BT child with catalog %s was accepted", prop)
		}
	}
}

func TestResolveClockDeviceSelection(t *testing.T) {
	oldLookup := lookupClockModel
	t.Cleanup(func() { lookupClockModel = oldLookup })
	lookupClockModel = func(*jabra_DeviceInfo) (*modelcatalog.Capabilities, error) {
		return nil, errors.New("offline")
	}

	base1 := &jabra_DeviceInfo{deviceID: 0, instance: newDeviceInstance(), vendorID: jabraVendorID, productID: 0x1142, deviceName: "Engage 75 SE A", deviceConnection: deviceConnectionType_USB}
	child1 := &jabra_DeviceInfo{deviceID: 1, instance: newDeviceInstance(), vendorID: jabraVendorID, productID: 0x1149, deviceName: "Engage 75 SE Headset", deviceConnection: deviceConnectionType_BT, parentDeviceID: 0}
	base2 := &jabra_DeviceInfo{deviceID: 2, instance: newDeviceInstance(), vendorID: jabraVendorID, productID: 0x1113, deviceName: "Engage 75 B", deviceConnection: deviceConnectionType_USB}
	other := &jabra_DeviceInfo{deviceID: 3, instance: newDeviceInstance(), vendorID: jabraVendorID, productID: 0x24c7, isDongle: true, deviceName: "Link 380", deviceConnection: deviceConnectionType_USB}

	// Selected BT child resolves to its Engage 75 parent base.
	withDeviceState(t, devices{0: base1, 1: child1, 2: base2}, 1, -1)
	got, err := resolveClockDevice(nil)
	if err != nil || got.deviceID != 0 {
		t.Fatalf("child selected -> got (%+v, %v), want deviceID 0", got, err)
	}

	// Explicit ID resolves directly and rejects non-clock devices.
	id2 := uint16(2)
	got, err = resolveClockDevice(&id2)
	if err != nil || got.deviceID != 2 {
		t.Fatalf("explicit id=2 -> got (%+v, %v), want deviceID 2", got, err)
	}
	id3 := uint16(3)
	withDeviceState(t, devices{3: other}, -1, 3)
	if _, err := resolveClockDevice(&id3); err == nil {
		t.Fatal("explicit non-clock device was accepted")
	}

	// Two bases with neither selected returns ambiguity error.
	withDeviceState(t, devices{0: base1, 2: base2}, -1, -1)
	if _, err := resolveClockDevice(nil); err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("ambiguous bases error = %v, want multiple error", err)
	}

	// Single connected base resolves even if not explicitly selected.
	withDeviceState(t, devices{0: base1, 3: other}, -1, 3)
	got, err = resolveClockDevice(nil)
	if err != nil || got.deviceID != 0 {
		t.Fatalf("single base -> got (%+v, %v), want deviceID 0", got, err)
	}

	// No clock base returns clear error.
	withDeviceState(t, devices{3: other}, -1, 3)
	if _, err := resolveClockDevice(nil); err == nil {
		t.Fatal("expected error when no clock-capable base is connected")
	}
}

type fakeClockPacket struct {
	addr    byte
	flags   byte
	class   byte
	op      byte
	payload []byte
}

func newFakeClockHidraw(t *testing.T, handler func(pkt fakeClockPacket) (isACK bool, payload []byte, nak byte)) (*hidrawConn, func()) {
	t.Helper()
	sockets, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	host := os.NewFile(uintptr(sockets[0]), "host-clock-fake")
	remoteFile := os.NewFile(uintptr(sockets[1]), "remote-clock-fake")
	remote, err := net.FileConn(remoteFile)
	_ = remoteFile.Close()
	if err != nil {
		_ = host.Close()
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() { _ = remote.Close() }()
		for {
			req := make([]byte, 64)
			if _, err := io.ReadFull(remote, req); err != nil {
				return
			}
			length := int(req[4] & 0x3f)
			var payload []byte
			if length > 6 && 1+length <= len(req) {
				payload = append([]byte(nil), req[7:1+length]...)
			}
			pkt := fakeClockPacket{
				addr:    req[1],
				flags:   req[4] & 0xc0,
				class:   req[5],
				op:      req[6],
				payload: payload,
			}
			isACK, replyPayload, nak := handler(pkt)
			reply := make([]byte, 64)
			switch {
			case nak != 0:
				copy(reply, []byte{5, 0, req[1], req[3], 0xc6, 0xfe, nak})
			case isACK:
				copy(reply, []byte{5, 0, req[1], req[3], 0xc5, 0xff})
			default:
				copy(reply, []byte{5, 0, req[1], req[3], 0xc0 | byte(6+len(replyPayload)), req[5], req[6]})
				copy(reply[7:], replyPayload)
			}
			if _, err := remote.Write(reply); err != nil {
				return
			}
		}
	}()
	conn := &hidrawConn{f: host, path: "fake-clock-hidraw", reportSize: 64}
	return conn, func() {
		conn.close()
		wg.Wait()
	}
}

func TestSyncBaseClockAddress3HappyPath(t *testing.T) {
	oldNow := clockNow
	oldOpen := openClockHidraw
	t.Cleanup(func() {
		clockNow = oldNow
		openClockHidraw = oldOpen
	})

	target := time.Date(2026, 12, 8, 23, 45, 10, 0, time.UTC) // Tuesday
	clockNow = func() time.Time { return target }

	var mu sync.Mutex
	stored := []byte{0, 40, 23, 2, 8, 12, 26} // 2026-12-08 23:40:00
	var seen []fakeClockPacket

	conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, pkt)
		if pkt.class != gnpClassStatus || pkt.op != gnpOpDateTime || pkt.addr != 3 {
			return false, nil, 0x17
		}
		if pkt.flags == gnpFlagQuery {
			return false, append([]byte(nil), stored...), 0
		}
		if pkt.flags == gnpFlagCmd {
			stored = append([]byte(nil), pkt.payload...)
			return true, nil, 0
		}
		return false, nil, 0x17
	})
	defer cleanup()

	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return conn, nil }

	base := &jabra_DeviceInfo{
		deviceID:         0,
		instance:         newDeviceInstance(),
		vendorID:         jabraVendorID,
		productID:        0x1142,
		deviceName:       "Jabra Engage 75 SE",
		deviceConnection: deviceConnectionType_USB,
		hidrawPath:       "fake-clock-hidraw",
	}
	withDeviceState(t, devices{0: base}, 0, -1)

	result, err := syncBaseClock(base)
	if err != nil {
		t.Fatalf("syncBaseClock failed: %v", err)
	}
	if !result.Verified || result.Address != 3 || result.DeltaSeconds != 0 {
		t.Fatalf("unexpected sync result: %+v", result)
	}
	if result.Before.Time != "2026-12-08 23:40:00" || result.Target != "2026-12-08 23:45:10" || result.After.Time != "2026-12-08 23:45:10" || result.After.Weekday != "Tuesday" {
		t.Fatalf("unexpected sync timestamps: %+v", result)
	}

	mu.Lock()
	packets := append([]fakeClockPacket(nil), seen...)
	mu.Unlock()
	if len(packets) != 3 {
		t.Fatalf("sent %d packets, want 3 (read, write, read-back): %+v", len(packets), packets)
	}
	if packets[0].flags != gnpFlagQuery || packets[0].addr != 3 || packets[1].flags != gnpFlagCmd || packets[1].addr != 3 || packets[2].flags != gnpFlagQuery || packets[2].addr != 3 {
		t.Fatalf("unexpected packet sequence: %+v", packets)
	}
	if !bytes.Equal(packets[1].payload, []byte{10, 45, 23, 2, 8, 12, 26}) {
		t.Fatalf("write payload = %v, want [10 45 23 2 8 12 26]", packets[1].payload)
	}
}

func TestSyncBaseClockRecordsStagedHistoryEvidence(t *testing.T) {
	if os.Getenv("JABRIDGE_CLOCK_HISTORY_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSyncBaseClockRecordsStagedHistoryEvidence$", "-test.v")
		cmd.Env = append(os.Environ(), "JABRIDGE_CLOCK_HISTORY_CHILD=1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated clock history test failed: %v\n%s", err, output)
		}
		return
	}

	oldNow := clockNow
	oldOpen := openClockHidraw
	t.Cleanup(func() {
		clockNow = oldNow
		openClockHidraw = oldOpen
	})
	clockNow = func() time.Time { return time.Date(2026, 12, 8, 23, 45, 10, 0, time.UTC) }

	t.Setenv("STATE_DIRECTORY", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("JABRIDGE_HISTORY", "on")
	history.RegisterSettings("clock")
	history.Configure("1.0.0")

	var mu sync.Mutex
	stored := []byte{0, 40, 23, 2, 8, 12, 26}
	conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
		mu.Lock()
		defer mu.Unlock()
		if pkt.addr != 3 || pkt.class != gnpClassStatus || pkt.op != gnpOpDateTime {
			return false, nil, 0x17
		}
		if pkt.flags == gnpFlagCmd {
			stored = append([]byte(nil), pkt.payload...)
			return true, nil, 0
		}
		return false, append([]byte(nil), stored...), 0
	})
	defer cleanup()
	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return conn, nil }

	base := &jabra_DeviceInfo{
		deviceID:         0,
		instance:         newDeviceInstance(),
		vendorID:         jabraVendorID,
		productID:        0x1142,
		deviceName:       "Jabra Engage 75 SE",
		deviceConnection: deviceConnectionType_USB,
		hidrawPath:       "fake-clock-hidraw",
	}
	withDeviceState(t, devices{0: base}, 0, -1)

	if _, err := syncBaseClock(base); err != nil {
		t.Fatalf("syncBaseClock failed: %v", err)
	}
	dir, err := history.Directory()
	if err != nil {
		t.Fatal(err)
	}
	events, _, err := (&history.Recorder{Dir: dir}).Read(50)
	if err != nil {
		t.Fatal(err)
	}
	var summary bytes.Buffer
	writeSettingEvidenceSummary(&summary, events)
	if !strings.Contains(summary.String(), "setting clock: device ACK=PASS; matching readback=PASS") {
		t.Fatalf("missing clock evidence in summary:\n%s", summary.String())
	}
}

func TestSyncBaseClockFallsBackToAddress1WhenAddress3NAKs(t *testing.T) {
	oldNow := clockNow
	oldOpen := openClockHidraw
	t.Cleanup(func() {
		clockNow = oldNow
		openClockHidraw = oldOpen
	})

	target := time.Date(2026, 12, 6, 14, 15, 16, 0, time.UTC) // Sunday -> dow 7
	clockNow = func() time.Time { return target }

	var mu sync.Mutex
	stored := []byte{0, 0, 12, 7, 6, 12, 26}
	var writeAddrs []byte

	conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
		mu.Lock()
		defer mu.Unlock()
		if pkt.addr == 3 {
			return false, nil, 0x17
		}
		if pkt.addr == 1 && pkt.class == gnpClassStatus && pkt.op == gnpOpDateTime {
			if pkt.flags == gnpFlagQuery {
				return false, append([]byte(nil), stored...), 0
			}
			if pkt.flags == gnpFlagCmd {
				writeAddrs = append(writeAddrs, pkt.addr)
				stored = append([]byte(nil), pkt.payload...)
				return true, nil, 0
			}
		}
		return false, nil, 0x17
	})
	defer cleanup()

	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return conn, nil }

	base := &jabra_DeviceInfo{
		deviceID:         0,
		instance:         newDeviceInstance(),
		vendorID:         jabraVendorID,
		productID:        0x1113,
		deviceName:       "Jabra Engage 75",
		deviceConnection: deviceConnectionType_USB,
		hidrawPath:       "fake-clock-hidraw",
	}
	withDeviceState(t, devices{0: base}, 0, -1)

	result, err := syncBaseClock(base)
	if err != nil {
		t.Fatalf("syncBaseClock fallback failed: %v", err)
	}
	if result.Address != 1 || result.After.DayOfWeek != 7 || result.After.Weekday != "Sunday" {
		t.Fatalf("unexpected fallback result: %+v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(writeAddrs) != 1 || writeAddrs[0] != 1 {
		t.Fatalf("writeAddrs = %v, want [1]", writeAddrs)
	}
}

func TestSyncBaseClockRefusesWriteWhenBothAddressesNAK(t *testing.T) {
	oldOpen := openClockHidraw
	t.Cleanup(func() { openClockHidraw = oldOpen })

	var mu sync.Mutex
	var writeCount int
	conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
		mu.Lock()
		defer mu.Unlock()
		if pkt.flags == gnpFlagCmd {
			writeCount++
		}
		return false, nil, 0x17
	})
	defer cleanup()
	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return conn, nil }

	base := &jabra_DeviceInfo{
		deviceID:         0,
		instance:         newDeviceInstance(),
		vendorID:         jabraVendorID,
		productID:        0x1142,
		deviceConnection: deviceConnectionType_USB,
		hidrawPath:       "fake-clock-hidraw",
	}
	withDeviceState(t, devices{0: base}, 0, -1)

	if _, err := syncBaseClock(base); err == nil || !strings.Contains(err.Error(), "cannot verify base clock before writing") {
		t.Fatalf("expected pre-write verification failure, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if writeCount != 0 {
		t.Fatalf("sent %d write packets despite failed read-before-write", writeCount)
	}
}

func TestSyncBaseClockFailsOnReadbackDriftAndWriteNAKAndDetachedInstance(t *testing.T) {
	oldNow := clockNow
	oldOpen := openClockHidraw
	t.Cleanup(func() {
		clockNow = oldNow
		openClockHidraw = oldOpen
	})
	clockNow = func() time.Time { return time.Date(2026, 12, 8, 23, 45, 10, 0, time.UTC) }

	t.Run("readback-drift", func(t *testing.T) {
		conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
			if pkt.addr != 3 {
				return false, nil, 0x17
			}
			if pkt.flags == gnpFlagCmd {
				return true, nil, 0 // ACK write, but ignore it so read-back stays old
			}
			return false, []byte{0, 40, 23, 2, 8, 12, 26}, 0
		})
		defer cleanup()
		openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return conn, nil }
		base := &jabra_DeviceInfo{deviceID: 0, instance: newDeviceInstance(), vendorID: jabraVendorID, productID: 0x1142, deviceConnection: deviceConnectionType_USB, hidrawPath: "fake"}
		withDeviceState(t, devices{0: base}, 0, -1)
		if _, err := syncBaseClock(base); err == nil || !strings.Contains(err.Error(), "clock readback mismatch") {
			t.Fatalf("expected readback mismatch error, got %v", err)
		}
	})

	t.Run("write-nak", func(t *testing.T) {
		conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
			if pkt.addr == 3 && pkt.flags == gnpFlagQuery {
				return false, []byte{0, 40, 23, 2, 8, 12, 26}, 0
			}
			return false, nil, 0x18
		})
		defer cleanup()
		openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return conn, nil }
		base := &jabra_DeviceInfo{deviceID: 0, instance: newDeviceInstance(), vendorID: jabraVendorID, productID: 0x1142, deviceConnection: deviceConnectionType_USB, hidrawPath: "fake"}
		withDeviceState(t, devices{0: base}, 0, -1)
		if _, err := syncBaseClock(base); err == nil || !strings.Contains(err.Error(), "NAK") {
			t.Fatalf("expected NAK error, got %v", err)
		}
	})

	t.Run("instance-changed-before-write", func(t *testing.T) {
		var mu sync.Mutex
		var writes int
		conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
			mu.Lock()
			defer mu.Unlock()
			if pkt.flags == gnpFlagCmd {
				writes++
				return true, nil, 0
			}
			// Simulate device re-attaching with a new instance during pre-write probe.
			deviceStateMu.Lock()
			if dev := deviceManager[0]; dev != nil {
				dev.instance = newDeviceInstance()
			}
			deviceStateMu.Unlock()
			return false, []byte{0, 40, 23, 2, 8, 12, 26}, 0
		})
		defer cleanup()
		openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return conn, nil }
		base := &jabra_DeviceInfo{deviceID: 0, instance: newDeviceInstance(), vendorID: jabraVendorID, productID: 0x1142, deviceConnection: deviceConnectionType_USB, hidrawPath: "fake"}
		stored := *base
		withDeviceState(t, devices{0: &stored}, 0, -1)
		if _, err := syncBaseClock(base); err == nil {
			t.Fatal("expected error when device instance changed before write")
		}
		mu.Lock()
		defer mu.Unlock()
		if writes != 0 {
			t.Fatalf("wrote %d packets after device instance changed", writes)
		}
	})
}

func TestDiagnoseBaseClockReadOnlyStates(t *testing.T) {
	oldOpen := openClockHidraw
	t.Cleanup(func() { openClockHidraw = oldOpen })

	// Non-clock device produces no row and sends no I/O.
	called := false
	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) {
		called = true
		return nil, errors.New("should not open")
	}
	if _, ok := diagnoseBaseClock(&jabra_DeviceInfo{productID: 0x24c7, isDongle: true, deviceConnection: deviceConnectionType_USB}, nil, true); ok || called {
		t.Fatalf("non-clock dongle triggered clock diagnostic (ok=%v called=%v)", ok, called)
	}

	// Clock base with ready=false produces BLOCKED with zero I/O.
	engage := &jabra_DeviceInfo{productID: 0x1142, vendorID: jabraVendorID, deviceConnection: deviceConnectionType_USB, hidrawPath: "fake"}
	check, ok := diagnoseBaseClock(engage, nil, false)
	if !ok || check.State != "BLOCKED" || called {
		t.Fatalf("ready=false check = (%+v, %v), called=%v", check, ok, called)
	}

	// Explicit empty catalog profile (no timeFormat/24HourFormat) skips diagnostic probe with zero I/O.
	emptyCaps := &modelcatalog.Capabilities{Properties: map[string]modelcatalog.Property{}}
	if _, ok := diagnoseBaseClock(engage, emptyCaps, true); ok || called {
		t.Fatalf("empty catalog profile triggered clock diagnostic (ok=%v called=%v)", ok, called)
	}

	// PASS on address 3 (both offline nil catalog and online catalog with timeFormat).
	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) {
		conn, cleanup := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
			if pkt.addr == 3 && pkt.flags == gnpFlagQuery && pkt.class == gnpClassStatus && pkt.op == gnpOpDateTime {
				return false, []byte{10, 45, 23, 2, 8, 12, 26}, 0
			}
			return false, nil, 0x17
		})
		t.Cleanup(cleanup)
		return conn, nil
	}
	check, ok = diagnoseBaseClock(engage, nil, true)
	if !ok || check.State != "PASS" || !strings.Contains(check.Detail, "2026-12-08 23:45:10") || !strings.Contains(check.Detail, "address 3") {
		t.Fatalf("addr 3 diagnostic = (%+v, %v)", check, ok)
	}
	timeFormatCaps := &modelcatalog.Capabilities{Properties: map[string]modelcatalog.Property{"timeFormat": {Name: "timeFormat"}}}
	check, ok = diagnoseBaseClock(engage, timeFormatCaps, true)
	if !ok || check.State != "PASS" || !strings.Contains(check.Detail, "address 3") {
		t.Fatalf("catalog timeFormat diagnostic = (%+v, %v)", check, ok)
	}

	// UNAVAILABLE on NAK (never FAIL).
	connNAK, cleanupNAK := newFakeClockHidraw(t, func(fakeClockPacket) (bool, []byte, byte) {
		return false, nil, 0x17
	})
	defer cleanupNAK()
	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return connNAK, nil }
	check, ok = diagnoseBaseClock(engage, nil, true)
	if !ok || check.State != "UNAVAILABLE" {
		t.Fatalf("NAK diagnostic = (%+v, %v), want UNAVAILABLE", check, ok)
	}

	// FAIL on invalid decoded payload.
	connBad, cleanupBad := newFakeClockHidraw(t, func(pkt fakeClockPacket) (bool, []byte, byte) {
		if pkt.addr == 3 {
			return false, []byte{61, 0, 0, 1, 1, 1, 26}, 0 // invalid seconds=61
		}
		return false, nil, 0x17
	})
	defer cleanupBad()
	openClockHidraw = func(*jabra_DeviceInfo) (*hidrawConn, error) { return connBad, nil }
	check, ok = diagnoseBaseClock(engage, nil, true)
	if !ok || check.State != "FAIL" {
		t.Fatalf("invalid payload diagnostic = (%+v, %v), want FAIL", check, ok)
	}
}

type clockServiceCLIAPI struct {
	cliOwnerTestAPI
	reads int
	syncs int
}

func (a *clockServiceCLIAPI) GetDeviceClock(*uint16) (ipc.ClockInfo, error) {
	a.reads++
	return ipc.ClockInfo{
		DeviceID:  0,
		Device:    "Jabra Engage 75 SE",
		PID:       0x1142,
		Address:   3,
		Time:      "2026-12-08 23:45:10",
		DayOfWeek: 2,
		Weekday:   "Tuesday",
	}, nil
}

func (a *clockServiceCLIAPI) SyncDeviceClock(*uint16) (ipc.ClockSyncResult, error) {
	a.syncs++
	return ipc.ClockSyncResult{
		DeviceID: 0,
		Device:   "Jabra Engage 75 SE",
		PID:      0x1142,
		Address:  3,
		Before:   ipc.ClockInfo{DeviceID: 0, Device: "Jabra Engage 75 SE", PID: 0x1142, Address: 3, Time: "2026-12-08 23:40:00", DayOfWeek: 2, Weekday: "Tuesday"},
		Target:   "2026-12-08 23:45:10",
		After:    ipc.ClockInfo{DeviceID: 0, Device: "Jabra Engage 75 SE", PID: 0x1142, Address: 3, Time: "2026-12-08 23:45:10", DayOfWeek: 2, Weekday: "Tuesday"},
		Verified: true,
	}, nil
}

func TestClockServiceCLIAndArgParsingAndCompletion(t *testing.T) {
	for _, bad := range [][]string{{"foo"}, {"sync", "sync"}, {"--json", "--json"}, {"sync", "extra"}} {
		if _, err := parseClockArgs(bad); err == nil {
			t.Fatalf("parseClockArgs(%v) unexpectedly succeeded", bad)
		}
	}
	if cmd, err := parseClockArgs([]string{"--json", "sync"}); err != nil || !cmd.Sync || !cmd.JSON {
		t.Fatalf("parseClockArgs(--json sync) = (%+v, %v)", cmd, err)
	}
	if cmd, err := parseClockArgs([]string{"sync", "--help"}); err != nil || !cmd.Help {
		t.Fatalf("parseClockArgs(sync --help) = (%+v, %v)", cmd, err)
	}

	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "clock.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	api := &clockServiceCLIAPI{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if conn, err := listener.Accept(); err == nil {
			ipc.HandleConnection(conn, api)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(); <-done }()

	var out bytes.Buffer
	if err := runServiceCLI(client, []string{"clock"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Jabra Engage 75 SE (0b0e:1142, address 3)") || !strings.Contains(out.String(), "2026-12-08 23:45:10 (Tuesday)") {
		t.Fatalf("clock output = %q", out.String())
	}

	out.Reset()
	if err := runServiceCLI(client, []string{"clock", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var gotInfo ipc.ClockInfo
	if err := json.Unmarshal(out.Bytes(), &gotInfo); err != nil || gotInfo.Time != "2026-12-08 23:45:10" || gotInfo.Address != 3 {
		t.Fatalf("clock --json output = %q err=%v", out.String(), err)
	}

	out.Reset()
	if err := runServiceCLI(client, []string{"clock", "sync"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Before: 2026-12-08 23:40:00") || !strings.Contains(out.String(), "verified read-back") {
		t.Fatalf("clock sync output = %q", out.String())
	}

	out.Reset()
	if err := runServiceCLI(client, []string{"clock", "sync", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var gotSync ipc.ClockSyncResult
	if err := json.Unmarshal(out.Bytes(), &gotSync); err != nil || !gotSync.Verified || gotSync.After.Time != "2026-12-08 23:45:10" {
		t.Fatalf("clock sync --json output = %q err=%v", out.String(), err)
	}

	if api.reads != 2 || api.syncs != 2 {
		t.Fatalf("reads=%d syncs=%d, want 2/2", api.reads, api.syncs)
	}

	// Verify Bash completion includes clock and sync.
	if !strings.Contains(shellcompletion.JabridgeBash, " clock ") || !strings.Contains(shellcompletion.JabridgeBash, "clock)") || !strings.Contains(shellcompletion.JabridgeBash, "sync --json --help") {
		t.Fatal("Bash completion is missing clock command entries")
	}
}

type tuiClockTestAPI struct {
	cliOwnerTestAPI
	mu         sync.Mutex
	clockTime  string
	clockErr   error
	readCalls  int
	syncCalls  int
	lastSyncID *uint16
}

func (a *tuiClockTestAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	return []ipc.SettingInfo{
		{Device: "headset", Key: "sidetone", Label: "Sidetone", Value: "On", Editable: true, Choices: []string{"Off", "On"}},
	}, nil
}

func (a *tuiClockTestAPI) GetDeviceClock(*uint16) (ipc.ClockInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.readCalls++
	if a.clockErr != nil {
		return ipc.ClockInfo{}, a.clockErr
	}
	return ipc.ClockInfo{
		DeviceID:  0,
		Device:    "Jabra Engage 75 SE",
		PID:       0x1142,
		Address:   3,
		Time:      a.clockTime,
		DayOfWeek: 3,
		Weekday:   "Wednesday",
	}, nil
}

func (a *tuiClockTestAPI) SyncDeviceClock(id *uint16) (ipc.ClockSyncResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncCalls++
	if id != nil {
		copyID := *id
		a.lastSyncID = &copyID
	}
	before := a.clockTime
	a.clockTime = "2026-12-09 00:27:36"
	return ipc.ClockSyncResult{
		DeviceID: 0,
		Device:   "Jabra Engage 75 SE",
		PID:      0x1142,
		Address:  3,
		Before:   ipc.ClockInfo{DeviceID: 0, Device: "Jabra Engage 75 SE", PID: 0x1142, Address: 3, Time: before, DayOfWeek: 3, Weekday: "Wednesday"},
		Target:   "2026-12-09 00:27:36",
		After:    ipc.ClockInfo{DeviceID: 0, Device: "Jabra Engage 75 SE", PID: 0x1142, Address: 3, Time: a.clockTime, DayOfWeek: 3, Weekday: "Wednesday"},
		Verified: true,
	}, nil
}

type tuiOlderNoClockTestAPI struct {
	ipc.API
}

func (*tuiOlderNoClockTestAPI) ListSettings(string) ([]ipc.SettingInfo, error) {
	return []ipc.SettingInfo{
		{Device: "headset", Key: "sidetone", Label: "Sidetone", Value: "On", Editable: true, Choices: []string{"Off", "On"}},
	}, nil
}

func startTUIClockTestServer(t *testing.T, api ipc.API) *tuiIPCBackend {
	t.Helper()
	dir, err := os.MkdirTemp("", "clk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				ipc.HandleConnection(c, api)
			}(conn)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, socket)
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	backend := newTUIIPCBackend(client, socket, nil)
	t.Cleanup(func() {
		backend.close()
		_ = listener.Close()
		wg.Wait()
	})
	return backend
}

func TestTUIBaseClockRowAndSync(t *testing.T) {
	t.Run("ipc-sync", func(t *testing.T) {
		withMenuState(t)
		api := &tuiClockTestAPI{clockTime: "2026-12-09 00:10:00"}
		backend := startTUIClockTestServer(t, api)
		oldBackend := currentTUIBackend()
		setTUIBackend(backend)
		t.Cleanup(func() { setTUIBackend(oldBackend) })

		base := &jabra_DeviceInfo{
			deviceID:         0,
			instance:         "engage75-se",
			vendorID:         jabraVendorID,
			productID:        0x1142,
			deviceName:       "Jabra Engage 75 SE",
			deviceConnection: deviceConnectionType_USB,
		}
		withDeviceState(t, devices{0: base}, 0, -1)

		_, values, err := loadIPCSettings(settingScopeHeadset)
		if err != nil {
			t.Fatalf("loadIPCSettings failed: %v", err)
		}
		if len(values) != 2 || values[0].Clock == nil {
			t.Fatalf("expected Base clock row prepended before settings, got %d rows: %+v", len(values), values)
		}
		clockRow := values[0]
		if clockRow.label() != "Base clock" || clockRow.valueName() != "2026-12-09 00:10" || !clockRow.editable() || clockRow.usesEditor() {
			t.Fatalf("unexpected clock row: label=%q value=%q editable=%t usesEditor=%t", clockRow.label(), clockRow.valueName(), clockRow.editable(), clockRow.usesEditor())
		}
		if !strings.Contains(clockRow.detailLine(), "sync to local computer time") {
			t.Fatalf("unexpected detail line: %q", clockRow.detailLine())
		}
		currentSelection = 0
		if actions := settingsActionBar(values); !slices.Contains(actions, "Enter Sync clock") {
			t.Fatalf("expected Enter Sync clock action hint, got %v", actions)
		}

		headsetSettingsValues = values
		menuState = screenHeadsetSettings
		headsetSettingsScope = settingScopeHeadset
		results := make(chan actionResult, 1)
		toggleSelectedSetting(settingScopeHeadset, results)
		select {
		case res := <-results:
			endUIActivity(res.activityID)
			if res.err != nil {
				t.Fatalf("clock sync action failed: %v", res.err)
			}
			if res.message != "Clock synced: 2026-12-09 00:27:36" || !res.refreshHeadsetSettings {
				t.Fatalf("unexpected action result: msg=%q refresh=%t", res.message, res.refreshHeadsetSettings)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for TUI clock sync result")
		}

		api.mu.Lock()
		syncCalls, lastID := api.syncCalls, api.lastSyncID
		api.mu.Unlock()
		if syncCalls != 1 || lastID == nil || *lastID != 0 {
			t.Fatalf("syncCalls=%d lastSyncID=%v, want 1 / 0", syncCalls, lastID)
		}

		// Reload reflects the updated clock.
		_, reloaded, err := loadIPCSettings(settingScopeHeadset)
		if err != nil {
			t.Fatalf("reload failed: %v", err)
		}
		if len(reloaded) < 1 || reloaded[0].Clock == nil || reloaded[0].valueName() != "2026-12-09 00:27" {
			t.Fatalf("reloaded clock row = %+v, want 2026-12-09 00:27", reloaded)
		}
	})

	t.Run("older-daemon", func(t *testing.T) {
		withMenuState(t)
		backend := startTUIClockTestServer(t, &tuiOlderNoClockTestAPI{API: &cliOwnerTestAPI{}})
		oldBackend := currentTUIBackend()
		setTUIBackend(backend)
		t.Cleanup(func() { setTUIBackend(oldBackend) })

		base := &jabra_DeviceInfo{
			deviceID:         0,
			vendorID:         jabraVendorID,
			productID:        0x1142,
			deviceName:       "Jabra Engage 75 SE",
			deviceConnection: deviceConnectionType_USB,
		}
		withDeviceState(t, devices{0: base}, 0, -1)

		_, values, err := loadIPCSettings(settingScopeHeadset)
		if err != nil {
			t.Fatalf("loadIPCSettings failed on older daemon: %v", err)
		}
		for _, v := range values {
			if v.Clock != nil {
				t.Fatal("older service without device.clock capability should not show Base clock row")
			}
		}
	})

	t.Run("non-clock", func(t *testing.T) {
		withMenuState(t)
		api := &tuiClockTestAPI{clockTime: "2026-12-09 00:10:00"}
		backend := startTUIClockTestServer(t, api)
		oldBackend := currentTUIBackend()
		setTUIBackend(backend)
		t.Cleanup(func() { setTUIBackend(oldBackend) })

		headset := &jabra_DeviceInfo{
			deviceID:         0,
			vendorID:         jabraVendorID,
			productID:        0x24b9,
			deviceName:       "Jabra Evolve2 85",
			deviceConnection: deviceConnectionType_USB,
		}
		withDeviceState(t, devices{0: headset}, 0, -1)

		_, values, err := loadIPCSettings(settingScopeHeadset)
		if err != nil {
			t.Fatalf("loadIPCSettings failed: %v", err)
		}
		api.mu.Lock()
		reads := api.readCalls
		api.mu.Unlock()
		if reads != 0 {
			t.Fatalf("non-clock device triggered %d GetDeviceClock calls", reads)
		}
		for _, v := range values {
			if v.Clock != nil {
				t.Fatal("non-clock device should not show Base clock row")
			}
		}
	})

	t.Run("clock-nak", func(t *testing.T) {
		withMenuState(t)
		api := &tuiClockTestAPI{clockErr: errors.New("GNP NAK: 0x01")}
		backend := startTUIClockTestServer(t, api)
		oldBackend := currentTUIBackend()
		setTUIBackend(backend)
		t.Cleanup(func() { setTUIBackend(oldBackend) })

		base := &jabra_DeviceInfo{
			deviceID:         0,
			vendorID:         jabraVendorID,
			productID:        0x1142,
			deviceName:       "Jabra Engage 75 SE",
			deviceConnection: deviceConnectionType_USB,
		}
		withDeviceState(t, devices{0: base}, 0, -1)

		_, values, err := loadIPCSettings(settingScopeHeadset)
		if err != nil {
			t.Fatalf("loadIPCSettings should still succeed when clock read NAKs: %v", err)
		}
		if len(values) != 1 || values[0].Clock != nil {
			t.Fatalf("expected only normal settings row when clock NAKs, got %+v", values)
		}
	})
}
