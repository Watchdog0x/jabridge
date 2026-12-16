package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Watchdog0x/jabridge/daemon"
	"github.com/Watchdog0x/jabridge/daemon/buttons"
	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

func runIPC(args []string) error {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help")) {
		printIPCUsage()
		return nil
	}
	if args[0] == "bt" && len(args) == 2 && (args[1] == "--help" || args[1] == "-h" || args[1] == "help") {
		printIPCBTUsage(os.Stdout)
		return nil
	}

	connectContext, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := ipc.Dial(connectContext, ipcSocketPath())
	if err != nil {
		return fmt.Errorf("service is not running; run 'jabridge service start': %w", err)
	}
	defer func() { _ = client.Close() }()

	switch args[0] {
	case "capabilities":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc capabilities")
		}
		var capabilities ipc.ServiceCapabilities
		if err := ipcCall(client, "service.capabilities", nil, &capabilities); err != nil {
			return err
		}
		return printIPCJSON(capabilities)
	case "buttons":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc buttons")
		}
		var state buttons.Status
		if err := ipcCall(client, "buttons.status", nil, &state); err != nil {
			return err
		}
		return printIPCJSON(state)
	case "ping":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc ping")
		}
		ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := client.Ping(ctx); err != nil {
			return err
		}
		fmt.Println("Service is ready.")
		return nil
	case "sound":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc sound")
		}
		var sound pipewire.SoundState
		if err := ipcCall(client, "sound.list", nil, &sound); err != nil {
			return err
		}
		return printIPCJSON(sound)
	case "devices":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc devices")
		}
		var devices []ipc.DeviceInfo
		if err := ipcCall(client, "devices.list", nil, &devices); err != nil {
			return err
		}
		return printIPCJSON(devices)
	case "battery":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc battery")
		}
		var battery ipc.BatteryInfo
		if err := ipcCall(client, "device.battery", nil, &battery); err != nil {
			return err
		}
		return printIPCJSON(battery)
	case "busylight":
		if len(args) > 2 {
			return errors.New("usage: jabridge ipc busylight [auto|on|off]")
		}
		var params any
		if len(args) == 2 {
			params = map[string]string{"mode": args[1]}
		}
		var status ipc.BusylightStatus
		if err := ipcCall(client, "device.busylight", params, &status); err != nil {
			return err
		}
		return printIPCJSON(status)
	case "settings":
		if len(args) != 2 || (args[1] != "dongle" && args[1] != "headset" && args[1] != "controller") {
			return errors.New("usage: jabridge ipc settings dongle|headset|controller")
		}
		var settings []ipc.SettingInfo
		if err := ipcCall(client, "settings.list", map[string]string{"device": args[1]}, &settings); err != nil {
			return err
		}
		return printIPCJSON(settings)
	case "set":
		if len(args) != 4 || (args[1] != "dongle" && args[1] != "headset" && args[1] != "controller") {
			return errors.New("usage: jabridge ipc set dongle|headset|controller SETTING VALUE")
		}
		var setting ipc.SettingInfo
		params := map[string]string{"device": args[1], "key": args[2], "value": args[3]}
		if err := ipcCall(client, "settings.set", params, &setting); err != nil {
			return err
		}
		return printIPCJSON(setting)
	case "select":
		if len(args) != 2 {
			return errors.New("usage: jabridge ipc select DEVICE_ID")
		}
		id, parseErr := strconv.ParseUint(args[1], 10, 16)
		if parseErr != nil {
			return fmt.Errorf("device ID must be a number: %w", parseErr)
		}
		var result map[string]bool
		if err := ipcCall(client, "device.select", map[string]uint16{"id": uint16(id)}, &result); err != nil {
			return err
		}
		fmt.Println("Device selected.")
		return nil
	case "bt":
		return runIPCBT(client, args[1:])
	case "watch":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc watch")
		}
		return watchIPC(client)
	default:
		return fmt.Errorf("unknown IPC command %q; run jabridge ipc --help", args[0])
	}
}

// runIPCBT exposes the dongle pairing search that the service already serves
// over IPC. A scan is started with "search", read with "status" (which returns
// the session token and the discovered indices), cancelled with "stop", and a
// chosen result is connected with "connect INDEX SESSION".
func runIPCBT(client *ipc.Client, args []string) error {
	return runIPCBTTo(client, args, os.Stdout)
}

func runIPCBTTo(client *ipc.Client, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: jabridge ipc bt search|status|stop|connect INDEX SESSION")
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		printIPCBTUsage(out)
		return nil
	}
	switch args[0] {
	case "search":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc bt search")
		}
		var result map[string]bool
		if err := ipcCall(client, "bt.search", nil, &result); err != nil {
			return err
		}
		return printIPCJSONTo(out, result)
	case "status":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc bt status")
		}
		var state ipc.SearchState
		if err := ipcCall(client, "bt.search.status", nil, &state); err != nil {
			return err
		}
		return printIPCJSONTo(out, state)
	case "stop":
		if len(args) != 1 {
			return errors.New("usage: jabridge ipc bt stop")
		}
		var result map[string]bool
		if err := ipcCall(client, "bt.search.stop", nil, &result); err != nil {
			return err
		}
		return printIPCJSONTo(out, result)
	case "connect":
		if len(args) != 3 {
			return errors.New("usage: jabridge ipc bt connect INDEX SESSION")
		}
		index, parseErr := strconv.ParseUint(args[1], 10, 8)
		if parseErr != nil || index >= 64 {
			return errors.New("search index must be a number from 0 to 63")
		}
		session := args[2]
		if len(session) != 32 {
			return errors.New("SESSION must be the 32-character token from: jabridge ipc bt status")
		}
		var result map[string]bool
		params := map[string]any{"index": int(index), "session": session}
		if err := ipcCall(client, "bt.search.connect", params, &result); err != nil {
			return err
		}
		return printIPCJSONTo(out, result)
	default:
		return fmt.Errorf("unknown bt command %q; run jabridge ipc bt --help", args[0])
	}
}

func ipcSocketPath() string {
	if path := os.Getenv("JABRIDGE_SOCKET"); path != "" {
		return path
	}
	return daemon.DefaultConfig().SocketPath
}

func ipcMethodTimeout(method string) time.Duration {
	switch method {
	case "settings.set", "settings.list", "device.reset.bound":
		return 90 * time.Second
	// Connecting can include a prior disconnect and the pairing handshake, so it
	// needs the same allowance as the interactive flow.
	case "bt.search.connect", "bt.connect", "bt.disconnect", "bt.forget":
		return 45 * time.Second
	// Search start, stop, and device selection serialize on mutationMu and match
	// the TUI's 15 second command budget.
	case "bt.search", "bt.search.stop", "device.select":
		return 15 * time.Second
	case "device.busylight":
		return 10 * time.Second
	default:
		return 5 * time.Second
	}
}

func ipcCall(client *ipc.Client, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(context.Background(), ipcMethodTimeout(method))
	defer cancel()
	return client.Call(ctx, method, params, result)
}

func printIPCJSON(value any) error {
	return printIPCJSONTo(os.Stdout, value)
}

func printIPCJSONTo(out io.Writer, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(encoded))
	return err
}

func watchIPC(client *ipc.Client) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	subscribeContext, stopSubscribe := context.WithTimeout(ctx, 5*time.Second)
	err := client.Subscribe(subscribeContext)
	stopSubscribe()
	if err != nil {
		return err
	}
	fmt.Println("Watching device events. Press Ctrl+C to stop.")
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-client.Done():
			return errors.New("service connection closed")
		case notification := <-client.Notifications():
			if err := printIPCJSON(notification); err != nil {
				return err
			}
		case <-keepalive.C:
			pingContext, stop := context.WithTimeout(ctx, 3*time.Second)
			err := client.Ping(pingContext)
			stop()
			if err != nil {
				return fmt.Errorf("service keepalive failed: %w", err)
			}
		}
	}
}

func printIPCUsage() {
	fmt.Println(`Usage:
  jabridge ipc ping
  jabridge ipc buttons
  jabridge ipc capabilities
  jabridge ipc devices
  jabridge ipc sound
  jabridge ipc battery
  jabridge ipc busylight [auto|on|off]
  jabridge ipc settings dongle|headset|controller
  jabridge ipc set dongle|headset|controller SETTING VALUE
  jabridge ipc select DEVICE_ID
  jabridge ipc bt search
  jabridge ipc bt status
  jabridge ipc bt stop
  jabridge ipc bt connect INDEX SESSION
  jabridge ipc watch

Start the service with ` + "`jabridge service start`" + ` first. Commands use the private
per user Unix socket. ` + "`set`" + `, ` + "`busylight auto|on|off`" + `, ` + "`select`" + `, and
` + "`bt search|stop|connect`" + ` change service or hardware state; ` + "`ping`" + `, ` + "`buttons`" + `,
` + "`capabilities`" + `, ` + "`devices`" + `, ` + "`sound`" + `, ` + "`battery`" + `, ` + "`busylight`" + `, ` + "`settings`" + `,
` + "`bt status`" + `, and ` + "`watch`" + ` are read only.

` + "`bt search`" + ` starts a 20 second scan for a headset in pairing mode. Read the
discovered indices and session token with ` + "`bt status`" + `, cancel a running scan
with ` + "`bt stop`" + `, or pair the chosen result with ` + "`bt connect INDEX SESSION`" + `.`)
}

func printIPCBTUsage(out io.Writer) {
	_, _ = fmt.Fprintln(out, `Usage:
  jabridge ipc bt search
  jabridge ipc bt status
  jabridge ipc bt stop
  jabridge ipc bt connect INDEX SESSION

Start a 20 second scan for a headset in pairing mode with `+"`bt search`"+`, read
the discovered indices and session token with `+"`bt status`"+`, cancel a running
scan with `+"`bt stop`"+`, or pair the chosen result with `+"`bt connect INDEX SESSION`"+`.`)
}
