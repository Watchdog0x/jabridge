package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/internal/btsearch"
	"github.com/Watchdog0x/jabridge/internal/history"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"golang.org/x/sys/unix"
)

func TestWriteDeviceActionEvidenceSummaryFormatsAndScrubsPrivacy(t *testing.T) {
	ts := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	events := []history.Event{
		{Time: ts, Session: "aaaaaaaaaaaaaaaa", Operation: 1, Component: "device", Action: "pairing-search", Phase: "start", USBProduct: 0x2e56},
		{Time: ts.Add(time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 1, Component: "device", Action: "pairing-search", Phase: "ok", USBProduct: 0x2e56, DurationMS: 42},
		{Time: ts.Add(2 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 2, Component: "device", Action: "pairing-pair", Phase: "ok", USBProduct: 0x2e56, DurationMS: 1850},
		{Time: ts.Add(3 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 3, Component: "device", Action: "pairing-connect", Phase: "error", USBProduct: 0x24c9, Error: "timeout", DurationMS: 15000},
		{Time: ts.Add(4 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 4, Component: "device", Action: "pairing-disconnect", Phase: "ok", USBProduct: 0x245e, DurationMS: 95},
		{Time: ts.Add(5 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 5, Component: "device", Action: "pairing-forget", Phase: "ok", USBProduct: 0x2e50, DurationMS: 220},
		{Time: ts.Add(6 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 6, Component: "device", Action: "reset", Phase: "start", USBProduct: 0x2e57},
		{Time: ts.Add(12 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 6, Component: "device", Action: "reset", Phase: "observed", USBProduct: 0x2e57, ResetOutcome: "restart-verified", DurationMS: 6100},
		{Time: ts.Add(13 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 7, Component: "device", Action: "reset", Phase: "ok", USBProduct: 0x24c7, ResetOutcome: "requested", DurationMS: 15},
		{Time: ts.Add(14 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 8, Component: "device", Action: "reset", Phase: "observed", USBProduct: 0x2e50, ResetOutcome: "rejected", Error: "device-rejected", DurationMS: 19},
		{Time: ts.Add(15 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 9, Component: "firmware", Action: "firmware-install", Phase: "ok", USBProduct: 0x2e50, DurationMS: 19000},
		{Time: ts.Add(16 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 10, Component: "firmware", Action: "run", Phase: "ok", USBProduct: 0x245e, DurationMS: 12000},
		{Time: ts.Add(17 * time.Second), Session: "aaaaaaaaaaaaaaaa", Operation: 11, Component: "firmware", Action: "language-install", Phase: "error", USBProduct: 0x2549, Error: "version-mismatch", DurationMS: 400},
		{Time: ts.Add(18 * time.Second), Session: "bbbbbbbbbbbbbbbb", Operation: 1, Component: "device", Action: "pairing-search", Phase: "start", USBProduct: 0x24ae},
		// Untrusted PII in raw fields must never pass through the summary.
		{Time: ts.Add(19 * time.Second), Session: "bbbbbbbbbbbbbbbb", Operation: 2, Component: "device", Action: "pairing-connect", Phase: "error", USBProduct: 0x2e56, Error: "AA:BB:CC:DD:EE:FF PRIVATE_HEADSET SN999888", Input: "PRIVATE_PAYLOAD", Setting: "PRIVATE_NAME"},
	}

	var out bytes.Buffer
	writeDeviceActionEvidenceSummary(&out, events)
	text := out.String()
	for _, want := range []string{
		"Recorded device action evidence (latest 16 retained operations):",
		"2026-12-27T08:00:01Z USB 0b0e:2e56 pairing-search: PASS (duration=42ms)",
		"2026-12-27T08:00:02Z USB 0b0e:2e56 pairing-pair: PASS (duration=1850ms)",
		"2026-12-27T08:00:03Z USB 0b0e:24c9 pairing-connect: FAIL (timeout) (duration=15000ms)",
		"2026-12-27T08:00:04Z USB 0b0e:245e pairing-disconnect: PASS (duration=95ms)",
		"2026-12-27T08:00:05Z USB 0b0e:2e50 pairing-forget: PASS (duration=220ms)",
		"2026-12-27T08:00:12Z USB 0b0e:2e57 reset: PASS (reset=restart-verified; duration=6100ms)",
		"2026-12-27T08:00:13Z USB 0b0e:24c7 reset: PASS (reset=requested; duration=15ms)",
		"2026-12-27T08:00:14Z USB 0b0e:2e50 reset: FAIL (device-rejected) (reset=rejected; duration=19ms)",
		"2026-12-27T08:00:15Z USB 0b0e:2e50 firmware-install: PASS (duration=19000ms)",
		"2026-12-27T08:00:16Z USB 0b0e:245e firmware-install: PASS (duration=12000ms)",
		"2026-12-27T08:00:17Z USB 0b0e:2549 language-install: FAIL (version-mismatch) (duration=400ms)",
		"2026-12-27T08:00:18Z USB 0b0e:24ae pairing-search: INCOMPLETE",
		"2026-12-27T08:00:19Z USB 0b0e:2e56 pairing-connect: FAIL (other)",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("summary missing %q:\n%s", want, text)
		}
	}
	for _, secret := range []string{"AA:BB:CC:DD:EE:FF", "PRIVATE_HEADSET", "SN999888", "PRIVATE_PAYLOAD", "PRIVATE_NAME"} {
		if strings.Contains(text, secret) {
			t.Fatalf("summary leaked private string %q:\n%s", secret, text)
		}
	}

	var empty bytes.Buffer
	writeDeviceActionEvidenceSummary(&empty, nil)
	if !strings.Contains(empty.String(), "No device action evidence recorded yet.") {
		t.Fatalf("unexpected empty summary:\n%s", empty.String())
	}
}

func TestWriteDeviceActionEvidenceSummaryIsBoundedTo16(t *testing.T) {
	ts := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	var events []history.Event
	for i := range 25 {
		events = append(events, history.Event{
			Time:       ts.Add(time.Duration(i) * time.Second),
			Session:    "aaaaaaaaaaaaaaaa",
			Operation:  uint64(i + 1),
			Component:  "device",
			Action:     "pairing-search",
			Phase:      "ok",
			USBProduct: 0x2e56,
		})
	}
	var out bytes.Buffer
	writeDeviceActionEvidenceSummary(&out, events)
	if got := strings.Count(out.String(), "pairing-search: PASS"); got != 16 {
		t.Fatalf("expected 16 retained rows, got %d:\n%s", got, out.String())
	}
}

func TestDeviceActionsRecordPrivacySafeHistory(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("STATE_DIRECTORY", "")
	historyDir, err := history.Directory()
	if err != nil {
		t.Fatal(err)
	}
	recorder := &history.Recorder{Dir: historyDir}
	restore := history.SetActive(recorder)
	t.Cleanup(restore)

	// 1. Unsupported dongle pairing search records FAIL without PII.
	withDeviceState(t, devices{0: {
		deviceID: 0, instance: "unsup", productID: 0xa345, isDongle: true,
		deviceName: "PRIVATE_DONGLE_NAME", serialNumber: "PRIVATE_SERIAL_001", hidrawPath: "synthetic",
	}}, -1, 0)
	if err := setDongleInBTPairing(true); err == nil {
		t.Fatal("unsupported dongle unexpectedly allowed pairing mode")
	}

	// 2. Remembered connect/disconnect/forget record distinct actions without leaking MAC or name.
	link390 := &jabra_DeviceInfo{
		deviceID: 0, instance: "link390", productID: 0x2e56, isDongle: true,
		deviceName: "PRIVATE_LINK390", serialNumber: "PRIVATE_SERIAL_002", hidrawPath: "synthetic",
		pairingList: &pairingList{pairedDevices: []pairedDevice{
			{deviceName: "PRIVATE_HEADSET_NAME", deviceBTAddr: [6]byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}, isConnected: true},
			{deviceName: "PRIVATE_OTHER_HEADSET", deviceBTAddr: [6]byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66}, isConnected: false},
		}},
	}
	withDeviceState(t, devices{0: link390}, -1, 0)
	if err := connectRememberedDevice(0); err != nil {
		t.Fatalf("already connected remembered device failed: %v", err)
	}
	if err := disconnectRememberedDevice(1); err != nil {
		t.Fatalf("already disconnected remembered device failed: %v", err)
	}
	// Forget fails on synthetic hidraw path, recording a single `pairing-forget` FAIL without extra disconnect.
	if err := forgetRememberedDevice(1); err == nil {
		t.Fatal("forget unexpectedly succeeded on synthetic hidraw path")
	}

	// 3. Stop search and connect search bound record `pairing-search` and `pairing-pair`.
	ioCounter := &previewSearchCounter{}
	session, err := btsearch.Start(context.Background(), ioCounter, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	nativeSearch.Lock()
	oldSession, oldTarget, oldToken := nativeSearch.session, nativeSearch.target, nativeSearch.token
	nativeSearch.session, nativeSearch.target, nativeSearch.token = session, link390, strings.Repeat("d", 32)
	nativeSearch.Unlock()
	t.Cleanup(func() {
		nativeSearch.Lock()
		nativeSearch.session, nativeSearch.target, nativeSearch.token = oldSession, oldTarget, oldToken
		nativeSearch.Unlock()
		_ = session.Stop()
	})
	// Invalid index records `pairing-pair` FAIL cleanly.
	if err := connectSearchDeviceBound(9, strings.Repeat("d", 32)); err == nil {
		t.Fatal("out of range search index succeeded")
	}
	if err := stopNativeSearch(); err != nil {
		t.Fatalf("stopNativeSearch failed: %v", err)
	}

	// 4. Regular FactoryReset records reset start + PASS (requested) and FAIL (rejected) for Link 370 / 380c.
	for _, tc := range []struct {
		pid uint16
		ack bool
	}{{0x245e, true}, {0x24c9, false}} {
		dongle := &jabra_DeviceInfo{
			deviceID: 0, instance: "reset-dongle", productID: tc.pid, isDongle: true,
			deviceName: "PRIVATE_RESET_DONGLE", serialNumber: "PRIVATE_RESET_SERIAL", hidrawPath: "synthetic",
		}
		withDeviceState(t, devices{0: dongle}, -1, 0)
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		hostFile := os.NewFile(uintptr(fds[0]), "reset-host")
		peerFile := os.NewFile(uintptr(fds[1]), "reset-peer")
		done := make(chan struct{})
		go func(ack bool) {
			defer close(done)
			buf := make([]byte, 64)
			n, readErr := peerFile.Read(buf)
			if readErr != nil || n < 7 {
				return
			}
			replyClass, replyOp := byte(0xfe), byte(0x09)
			if ack {
				replyClass, replyOp = 0xff, 0x00
			}
			reply, buildErr := buildGNPReport(0, buf[3], 0xc0, replyClass, replyOp, nil)
			if buildErr == nil {
				reply[2] = gnpSrcDongle
				_, _ = peerFile.Write(reply)
			}
		}(tc.ack)
		resetErr := factoryResetConfirmedWith(0, func(*jabra_DeviceInfo) *hidrawConn {
			return &hidrawConn{f: hostFile, path: "synthetic", reportSize: 64}
		})
		<-done
		_ = peerFile.Close()
		if tc.ack && resetErr != nil {
			t.Fatalf("Link 370 reset ACK failed: %v", resetErr)
		}
		if !tc.ack && resetErr == nil {
			t.Fatal("Link 380c reset NAK unexpectedly succeeded")
		}
	}

	// Render full writeHistoryReport and verify both summaries and zero private leaks.
	var report bytes.Buffer
	writeHistoryReport(&report)
	text := report.String()
	for _, want := range []string{
		"Recorded setting write evidence",
		"Recorded device action evidence",
		"USB 0b0e:a345 pairing-search: FAIL (unsupported)",
		"USB 0b0e:2e56 pairing-connect: PASS",
		"USB 0b0e:2e56 pairing-disconnect: PASS",
		"USB 0b0e:2e56 pairing-forget: FAIL",
		"USB 0b0e:2e56 pairing-pair: FAIL",
		"USB 0b0e:2e56 pairing-search: PASS",
		"USB 0b0e:245e reset: PASS (reset=requested",
		"USB 0b0e:24c9 reset: FAIL (device-rejected) (reset=rejected",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("history report missing %q:\n%s", want, text)
		}
	}
	files, err := filepath.Glob(filepath.Join(historyDir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("history files = %v err=%v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		"PRIVATE_DONGLE_NAME", "PRIVATE_SERIAL_001", "PRIVATE_LINK390", "PRIVATE_SERIAL_002",
		"PRIVATE_HEADSET_NAME", "PRIVATE_OTHER_HEADSET", "PRIVATE_RESET_DONGLE", "PRIVATE_RESET_SERIAL",
		"aa:bb:cc:dd:ee:ff", "aabbccddeeff", "11:22:33:44:55:66", "112233445566",
	} {
		if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(secret)) || strings.Contains(strings.ToLower(text), strings.ToLower(secret)) {
			t.Fatalf("private data %q leaked to disk or debug report", secret)
		}
	}
}

func TestLink390AllPIDsVersionIndependentEligibility(t *testing.T) {
	for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56, 0x2e57} {
		if !scopedControlPID(pid) {
			t.Fatalf("scopedControlPID(0x%04x) = false", pid)
		}
		for _, pair := range [][2]string{{"04-0F", "3.3.16"}, {"04-10", "3.2.0"}, {"04-10", "1.3.0"}} {
			device := &jabra_DeviceInfo{
				vendorID:         jabraVendorID,
				productID:        pid,
				isDongle:         true,
				deviceConnection: deviceConnectionType_USB,
				instance:         strings.Repeat("a", 32),
				serialNumber:     "SERIAL-TEST",
				usbGeneration:    "1:2:1:2",
				usbDevicePath:    "/sys/bus/usb/devices/1-1",
				variantType:      pair[0],
				firmwareVersion:  pair[1],
			}
			if !eligibleLink390Reset(device) {
				t.Fatalf("eligibleLink390Reset rejected Link 390 %04x %s/%s", pid, pair[0], pair[1])
			}
			if !exactDongleSettingProfile(device) {
				t.Fatalf("exactDongleSettingProfile rejected Link 390 %04x %s/%s", pid, pair[0], pair[1])
			}
			profile := &modelcatalog.Capabilities{
				PID:                  pid,
				Variant:              strings.ToLower(pair[0]),
				Firmware:             pair[1],
				DeviceFirmware:       pair[1],
				ExactFirmwareProfile: true,
			}
			if !matchingDongleSettingModel(device, profile) {
				t.Fatalf("matchingDongleSettingModel rejected Link 390 %04x %s/%s", pid, pair[0], pair[1])
			}
			// Catalog mismatch stays rejected.
			mismatch := *profile
			mismatch.Firmware = "9.9.9"
			if matchingDongleSettingModel(device, &mismatch) {
				t.Fatalf("matchingDongleSettingModel accepted mismatched firmware for %04x", pid)
			}
		}
	}
}
