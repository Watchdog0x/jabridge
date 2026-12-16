package main

import (
	"bytes"
	"encoding/json"
	"errors"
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
	"github.com/Watchdog0x/jabridge/internal/completion"
)

type fakeDongleSearchSnapshot struct {
	searchStarted bool
	searchStopped bool
	connected     int
	connectedList []int
	session       string
	connects      int
	selectedID    uint16
	selectCalls   int
}

// fakeDongleSearchAPI records the pairing search and selection calls the IPC
// layer makes. Embedding jabraAPIBridge supplies the rest of ipc.API; these
// tests only reach the overridden endpoints, so no hardware is touched.
type fakeDongleSearchAPI struct {
	jabraAPIBridge
	mu            sync.Mutex
	searchStarted bool
	searchStopped bool
	connected     int
	connectedList []int
	session       string
	connects      int
	selectedID    uint16
	selectCalls   int
	state         ipc.SearchState
	searchErr     error
	stopErr       error
	connectErr    error
	selectErr     error
}

func (f *fakeDongleSearchAPI) snapshot() fakeDongleSearchSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fakeDongleSearchSnapshot{
		searchStarted: f.searchStarted,
		searchStopped: f.searchStopped,
		connected:     f.connected,
		connectedList: append([]int(nil), f.connectedList...),
		session:       f.session,
		connects:      f.connects,
		selectedID:    f.selectedID,
		selectCalls:   f.selectCalls,
	}
}

func (f *fakeDongleSearchAPI) SearchNewDevices() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchStarted = true
	return f.searchErr
}

func (f *fakeDongleSearchAPI) GetSearchState() ipc.SearchState {
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.state
	state.Devices = append([]ipc.PairedDeviceInfo(nil), f.state.Devices...)
	return state
}

func (f *fakeDongleSearchAPI) StopSearch() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchStopped = true
	return f.stopErr
}

func (f *fakeDongleSearchAPI) ConnectSearchDevice(int) error { return nil }

func (f *fakeDongleSearchAPI) ConnectSearchDeviceBound(index int, session string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.connectErr != nil {
		return f.connectErr
	}
	f.connects++
	f.connected = index
	f.connectedList = append(f.connectedList, index)
	f.session = session
	return nil
}

func (f *fakeDongleSearchAPI) SelectDevice(id uint16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.selectErr != nil {
		return f.selectErr
	}
	f.selectCalls++
	f.selectedID = id
	return nil
}

func TestIPCBTPairingFlow(t *testing.T) {
	session := strings.Repeat("a", 32)
	api := &fakeDongleSearchAPI{state: ipc.SearchState{
		State:    "complete",
		Count:    1,
		Session:  session,
		DeviceID: 0,
		Devices:  []ipc.PairedDeviceInfo{{ID: 0, Name: "Jabra Evolve3 75"}},
	}}
	client := policyIPCClient(t, api)

	var out bytes.Buffer
	if err := runIPCBTTo(client, []string{"search"}, &out); err != nil {
		t.Fatal(err)
	}
	var searchResp map[string]bool
	if err := json.Unmarshal(out.Bytes(), &searchResp); err != nil || !searchResp["ok"] {
		t.Fatalf("search stdout = %q (err=%v), want {\"ok\": true}", out.String(), err)
	}
	if !api.snapshot().searchStarted {
		t.Fatal("bt.search did not reach SearchNewDevices")
	}

	out.Reset()
	if err := runIPCBTTo(client, []string{"status"}, &out); err != nil {
		t.Fatal(err)
	}
	var gotState ipc.SearchState
	if err := json.Unmarshal(out.Bytes(), &gotState); err != nil {
		t.Fatalf("status stdout is not valid SearchState JSON: %v\n%s", err, out.String())
	}
	if gotState.State != "complete" || gotState.Count != 1 || gotState.Session != session || len(gotState.Devices) != 1 || gotState.Devices[0].Name != "Jabra Evolve3 75" {
		t.Fatalf("status JSON = %+v", gotState)
	}

	wantIndices := []struct {
		arg  string
		want int
	}{
		{"0", 0},
		{"2", 2},
		{"08", 8},
		{"010", 10},
		{"63", 63},
	}
	for _, tc := range wantIndices {
		out.Reset()
		if err := runIPCBTTo(client, []string{"connect", tc.arg, session}, &out); err != nil {
			t.Fatalf("connect %q failed: %v", tc.arg, err)
		}
		var connectResp map[string]bool
		if err := json.Unmarshal(out.Bytes(), &connectResp); err != nil || !connectResp["ok"] {
			t.Fatalf("connect %q stdout = %q (err=%v), want {\"ok\": true}", tc.arg, out.String(), err)
		}
	}
	snap := api.snapshot()
	expectedList := []int{0, 2, 8, 10, 63}
	if snap.connects != len(expectedList) || !slices.Equal(snap.connectedList, expectedList) || snap.session != session {
		t.Fatalf("connect calls = %d (%v), session %q; want %v", snap.connects, snap.connectedList, snap.session, expectedList)
	}

	out.Reset()
	if err := runIPCBTTo(client, []string{"stop"}, &out); err != nil {
		t.Fatal(err)
	}
	var stopResp map[string]bool
	if err := json.Unmarshal(out.Bytes(), &stopResp); err != nil || !stopResp["ok"] {
		t.Fatalf("stop stdout = %q (err=%v), want {\"ok\": true}", out.String(), err)
	}
	if !api.snapshot().searchStopped {
		t.Fatal("bt.search.stop did not reach StopSearch")
	}

	for _, helpArg := range []string{"--help", "-h", "help"} {
		out.Reset()
		if err := runIPCBTTo(nil, []string{helpArg}, &out); err != nil {
			t.Fatalf("bt %s failed: %v", helpArg, err)
		}
		for _, want := range []string{"jabridge ipc bt search", "jabridge ipc bt status", "jabridge ipc bt stop", "jabridge ipc bt connect INDEX SESSION"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("bt %s output missing %q:\n%s", helpArg, want, out.String())
			}
		}
	}
}

func TestIPCBTPairingRejectsInvalidParameters(t *testing.T) {
	api := &fakeDongleSearchAPI{}
	client := policyIPCClient(t, api)
	session := strings.Repeat("a", 32)

	cases := []struct {
		name string
		args []string
	}{
		{"no subcommand", nil},
		{"unknown subcommand", []string{"find"}},
		{"search with argument", []string{"search", "extra"}},
		{"status with argument", []string{"status", "extra"}},
		{"stop with argument", []string{"stop", "extra"}},
		{"connect without session", []string{"connect", "0"}},
		{"connect with extra argument", []string{"connect", "0", session, "extra"}},
		{"connect with non-numeric index", []string{"connect", "abc", session}},
		{"connect with negative index", []string{"connect", "-1", session}},
		{"connect with index too large", []string{"connect", "64", session}},
		{"connect with uint8 overflow", []string{"connect", "256", session}},
		{"connect with large overflow", []string{"connect", "999", session}},
		{"connect with hex index 0x1", []string{"connect", "0x1", session}},
		{"connect with hex index 0x10", []string{"connect", "0x10", session}},
		{"connect with binary index 0b10", []string{"connect", "0b10", session}},
		{"connect with underscored index", []string{"connect", "1_0", session}},
		{"connect with short session", []string{"connect", "0", "short"}},
		{"connect with long session", []string{"connect", "0", session + "a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := runIPCBTTo(client, tc.args, &out); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
	if connects := api.snapshot().connects; connects != 0 {
		t.Fatalf("invalid parameters reached the pairing layer %d time(s)", connects)
	}
}

func TestIPCBTPairingPropagatesDaemonErrors(t *testing.T) {
	session := strings.Repeat("b", 32)
	api := &fakeDongleSearchAPI{
		searchErr:  errors.New("dongle control is not ready"),
		stopErr:    errors.New("stop search failed"),
		connectErr: errors.New("search has changed"),
	}
	client := policyIPCClient(t, api)

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"search error", []string{"search"}, "dongle control is not ready"},
		{"stop error", []string{"stop"}, "stop search failed"},
		{"connect error", []string{"connect", "1", session}, "search has changed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runIPCBTTo(client, tc.args, &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runIPCBTTo(%v) = %v, want substring %q", tc.args, err, tc.want)
			}
		})
	}
}

func startTestIPCSocket(t *testing.T, api ipc.API) string {
	t.Helper()
	socketPath := filepath.Join(t.TempDir(), "jabridge-test.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			ipc.HandleConnection(conn, api)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		wg.Wait()
	})
	return socketPath
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		done <- buf.String()
	}()
	callErr := fn()
	_ = w.Close()
	os.Stdout = old
	output := <-done
	_ = r.Close()
	return output, callErr
}

func TestRunIPCTopLevelBTAndSelectBase10(t *testing.T) {
	// Help for `jabridge ipc bt --help` must not require a running daemon.
	t.Setenv("JABRIDGE_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	for _, helpArg := range []string{"--help", "-h", "help"} {
		out, err := captureStdout(t, func() error {
			return runIPC([]string{"bt", helpArg})
		})
		if err != nil {
			t.Fatalf("runIPC(bt %s) without daemon failed: %v", helpArg, err)
		}
		if !strings.Contains(out, "jabridge ipc bt search") {
			t.Fatalf("runIPC(bt %s) output missing usage:\n%s", helpArg, out)
		}
	}

	session := strings.Repeat("c", 32)
	api := &fakeDongleSearchAPI{state: ipc.SearchState{
		State:    "searching",
		Count:    1,
		Session:  session,
		DeviceID: 3,
		Devices:  []ipc.PairedDeviceInfo{{ID: 0, Name: "Jabra Evolve2 75"}},
	}}
	t.Setenv("JABRIDGE_SOCKET", startTestIPCSocket(t, api))

	if out, err := captureStdout(t, func() error { return runIPC([]string{"bt", "search"}) }); err != nil || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("runIPC(bt search) = %q, err=%v", out, err)
	}
	if out, err := captureStdout(t, func() error { return runIPC([]string{"bt", "status"}) }); err != nil || !strings.Contains(out, session) {
		t.Fatalf("runIPC(bt status) = %q, err=%v", out, err)
	}
	if out, err := captureStdout(t, func() error { return runIPC([]string{"bt", "connect", "010", session}) }); err != nil || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("runIPC(bt connect 010) = %q, err=%v", out, err)
	}
	if out, err := captureStdout(t, func() error { return runIPC([]string{"bt", "stop"}) }); err != nil || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("runIPC(bt stop) = %q, err=%v", out, err)
	}

	snap := api.snapshot()
	if !snap.searchStarted || !snap.searchStopped || snap.connects != 1 || snap.connected != 10 || snap.session != session {
		t.Fatalf("top level bt snapshot = %+v", snap)
	}

	if out, err := captureStdout(t, func() error { return runIPC([]string{"select", "010"}) }); err != nil || !strings.Contains(out, "Device selected.") {
		t.Fatalf("runIPC(select 010) = %q, err=%v", out, err)
	}
	if snap := api.snapshot(); snap.selectCalls != 1 || snap.selectedID != 10 {
		t.Fatalf("select 010 snapshot = %+v, want selectedID=10", snap)
	}

	for _, bad := range []string{"0x1", "-1", "0b10", "1_0", "65536"} {
		if _, err := captureStdout(t, func() error { return runIPC([]string{"select", bad}) }); err == nil {
			t.Fatalf("runIPC(select %q) succeeded, expected error", bad)
		}
	}
	if snap := api.snapshot(); snap.selectCalls != 1 {
		t.Fatalf("invalid select args reached SelectDevice (%d total calls)", snap.selectCalls)
	}
}

func TestIPCMethodTimeouts(t *testing.T) {
	cases := []struct {
		method string
		want   time.Duration
	}{
		{"settings.set", 90 * time.Second},
		{"settings.list", 90 * time.Second},
		{"device.reset.bound", 90 * time.Second},
		{"bt.search.connect", 45 * time.Second},
		{"bt.connect", 45 * time.Second},
		{"bt.disconnect", 45 * time.Second},
		{"bt.forget", 45 * time.Second},
		{"bt.search", 15 * time.Second},
		{"bt.search.stop", 15 * time.Second},
		{"device.select", 15 * time.Second},
		{"device.busylight", 10 * time.Second},
		{"bt.search.status", 5 * time.Second},
		{"devices.list", 5 * time.Second},
		{"service.ping", 5 * time.Second},
	}
	for _, tc := range cases {
		if got := ipcMethodTimeout(tc.method); got != tc.want {
			t.Errorf("ipcMethodTimeout(%q) = %v, want %v", tc.method, got, tc.want)
		}
	}
}

func runBashCompletion(t *testing.T, dir, words, index string) []string {
	t.Helper()
	cmd := exec.Command("bash")
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = strings.NewReader(completion.JabridgeBash + "\nCOMP_WORDS=(" + words + ")\nCOMP_CWORD=" + index + "\n_jabridge_completion\nprintf '%s\\n' \"${COMPREPLY[@]}\"\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash completion (%s, idx=%s) failed: %v\n%s", words, index, err, out)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestBashCompletionIPCBTPairingAndPolish(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}

	cases := []struct {
		name     string
		words    string
		index    string
		want     []string
		forbid   []string
		wantNone bool
	}{
		{
			name:  "top level includes --daemon and models",
			words: "jabridge ''",
			index: "1",
			want:  []string{"--daemon", "daemon", "models", "ipc"},
		},
		{
			name:  "ipc includes bt",
			words: "jabridge ipc ''",
			index: "2",
			want:  []string{"bt", "select", "busylight", "--help"},
		},
		{
			name:  "ipc bt subcommands",
			words: "jabridge ipc bt ''",
			index: "3",
			want:  []string{"search", "status", "stop", "connect", "--help"},
		},
		{
			name:  "models options",
			words: "jabridge models ''",
			index: "2",
			want:  []string{"--all", "--help"},
		},
		{
			name:   "busylight --json completes modes",
			words:  "jabridge busylight --json ''",
			index:  "3",
			want:   []string{"auto", "on", "off", "status"},
			forbid: []string{"--json"},
		},
		{
			name:   "clock --json completes sync",
			words:  "jabridge clock --json ''",
			index:  "3",
			want:   []string{"sync"},
			forbid: []string{"--json"},
		},
		{
			name:  "headset volume includes --help",
			words: "jabridge headset volume ''",
			index: "3",
			want:  []string{"get", "info", "50", "--help"},
		},
		{
			name:  "debug includes --buttons=false",
			words: "jabridge debug ''",
			index: "2",
			want:  []string{"--buttons", "--buttons=false", "--dect-image-info", "--output"},
		},
		{
			name:     "buttons --seconds completes nothing",
			words:    "jabridge buttons --seconds ''",
			index:    "3",
			wantNone: true,
		},
		{
			name:  "settings set camera prefix",
			words: "jabridge settings set camera.",
			index: "3",
			want:  []string{"camera.runtime-zoom-mode", "camera.zoom-mode-in-config-mode"},
		},
		{
			name:  "settings set camera value",
			words: "jabridge settings set camera.runtime-zoom-mode ''",
			index: "4",
			want:  []string{"fullScreen", "intelligentZoom"},
		},
		{
			name:  "sound lists microphone alias",
			words: "jabridge sound ''",
			index: "2",
			want:  []string{"mic", "microphone"},
		},
		{
			name:  "sound microphone subcommands",
			words: "jabridge sound microphone ''",
			index: "3",
			want:  []string{"volume", "mute", "status"},
		},
		{
			name:  "sound microphone mute modes",
			words: "jabridge sound microphone mute ''",
			index: "4",
			want:  []string{"on", "off", "toggle"},
		},
		{
			name:  "firmware subcommands include check detect version",
			words: "jabridge firmware ''",
			index: "2",
			want:  []string{"status", "check", "download", "verify", "install", "detect", "manifest", "languages", "version", "--help"},
		},
		{
			name:  "firmware download includes --help",
			words: "jabridge firmware download ''",
			index: "3",
			want:  []string{"--pid", "--version", "--out", "--help"},
		},
		{
			name:     "history rejects extra args",
			words:    "jabridge history clear ''",
			index:    "3",
			wantNone: true,
		},
		{
			name:     "use rejects extra args",
			words:    "jabridge use usb ''",
			index:    "3",
			wantNone: true,
		},
		{
			name:     "service rejects extra args",
			words:    "jabridge service status ''",
			index:    "3",
			wantNone: true,
		},
		{
			name:     "completion rejects extra args",
			words:    "jabridge completion bash ''",
			index:    "3",
			wantNone: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runBashCompletion(t, "", tc.words, tc.index)
			if tc.wantNone {
				if len(got) != 0 {
					t.Fatalf("expected no completions for %q, got %v", tc.words, got)
				}
				return
			}
			for _, w := range tc.want {
				if !slices.Contains(got, w) {
					t.Fatalf("completion for %q missing %q: got %v", tc.words, w, got)
				}
			}
			for _, f := range tc.forbid {
				if slices.Contains(got, f) {
					t.Fatalf("completion for %q unexpectedly contained %q: got %v", tc.words, f, got)
				}
			}
		})
	}

	t.Run("firmware download --out completes directories only", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "fwdir"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "fwfile.zip"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := runBashCompletion(t, dir, "jabridge firmware download --out ''", "4")
		if !slices.Contains(got, "fwdir") || slices.Contains(got, "fwfile.zip") {
			t.Fatalf("firmware download --out completion = %v, want fwdir without fwfile.zip", got)
		}
	})

	t.Run("firmware detect completes files", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "sample.zip"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := runBashCompletion(t, dir, "jabridge firmware detect ''", "3")
		if !slices.Contains(got, "sample.zip") {
			t.Fatalf("firmware detect completion = %v, want sample.zip", got)
		}
	})
}
