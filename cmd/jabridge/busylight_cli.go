package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
)

type busylightCLIArgs struct {
	Mode string
	JSON bool
	Help bool
}

func parseBusylightArgs(args []string) (busylightCLIArgs, error) {
	var parsed busylightCLIArgs
	for _, arg := range args {
		switch arg {
		case "--help", "-h", "help":
			parsed.Help = true
			return parsed, nil
		case "--json":
			parsed.JSON = true
		case "status":
			if parsed.Mode != "" {
				return busylightCLIArgs{}, errors.New("usage: jabridge busylight [auto|on|off|status] [--json]")
			}
			parsed.Mode = "status"
		case "auto", "on", "off":
			if parsed.Mode != "" {
				return busylightCLIArgs{}, errors.New("usage: jabridge busylight [auto|on|off|status] [--json]")
			}
			parsed.Mode = arg
		default:
			return busylightCLIArgs{}, fmt.Errorf("unknown busylight option %q (use auto, on, off, or status)", arg)
		}
	}
	return parsed, nil
}

func printBusylightUsage(out io.Writer) {
	_, _ = fmt.Fprintln(out, `Usage:
  jabridge busylight              show busylight mode and live call state
  jabridge busylight auto         follow active voice and video calls
  jabridge busylight on           keep the headset busylight on
  jabridge busylight off          keep the headset busylight off
  jabridge busylight --json       print status as JSON

The background service manages automatic call detection and busylight control.`)
}

func runBusylight(args []string) error {
	parsed, err := parseBusylightArgs(args)
	if err != nil {
		return err
	}
	if parsed.Help {
		printBusylightUsage(os.Stdout)
		return nil
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	dialCtx, stop := context.WithTimeout(ctx, 3*time.Second)
	client, err := ipc.Dial(dialCtx, ipcSocketPath())
	stop()
	if err != nil {
		return errors.New("service is not ready; run jabridge service start")
	}
	defer func() { _ = client.Close() }()
	return runBusylightWithClient(ctx, client, parsed, os.Stdout)
}

func runBusylightWithClient(ctx context.Context, client *ipc.Client, args busylightCLIArgs, out io.Writer) error {
	var params any
	if args.Mode == "auto" || args.Mode == "on" || args.Mode == "off" {
		params = map[string]string{"mode": args.Mode}
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var status ipc.BusylightStatus
	if err := client.Call(callCtx, "device.busylight", params, &status); err != nil {
		return err
	}
	if args.JSON {
		encoded, err := json.MarshalIndent(status, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(encoded))
		return err
	}
	return writeBusylightStatus(out, status)
}

func writeBusylightStatus(out io.Writer, status ipc.BusylightStatus) error {
	mode := strings.TrimSpace(status.Mode)
	if mode == "" {
		mode = "unknown"
	}
	light := "off"
	if status.Active || status.On {
		light = "on"
	}
	call := "none"
	if status.InCall {
		if app := strings.TrimSpace(status.App); app != "" {
			call = fmt.Sprintf("active (%s)", app)
		} else {
			call = "active"
		}
	}
	if _, err := fmt.Fprintf(out, "Busylight mode: %s\nLight: %s\nCall: %s\n", mode, light, call); err != nil {
		return err
	}
	return nil
}
