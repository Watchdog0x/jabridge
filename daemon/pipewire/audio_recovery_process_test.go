package pipewire

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecoveryCaptureProcessTargetsOneMicrophoneAndStops(t *testing.T) {
	dir := t.TempDir()
	argsPath := filepath.Join(dir, "args.txt")
	sigPath := filepath.Join(dir, "signal.txt")
	t.Setenv("PATH", dir)
	t.Setenv("RECOVERY_TEST_ARGS", argsPath)
	t.Setenv("RECOVERY_TEST_SIG", sigPath)
	for name, script := range map[string]string{
		"pw-cli": "#!/bin/sh\nexit 0\n",
		"pw-cat": "#!/bin/sh\ntrap 'printf sigterm > \"$RECOVERY_TEST_SIG\"; exit 0' TERM\nprintf '%s\\n' \"$@\" > \"$RECOVERY_TEST_ARGS\"\nprintf 'simulated microphone data'\nwhile :; do /bin/sleep 0.05; done\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	capture, err := startRecoveryCapture(ctx, "101", "jabridge-recovery-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = capture.Close() }()
	deadline := time.Now().Add(time.Second)
	var args []byte
	for time.Now().Before(deadline) {
		args, _ = os.ReadFile(argsPath)
		if len(args) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, want := range []string{"--target\n101\n", "--channel-map\nMONO\n", "--record", "--raw", `"node.dont-fallback":true`, `"node.dont-reconnect":true`, `"node.dont-move":true`} {
		if !strings.Contains(string(args), want) {
			t.Fatalf("missing %q in %s", want, args)
		}
	}
	if !capture.Alive() {
		t.Fatal("capture exited before cancellation")
	}
	cancel()
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
	if capture.Alive() {
		t.Fatal("capture left running after cancellation")
	}
	sigData, _ := os.ReadFile(sigPath)
	if string(sigData) != "sigterm" {
		t.Fatalf("expected graceful SIGTERM to pw-cat, got %q", sigData)
	}
}

func TestRecoveryNodeCommandRequiresPayloadAndChecksStderr(t *testing.T) {
	t.Setenv("PIPEWIRE_DEBUG", "3")
	t.Setenv("LC_ALL", "da_DK.UTF-8")
	cases := []struct {
		name      string
		stderr    string
		stdout    string
		wantError bool
	}{
		{
			name:      "valid-pod-no-stderr",
			stdout:    "Object: size 8, type Spa:Pod:Object:Command:Node (262148), id Spa:Pod:Object:Command:Node:Suspend (0)\n",
			wantError: false,
		},
		{
			name:      "debug-warning-stderr-with-valid-pod-succeeds",
			stderr:    "[I][00001.123] pw.context | pipewire debug line\n[W][00001.124] pw.cli | transient global removed\n",
			stdout:    "Object: size 8, type Spa:Pod:Object:Command:Node (262148), id Spa:Pod:Object:Command:Node:Suspend (0)\n",
			wantError: false,
		},
		{
			name:      "remote-error-zero-exit-fails-redacted",
			stderr:    "remote 0: error id:1 PRIVATE_PATH\n",
			stdout:    "Object: size 8, type Spa:Pod:Object:Command:Node (262148), id Spa:Pod:Object:Command:Node:Suspend (0)\n",
			wantError: true,
		},
		{
			name:      "cli-error-zero-exit-fails-redacted",
			stderr:    "Error: \"send-command PRIVATE_OBJECT\"\n",
			stdout:    "",
			wantError: true,
		},
		{
			name:      "missing-pod-stdout-fails",
			stderr:    "",
			stdout:    "",
			wantError: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			sent := filepath.Join(dir, "sent")
			envPath := filepath.Join(dir, "env")
			t.Setenv("RECOVERY_NODE_SENT", sent)
			t.Setenv("RECOVERY_NODE_ENV", envPath)
			script := fmt.Sprintf(
				"#!/bin/sh\nprintf 'LC_ALL=%%s PIPEWIRE_DEBUG=%%s\\n' \"$LC_ALL\" \"$PIPEWIRE_DEBUG\" > \"$RECOVERY_NODE_ENV\"\nif [ \"$#\" -ne 4 ] || [ \"$4\" != '{}' ]; then printf 'Error: command-json is required\\n' >&2; exit 0; fi\nprintf %%s %q >&2\nprintf %%s %q\nprintf sent > \"$RECOVERY_NODE_SENT\"\nexit 0\n",
				tc.stderr, tc.stdout,
			)
			if err := os.WriteFile(filepath.Join(dir, "pw-cli"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			err := recoveryNodeCommand(context.Background(), 10, "Suspend")
			if _, sentErr := os.Stat(sent); sentErr != nil {
				t.Fatal("node command was not sent", sentErr)
			}
			envBytes, envErr := os.ReadFile(envPath)
			if envErr != nil || strings.TrimSpace(string(envBytes)) != "LC_ALL=C PIPEWIRE_DEBUG=0" {
				t.Fatalf("pw-cli env = %q (err=%v), want LC_ALL=C PIPEWIRE_DEBUG=0", envBytes, envErr)
			}
			if (err != nil) != tc.wantError {
				t.Fatalf("err = %v, wantError = %v", err, tc.wantError)
			}
			if err != nil && strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("private stderr exposed", err)
			}
		})
	}
}

func TestRecoveryCommandStderrRemainsBoundedThroughCopy(t *testing.T) {
	var stderr recoveryCommandStderr
	if _, err := io.Copy(&stderr, strings.NewReader(strings.Repeat("x", 2<<20))); err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 4096 {
		t.Fatal("stderr capture exceeded its bound", stderr.Len())
	}
}
