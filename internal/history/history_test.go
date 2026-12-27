package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func testRecorder(t *testing.T) (*Recorder, *time.Time) {
	t.Helper()
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	return &Recorder{Dir: filepath.Join(t.TempDir(), "history"), clock: func() time.Time { return now }}, &now
}

func TestHistorySurvivesFreshRecorderAndScrubsPrivateStrings(t *testing.T) {
	r, _ := testRecorder(t)
	event := Event{Component: "tui", Action: "key", Phase: "observed", Screen: "headset-settings", USBProduct: 0x4052, Connection: "usb", Method: "PRIVATE_SERIAL", Setting: "PRIVATE_NAME", Error: "PRIVATE_ERROR", Command: "PRIVATE_TOKEN", Input: "PRIVATE_KEY"}
	if err := r.Append(event); err != nil {
		t.Fatal(err)
	}
	fresh := &Recorder{Dir: r.Dir, clock: r.clock}
	events, skipped, err := fresh.Read(200)
	if err != nil || skipped != 0 || len(events) != 1 {
		t.Fatal(events, skipped, err)
	}
	if events[0].USBProduct != 0x4052 || events[0].Screen != "headset-settings" {
		t.Fatal(events[0])
	}
	files, _ := os.ReadDir(r.Dir)
	for _, file := range files {
		path := filepath.Join(r.Dir, file.Name())
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatal(info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "PRIVATE") {
			t.Fatal("private data reached disk")
		}
	}
}

func TestFirmwareStageHistoryOmitsPrivateValues(t *testing.T) {
	for _, action := range []string{"dfu-enter", "dfu-runtime", "dfu-transfer", "dfu-verify", "sitel-plan", "sitel-identify", "sitel-enter", "sitel-wait-boot", "sitel-open-boot", "sitel-prepare", "sitel-restart-boot", "sitel-transfer", "sitel-verify", "sitel-start-runtime", "sitel-wait-runtime", "sitel-activate", "csr-prepare", "csr-transfer", "csr-verify", "csr-commit", "csr-reattach"} {
		event := sanitize(Event{Component: "firmware", Action: action, Phase: "observed", USBProduct: 0x0422, Connection: "usb", Setting: "PRIVATE_SERIAL", Input: "PRIVATE_BYTES"})
		if event.Component != "firmware" || event.Action != action || event.Setting != "" || strings.Contains(event.Input, "PRIVATE") {
			t.Fatal(event)
		}
	}
}

type testCodedError struct {
	code string
	text string
	err  error
}

func (e testCodedError) Error() string {
	if e.text != "" {
		return e.text
	}
	if e.err != nil {
		return e.err.Error()
	}
	return "coded error"
}
func (e testCodedError) Unwrap() error       { return e.err }
func (e testCodedError) HistoryCode() string { return e.code }

func TestFirmwareErrorCodesAllowlistAndScrubbing(t *testing.T) {
	allowedCodes := []string{
		"not-docked",
		"device-busy",
		"recovery-required",
		"version-mismatch",
		"identity-changed",
		"opt-in-required",
		"verify-failed",
		"cancelled",
	}
	r, _ := testRecorder(t)
	for _, code := range allowedCodes {
		err := testCodedError{code: code, text: "PRIVATE_SERIAL /tmp/secret/path Jabra Engage 75"}
		if got := Classify(err); got != code {
			t.Fatalf("Classify(%q) = %q, want %q", code, got, code)
		}
		event := sanitize(Event{Component: "firmware", Action: "csr-verify", Phase: "error", USBProduct: 0x2517, Connection: "usb", Error: code})
		if event.Error != code {
			t.Fatalf("sanitize scrubbed allowed firmware error code %q -> %q", code, event.Error)
		}
		if err := r.Append(event); err != nil {
			t.Fatalf("Append(%q): %v", code, err)
		}
		if !strings.Contains(Describe(event), "error="+code) {
			t.Fatalf("Describe missing error=%s: %s", code, Describe(event))
		}
	}

	// Unlisted or private HistoryCode values must never pass Classify or sanitize.
	rejectedCodes := []string{
		"other",
		"PRIVATE_CODE",
		"/dev/hidraw9",
		"SN12345678",
		"Jabra Engage 75",
		"custom-firmware-error",
		"not-docked extra",
	}
	for _, bad := range rejectedCodes {
		err := testCodedError{code: bad, text: "PRIVATE_TEXT /home/user/fw.zip"}
		if got := Classify(err); got != "failed" {
			t.Fatalf("Classify(unlisted %q) = %q, want failed", bad, got)
		}
		event := sanitize(Event{Component: "firmware", Action: bad, Phase: "error", Error: bad})
		if event.Action != "other" || event.Error != "other" {
			t.Fatalf("sanitize leaked unlisted code %q: %+v", bad, event)
		}
		if err := r.Append(event); err != nil {
			t.Fatalf("Append(bad %q): %v", bad, err)
		}
	}

	// Verify no private text ever reached disk.
	files, err := filepath.Glob(filepath.Join(r.Dir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("history files = %v err=%v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"PRIVATE", "/dev/hidraw9", "SN12345678", "Jabra Engage 75", "custom-firmware-error"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("private or unlisted value %q reached disk:\n%s", secret, string(raw))
		}
	}
}

func TestClassifyPreservesFallbacksAndCancellationPrecedence(t *testing.T) {
	// context.Canceled must win over any wrapped firmware HistoryCode.
	canceledWrapped := fmt.Errorf("stopped: %w: %w", testCodedError{code: "not-docked", text: "headset not docked"}, context.Canceled)
	if got := Classify(canceledWrapped); got != "cancelled" {
		t.Fatalf("Classify(canceled+coded) = %q, want cancelled", got)
	}
	// An allowlisted HistoryCode must win over "cancelled"/"canceled" text fallbacks.
	for _, tc := range []struct {
		code string
		text string
	}{
		{"not-docked", "operation cancelled because headset is not docked"},
		{"verify-failed", "transfer canceled after verification failure"},
	} {
		if got := Classify(testCodedError{code: tc.code, text: tc.text}); got != tc.code {
			t.Fatalf("Classify(coded %q with cancel text) = %q, want %q", tc.code, got, tc.code)
		}
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"cancelled-prompt", errors.New("firmware install cancelled"), "cancelled"},
		{"dect-cancelled-prompt", errors.New("DECT firmware install cancelled"), "cancelled"},
		{"canceled-us", errors.New("context canceled"), "cancelled"},
		{"etimedout", unix.ETIMEDOUT, "timeout"},
		{"timeout-text", errors.New("hidraw read timed out"), "timeout"},
		{"disconnected-text", errors.New("device disconnected"), "disconnected"},
		{"nak-text", errors.New("device returned NAK"), "device-rejected"},
		{"permission-text", errors.New("permission denied"), "permission"},
	} {
		if got := Classify(tc.err); got != tc.want {
			t.Fatalf("%s: Classify(%v) = %q, want %q", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestSetActiveCapturesAndRestoresProcessRecorder(t *testing.T) {
	r, _ := testRecorder(t)
	restore := SetActive(r)
	t.Cleanup(restore)
	finish := Begin(Event{Component: "firmware", Action: "csr-prepare", USBProduct: 0x2517, Connection: "usb"})
	finish(nil)
	restore()
	if active.Load() != nil {
		t.Fatal("SetActive restore did not clear active recorder")
	}
	// Verify restore is idempotent and does not clobber a subsequent SetActive.
	r2, _ := testRecorder(t)
	restore2 := SetActive(r2)
	t.Cleanup(restore2)
	restore()
	if active.Load() != r2 {
		t.Fatal("second call to restore clobbered subsequent active recorder")
	}
	restore2()
	events, skipped, err := r.Read(10)
	if err != nil || skipped != 0 || len(events) != 2 {
		t.Fatalf("events=%+v skipped=%d err=%v", events, skipped, err)
	}
	if events[0].Action != "csr-prepare" || events[0].Phase != "start" || events[1].Action != "csr-prepare" || events[1].Phase != "ok" {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestSettingStageHistoryRetainsOnlyEvidence(t *testing.T) {
	RegisterSettings("voice-prompts")
	event := sanitize(Event{Component: "device", Action: "setting-readback", Phase: "error", Operation: 42, Setting: "voice-prompts", Error: "readback-mismatch", Input: "PRIVATE_VALUE"})
	if event.Action != "setting-readback" || event.Setting != "voice-prompts" || event.Operation != 42 || event.Error != "readback-mismatch" || event.Input != "other" {
		t.Fatal(event)
	}
	if Classify(errors.New("setting readback mismatch")) != "readback-mismatch" {
		t.Fatal("readback mismatch was not classified")
	}
}

func TestRotationAndAgeRetentionAreBounded(t *testing.T) {
	r, now := testRecorder(t)
	r.limit = 512
	for day := 0; day < 10; day++ {
		for index := 0; index < 20; index++ {
			if err := r.Append(Event{Component: "tui", Action: "key", Phase: "observed", Selection: index}); err != nil {
				t.Fatal(err)
			}
		}
		if day < 9 {
			*now = now.AddDate(0, 0, 1)
		}
	}
	files, err := os.ReadDir(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range files {
		if !logFileName.MatchString(entry.Name()) {
			continue
		}
		count++
		if !retainedName(entry.Name(), *now) {
			t.Fatalf("expired log retained: %s", entry.Name())
		}
		info, _ := entry.Info()
		if info.Size() > 512 {
			t.Fatal(info.Size())
		}
	}
	if count > RetentionDays*2 {
		t.Fatal(count)
	}
	events, _, err := r.Read(1)
	if err != nil || len(events) != 1 || events[0].Selection != 19 {
		t.Fatal(events, err)
	}
}

func TestSymlinkAndHardlinkTargetsAreRejected(t *testing.T) {
	for _, hard := range []bool{false, true} {
		t.Run(fmt.Sprint(hard), func(t *testing.T) {
			r, now := testRecorder(t)
			if err := os.MkdirAll(r.Dir, 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "keep")
			if err := os.WriteFile(target, []byte("keep unchanged"), 0o600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(r.Dir, "events-"+now.Format("2006-01-02")+".jsonl")
			var err error
			if hard {
				err = os.Link(target, path)
			} else {
				err = os.Symlink(target, path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Append(Event{Action: "run"}); err == nil {
				t.Fatal("linked log accepted")
			}
			data, _ := os.ReadFile(target)
			if string(data) != "keep unchanged" {
				t.Fatal("target changed")
			}
		})
	}
}

func TestLockContentionDoesNotHangCaller(t *testing.T) {
	r, _ := testRecorder(t)
	fd, err := r.openDirectory(true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	unlock, err := r.lock(fd)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	started := time.Now()
	err = r.Append(Event{Component: "tui", Action: "run"})
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatal(err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("history blocked the caller")
	}
}

func TestClearLeavesUnrelatedFilesAlone(t *testing.T) {
	r, _ := testRecorder(t)
	if err := r.Append(Event{Action: "run"}); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(r.Dir, "notes.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Clear(); err != nil {
		t.Fatal(err)
	}
	events, _, err := r.Read(200)
	if err != nil || len(events) != 0 {
		t.Fatal(events, err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "keep" {
		t.Fatal("unrelated file removed")
	}
}

func TestTruncatedTailDoesNotSwallowNextRecord(t *testing.T) {
	r, now := testRecorder(t)
	if err := r.Append(Event{Action: "run", Phase: "start"}); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(r.Dir, "events-"+now.Format("2006-01-02")+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"time":`); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	if err := r.Append(Event{Action: "run", Phase: "ok"}); err != nil {
		t.Fatal(err)
	}
	events, skipped, err := r.Read(200)
	if err != nil || len(events) != 2 || skipped != 1 {
		t.Fatal(events, skipped, err)
	}
}

func TestDeferredPanicIsNotRecordedAsSuccess(t *testing.T) {
	var completed error
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		var result error
		defer EndDeferred(func(err error) { completed = err }, &result)
		panic("synthetic")
	}()
	if recovered != "synthetic" || !errors.Is(completed, ErrPanic) {
		t.Fatal(recovered, completed)
	}
}

func TestExistingOutputFileHasUsefulPrivateErrorCategory(t *testing.T) {
	if got := Classify(os.ErrExist); got != "already-exists" {
		t.Fatalf("category = %q", got)
	}
}

func TestHistoryChild(t *testing.T) {
	mode := os.Getenv("JABRIDGE_TEST_HISTORY_CHILD")
	if mode == "" {
		return
	}
	r := &Recorder{Dir: os.Getenv("JABRIDGE_TEST_HISTORY_DIR")}
	if mode == "interrupted" {
		if err := r.Append(Event{Component: "tui", Action: "action", Phase: "start", Operation: 7}); err != nil {
			t.Fatal(err)
		}
		os.Exit(17)
	}
	for i := 0; i < 20; i++ {
		for retry := 0; ; retry++ {
			err := r.Append(Event{Component: "ipc-client", Action: "request", Phase: "ok", Operation: uint64(i + 1)})
			if err == nil {
				break
			}
			if !errors.Is(err, unix.EWOULDBLOCK) || retry >= 100 {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func childCommand(dir, mode string) *exec.Cmd {
	command := exec.Command(os.Args[0], "-test.run=^TestHistoryChild$")
	command.Env = append(os.Environ(), "JABRIDGE_TEST_HISTORY_CHILD="+mode, "JABRIDGE_TEST_HISTORY_DIR="+dir)
	return command
}

func TestConcurrentProcessesProduceCompleteRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	a, b := childCommand(dir, "write"), childCommand(dir, "write")
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	if err := a.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := b.Wait(); err != nil {
		t.Fatal(err)
	}
	events, skipped, err := (&Recorder{Dir: dir}).Read(200)
	if err != nil || skipped != 0 || len(events) != 40 {
		t.Fatal(len(events), skipped, err)
	}
}

func TestInterruptedProcessLeavesStartForLaterDebug(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	err := childCommand(dir, "interrupted").Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatal(err)
	}
	events, _, err := (&Recorder{Dir: dir}).Read(200)
	if err != nil || len(events) != 1 || events[0].Phase != "start" || events[0].Operation != 7 {
		t.Fatal(events, err)
	}
}

func TestHeadsetVolumeHistoryKeepsOnlyBoundedRequests(t *testing.T) {
	for _, value := range []int{0, 50, 100} {
		event := sanitize(Event{Component: "device", Action: "volume", Phase: "ok", Command: "headset", Subcommand: "volume", Method: "device.volume", VolumePercent: &value})
		if event.VolumePercent == nil || *event.VolumePercent != value || event.Action != "volume" || event.Method != "device.volume" {
			t.Fatal("volume history was lost", event)
		}
		if !strings.Contains(Describe(event), "requested-volume=") {
			t.Fatal("volume request described as an observation")
		}
	}
	for _, value := range []int{-1, 101} {
		if sanitize(Event{Component: "device", Action: "volume", VolumePercent: &value}).VolumePercent != nil {
			t.Fatal("out of range history value retained")
		}
	}
	value := 50
	if sanitize(Event{Component: "device", Action: "settings", VolumePercent: &value}).VolumePercent != nil {
		t.Fatal("unrelated event carries a volume request")
	}
	if !TraceMethod("device.volume") {
		t.Fatal("headset volume request not traced")
	}
}

func TestFreshSearchConnectIsRecordedWithoutTracingStatusPolls(t *testing.T) {
	if !TraceMethod("bt.search.connect") || TraceMethod("bt.search.status") {
		t.Fatal("fresh pairing missing from history or status polling traced")
	}
	r, _ := testRecorder(t)
	if err := r.Append(Event{Component: "ipc-server", Action: "request", Phase: "error", Method: "bt.search.connect", Error: "failed", Operation: 42, Input: "PRIVATE_SEARCH_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	// Read sanitizes again. Inspect durable bytes first so a write-side privacy
	// regression cannot be hidden by the round trip below.
	files, err := filepath.Glob(filepath.Join(r.Dir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatal("missing raw history file", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "PRIVATE_SEARCH_TOKEN") {
		t.Fatal("search parameters reached the raw history file")
	}
	var raw Event
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw.Input, "PRIVATE_SEARCH_TOKEN") {
		t.Fatal("encoded search parameters reached the raw history file")
	}
	if raw.Method != "bt.search.connect" || raw.Operation != 42 || raw.Phase != "error" {
		t.Fatal("pairing evidence lost before reading", raw)
	}
	events, skipped, err := r.Read(10)
	if err != nil || skipped != 0 || len(events) != 1 || events[0].Method != "bt.search.connect" || events[0].Operation != 42 || strings.Contains(events[0].Input, "PRIVATE") {
		t.Fatal("pairing trace lost or private parameters retained", events, skipped, err)
	}
}

func TestClockHistoryTracingAndSanitization(t *testing.T) {
	if !TraceMethod("device.sync_clock") || TraceMethod("device.clock") {
		t.Fatal("clock trace allowlist mismatch")
	}
	if got := Classify(errors.New("clock readback mismatch: delta 12s")); got != "readback-mismatch" {
		t.Fatalf("Classify(clock readback mismatch) = %q, want readback-mismatch", got)
	}
	RegisterSettings("clock")
	event := sanitize(Event{
		Component:  "device",
		Action:     "setting-readback",
		Phase:      "ok",
		Command:    "clock",
		Subcommand: "sync",
		Method:     "device.sync_clock",
		Setting:    "clock",
		Input:      "PRIVATE_VALUE",
	})
	if event.Command != "clock" || event.Subcommand != "sync" || event.Method != "device.sync_clock" || event.Setting != "clock" || event.Input != "other" {
		t.Fatalf("unexpected sanitized clock event: %+v", event)
	}
	readEvent := sanitize(Event{Component: "ipc-server", Action: "request", Phase: "error", Method: "device.clock"})
	if readEvent.Method != "device.clock" {
		t.Fatalf("device.clock method was scrubbed: %+v", readEvent)
	}
}

func TestDeviceActionHistoryAllowlistAndPrivacy(t *testing.T) {
	r, _ := testRecorder(t)
	actions := []struct {
		component string
		action    string
		method    string
	}{
		{"device", "pairing-search", "bt.search"},
		{"device", "pairing-search", "bt.search.stop"},
		{"device", "pairing-search", "bt.pair"},
		{"device", "pairing-pair", "bt.search.connect"},
		{"device", "pairing-connect", "bt.connect"},
		{"device", "pairing-disconnect", "bt.disconnect"},
		{"device", "pairing-forget", "bt.forget"},
		{"device", "reset", "device.reset"},
		{"firmware", "firmware-install", ""},
		{"firmware", "language-install", ""},
	}
	for index, tc := range actions {
		event := Event{
			Component:  tc.component,
			Action:     tc.action,
			Phase:      "ok",
			Operation:  uint64(index + 1),
			USBProduct: 0x2e56,
			Connection: "usb",
			Method:     tc.method,
			Setting:    "AA:BB:CC:DD:EE:FF",
			Input:      "PRIVATE_HEADSET_NAME",
			Error:      "PRIVATE_SERIAL_12345",
		}
		if err := r.Append(event); err != nil {
			t.Fatalf("Append(%s): %v", tc.action, err)
		}
	}
	events, skipped, err := r.Read(50)
	if err != nil || skipped != 0 || len(events) != len(actions) {
		t.Fatalf("events=%d skipped=%d err=%v", len(events), skipped, err)
	}
	for index, tc := range actions {
		got := events[index]
		if got.Component != tc.component || got.Action != tc.action || got.Method != tc.method || got.USBProduct != 0x2e56 || got.Setting != "" || got.Input != "other" || got.Error != "other" {
			t.Fatalf("event %d mismatch: %+v", index, got)
		}
	}
	files, err := filepath.Glob(filepath.Join(r.Dir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("history files = %v err=%v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"AA:BB:CC:DD:EE:FF", "PRIVATE_HEADSET_NAME", "PRIVATE_SERIAL_12345"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("private string %q leaked to disk:\n%s", secret, string(raw))
		}
	}
}
