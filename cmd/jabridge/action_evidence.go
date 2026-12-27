package main

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/Watchdog0x/jabridge/internal/history"
)

func deviceActionEvidenceName(event history.Event) (string, bool) {
	switch event.Component {
	case "device":
		switch event.Action {
		case "pairing-search", "pairing-pair", "pairing-connect", "pairing-disconnect", "pairing-forget", "reset":
			return event.Action, true
		}
	case "firmware":
		switch event.Action {
		case "firmware-install", "language-install":
			return event.Action, true
		case "run":
			return "firmware-install", true
		}
	}
	return "", false
}

func deviceActionOutcome(action string, event history.Event) string {
	switch event.Phase {
	case "ok":
		return "PASS"
	case "error":
		code := event.Error
		if code == "" {
			code = "failed"
		}
		return "FAIL (" + code + ")"
	case "cancelled":
		return "FAIL (cancelled)"
	case "panic":
		return "FAIL (panic)"
	case "observed":
		if action == "reset" {
			if event.ResetOutcome == "restart-verified" && event.Error == "" {
				return "PASS"
			}
			if event.Error != "" {
				return "FAIL (" + event.Error + ")"
			}
			if event.ResetOutcome != "" {
				return "FAIL (" + event.ResetOutcome + ")"
			}
			return "OBSERVED"
		}
		if event.Error != "" {
			return "FAIL (" + event.Error + ")"
		}
		return "PASS"
	default:
		return "INCOMPLETE"
	}
}

func writeDeviceActionEvidenceSummary(out *bytes.Buffer, events []history.Event) {
	type actionRecord struct {
		at           time.Time
		pid          uint16
		action       string
		status       string
		durationMS   int64
		resetOutcome string
	}
	var order []string
	records := map[string]*actionRecord{}
	for index, raw := range events {
		event := history.Sanitize(raw)
		action, ok := deviceActionEvidenceName(event)
		if !ok {
			continue
		}
		key := fmt.Sprintf("single/%d", index)
		if event.Operation != 0 {
			key = fmt.Sprintf("%s/%s/%d", event.Session, action, event.Operation)
		}
		rec := records[key]
		if rec == nil {
			rec = &actionRecord{at: raw.Time, pid: event.USBProduct, action: action, status: "INCOMPLETE"}
			records[key] = rec
			order = append(order, key)
		}
		if rec.pid != 0 && event.USBProduct != 0 && rec.pid != event.USBProduct {
			continue
		}
		if rec.pid == 0 && event.USBProduct != 0 {
			rec.pid = event.USBProduct
		}
		if !raw.Time.IsZero() && (rec.at.IsZero() || event.Phase != "start") {
			rec.at = raw.Time
		}
		if event.Phase != "start" {
			rec.status = deviceActionOutcome(action, event)
		}
		if event.DurationMS > 0 {
			rec.durationMS = event.DurationMS
		}
		if event.ResetOutcome != "" {
			rec.resetOutcome = event.ResetOutcome
		}
	}
	fmt.Fprintln(out, "\nRecorded device action evidence (latest 16 retained operations):")
	if len(order) == 0 {
		fmt.Fprintln(out, "No device action evidence recorded yet.")
	}
	for _, key := range order[max(0, len(order)-16):] {
		rec := records[key]
		usbLabel := "USB unknown"
		if rec.pid != 0 {
			usbLabel = fmt.Sprintf("USB 0b0e:%04x", rec.pid)
		}
		var details []string
		if rec.resetOutcome != "" {
			details = append(details, "reset="+rec.resetOutcome)
		}
		if rec.durationMS > 0 {
			details = append(details, fmt.Sprintf("duration=%dms", rec.durationMS))
		}
		suffix := ""
		if len(details) > 0 {
			suffix = " (" + strings.Join(details, "; ") + ")"
		}
		fmt.Fprintf(out, "%s %s %s: %s%s\n", rec.at.UTC().Format(time.RFC3339), usbLabel, rec.action, rec.status, suffix)
	}
	fmt.Fprintln(out, "These are historical device actions, not new tests or a promise about another unit with the same USB model ID.")
}
