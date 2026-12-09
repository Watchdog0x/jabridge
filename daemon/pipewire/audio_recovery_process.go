package pipewire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// RecoveryCapture owns the short-lived capture process. Its output is discarded,
// never saved or passed to another audio device.
type RecoveryCapture interface {
	Alive() bool
	Close() error
}

type recoveryCaptureProcess struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (p *recoveryCaptureProcess) Alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *recoveryCaptureProcess) Close() error {
	p.cancel()
	select {
	case <-p.done:
		return nil
	case <-time.After(2 * time.Second):
		return errors.New("temporary microphone process has not stopped")
	}
}

func recoveryCommandEnv() []string {
	raw := os.Environ()
	env := make([]string, 0, len(raw)+2)
	for _, entry := range raw {
		if strings.HasPrefix(entry, "LC_ALL=") || strings.HasPrefix(entry, "PIPEWIRE_DEBUG=") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "LC_ALL=C", "PIPEWIRE_DEBUG=0")
}

func startRecoveryCapture(parent context.Context, serial, name string) (RecoveryCapture, error) {
	if _, err := strconv.ParseUint(serial, 10, 64); err != nil || serial == "0" {
		return nil, errors.New("microphone identity unavailable")
	}
	if _, err := exec.LookPath("pw-cli"); err != nil {
		return nil, errors.New("audio recovery needs pw-cli from PipeWire")
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	props, _ := json.Marshal(map[string]any{"node.name": name, "application.name": "Jabridge audio recovery", "media.role": "Music", "node.dont-fallback": true, "node.dont-reconnect": true, "node.dont-move": true})
	command := exec.CommandContext(ctx, "pw-cat", "--record", "--raw", "--target", serial, "--channels", "1", "--channel-map", "MONO", "--rate", "48000", "--format", "s16", "--properties", string(props), "-")
	command.Stdout, command.Stderr = io.Discard, io.Discard
	command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		return command.Process.Signal(syscall.SIGTERM)
	}
	command.WaitDelay = time.Second
	if err := command.Start(); err != nil {
		cancel()
		return nil, errors.New("cannot start temporary capture; audio recovery needs pw-cat from PipeWire")
	}
	p := &recoveryCaptureProcess{cancel: cancel, done: make(chan struct{})}
	go func() { _ = command.Wait(); close(p.done) }()
	return p, nil
}

func recoveryNodeCommandStderrHasError(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "Error:") ||
			strings.HasPrefix(trimmed, "Broken installation") ||
			strings.HasPrefix(trimmed, "Can't create") ||
			strings.HasPrefix(trimmed, "Can't connect") ||
			(strings.HasPrefix(trimmed, "remote ") && strings.Contains(trimmed, ": error")) {
			return true
		}
	}
	return false
}

func recoveryNodeCommand(parent context.Context, id int, action string) error {
	if id <= 0 || action != "Suspend" && action != "Start" {
		return errors.New("invalid playback recovery command")
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	// pw-cli requires command-json even for commands without payload fields.
	// Its parser can print an error and still exit 0, so inspect both stderr
	// error lines and the dispatched Spa:Pod:Object:Command:Node:<action> stdout.
	command := exec.CommandContext(ctx, "pw-cli", "send-command", strconv.Itoa(id), action, "{}")
	command.Env = recoveryCommandEnv()
	var stdout, stderr recoveryCommandStderr
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("PipeWire playback restart command failed")
	}
	if recoveryNodeCommandStderrHasError(stderr.String()) {
		return errors.New("PipeWire reported an error while restarting playback")
	}
	if !strings.Contains(stdout.String(), "Spa:Pod:Object:Command:Node:"+action) {
		return errors.New("PipeWire did not confirm playback restart command dispatch")
	}
	return nil
}

type recoveryCommandStderr struct{ buffer bytes.Buffer }

func (b *recoveryCommandStderr) Len() int { return b.buffer.Len() }

func (b *recoveryCommandStderr) String() string { return b.buffer.String() }

func (b *recoveryCommandStderr) Write(p []byte) (int, error) {
	const limit = 4096
	if remain := limit - b.Len(); remain > 0 {
		_, _ = b.buffer.Write(p[:min(len(p), remain)])
	}
	return len(p), nil
}
