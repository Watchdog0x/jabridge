package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
)

const (
	// Verified from libjabra.dylib SetDateTime/GetDateTime and Jabra properties.json dateTime:
	// GNP class 0x12 (status), op 0x0b, 7-byte payload
	// [seconds, minutes, hours, dayOfWeek(1=Mon..7=Sun), dayOfMonth, month, year-2000].
	gnpOpDateTime         byte = 0x0b
	clockReadbackMaxDrift      = 5 * time.Second
)

// Probe display controller address 3 first (matching libjabra default
// <setdatetimeaddress>=3 on Engage 75), falling back to base address 1.
var clockProbeAddresses = []byte{3, 1}

var (
	clockNow         = time.Now
	openClockHidraw  = openDeviceHidrawResult
	lookupClockModel = lookupDeviceModel
)

// Engage 75 / Engage 75 SE runtime base USB PIDs.
var engage75ClockBasePIDs = map[uint16]bool{
	0x1110: true,
	0x1112: true,
	0x1113: true,
	0x111d: true,
	0x111e: true,
	0x111f: true,
	0x1120: true,
	0x1140: true,
	0x1141: true,
	0x1142: true,
	0x114a: true,
	0x114b: true,
	0x114c: true,
	0x114d: true,
}

func isEngage75ClockBasePID(pid uint16) bool {
	return engage75ClockBasePIDs[pid]
}

func catalogHasClockProperty(capabilities *modelcatalog.Capabilities) bool {
	if capabilities == nil {
		return false
	}
	if _, ok := capabilities.Properties["timeFormat"]; ok {
		return true
	}
	if _, ok := capabilities.Properties["24HourFormat"]; ok {
		return true
	}
	return false
}

func clockCapableBase(device *jabra_DeviceInfo, capabilities *modelcatalog.Capabilities) bool {
	if device == nil || device.isDongle || device.deviceConnection != deviceConnectionType_USB {
		return false
	}
	if device.vendorID != 0 && device.vendorID != jabraVendorID {
		return false
	}
	if isEngage75ClockBasePID(device.productID) {
		return true
	}
	return catalogHasClockProperty(capabilities)
}

func clockCapableBaseForDevice(device *jabra_DeviceInfo) bool {
	if device == nil || device.isDongle || device.deviceConnection != deviceConnectionType_USB {
		return false
	}
	if device.vendorID != 0 && device.vendorID != jabraVendorID {
		return false
	}
	if isEngage75ClockBasePID(device.productID) {
		return true
	}
	capabilities, err := lookupClockModel(device)
	return err == nil && catalogHasClockProperty(capabilities)
}

type gnpDateTime struct {
	Seconds    int // 0..59
	Minutes    int // 0..59
	Hours      int // 0..23
	DayOfWeek  int // 1=Monday .. 7=Sunday
	DayOfMonth int // 1..31
	Month      int // 1..12
	Year       int // 2000..2099
}

func (d gnpDateTime) Format() string {
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", d.Year, d.Month, d.DayOfMonth, d.Hours, d.Minutes, d.Seconds)
}

func (d gnpDateTime) wallTime() time.Time {
	return time.Date(d.Year, time.Month(d.Month), d.DayOfMonth, d.Hours, d.Minutes, d.Seconds, 0, time.UTC)
}

func clockWallTime(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

func isLeapYear(year int) bool {
	return (year%4 == 0 && year%100 != 0) || year%400 == 0
}

func daysInMonth(year, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if isLeapYear(year) {
			return 29
		}
		return 28
	default:
		return 0
	}
}

func gnpDayOfWeek(t time.Time) int {
	if t.Weekday() == time.Sunday {
		return 7
	}
	return int(t.Weekday())
}

func gnpWeekdayName(dow int) string {
	switch dow {
	case 1:
		return "Monday"
	case 2:
		return "Tuesday"
	case 3:
		return "Wednesday"
	case 4:
		return "Thursday"
	case 5:
		return "Friday"
	case 6:
		return "Saturday"
	case 7:
		return "Sunday"
	default:
		return "Unknown"
	}
}

func encodeGNPDateTime(t time.Time) ([]byte, error) {
	year := t.Year()
	if year < 2000 || year > 2099 {
		return nil, fmt.Errorf("invalid clock year %d: must be in 2000..2099", year)
	}
	sec := t.Second()
	min := t.Minute()
	hour := t.Hour()
	month := int(t.Month())
	day := t.Day()
	dow := gnpDayOfWeek(t)
	if sec < 0 || sec > 59 || min < 0 || min > 59 || hour < 0 || hour > 23 {
		return nil, fmt.Errorf("invalid clock time %02d:%02d:%02d", hour, min, sec)
	}
	if month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) {
		return nil, fmt.Errorf("invalid clock date %04d-%02d-%02d", year, month, day)
	}
	if dow < 1 || dow > 7 {
		return nil, fmt.Errorf("invalid clock day of week %d", dow)
	}
	return []byte{
		byte(sec),
		byte(min),
		byte(hour),
		byte(dow),
		byte(day),
		byte(month),
		byte(year - 2000),
	}, nil
}

func decodeGNPDateTime(payload []byte) (gnpDateTime, error) {
	if len(payload) != 7 {
		return gnpDateTime{}, fmt.Errorf("invalid clock payload length: got %d bytes, want 7", len(payload))
	}
	sec := int(payload[0])
	min := int(payload[1])
	hour := int(payload[2])
	dow := int(payload[3])
	day := int(payload[4])
	month := int(payload[5])
	yearOffset := int(payload[6])

	if sec < 0 || sec > 59 {
		return gnpDateTime{}, fmt.Errorf("invalid clock seconds: %d", sec)
	}
	if min < 0 || min > 59 {
		return gnpDateTime{}, fmt.Errorf("invalid clock minutes: %d", min)
	}
	if hour < 0 || hour > 23 {
		return gnpDateTime{}, fmt.Errorf("invalid clock hours: %d", hour)
	}
	if dow < 1 || dow > 7 {
		return gnpDateTime{}, fmt.Errorf("invalid clock day of week: %d", dow)
	}
	if month < 1 || month > 12 {
		return gnpDateTime{}, fmt.Errorf("invalid clock month: %d", month)
	}
	if yearOffset < 0 || yearOffset > 99 {
		return gnpDateTime{}, fmt.Errorf("invalid clock year offset: %d", yearOffset)
	}
	year := 2000 + yearOffset
	maxDay := daysInMonth(year, month)
	if day < 1 || day > maxDay {
		return gnpDateTime{}, fmt.Errorf("invalid clock day of month: %d for %04d-%02d", day, year, month)
	}
	return gnpDateTime{
		Seconds:    sec,
		Minutes:    min,
		Hours:      hour,
		DayOfWeek:  dow,
		DayOfMonth: day,
		Month:      month,
		Year:       year,
	}, nil
}

func verifyClockReadback(target time.Time, after gnpDateTime) (int64, error) {
	targetWall := clockWallTime(target)
	afterWall := after.wallTime()
	diff := afterWall.Sub(targetWall)
	absDiff := diff
	if absDiff < 0 {
		absDiff = -absDiff
	}
	deltaSeconds := int64(diff / time.Second)
	if absDiff > clockReadbackMaxDrift {
		return deltaSeconds, fmt.Errorf(
			"clock readback mismatch: wrote %s, read back %s (delta %ds exceeds %ds)",
			targetWall.Format("2006-01-02 15:04:05"),
			after.Format(),
			deltaSeconds,
			int64(clockReadbackMaxDrift/time.Second),
		)
	}
	expectedDOW := gnpDayOfWeek(afterWall)
	if after.DayOfWeek != expectedDOW {
		return deltaSeconds, fmt.Errorf(
			"clock readback mismatch: weekday %d does not match date %s (expected %d)",
			after.DayOfWeek,
			after.Format(),
			expectedDOW,
		)
	}
	return deltaSeconds, nil
}

func readBaseClockOnAddr(h *hidrawConn, addr byte) (gnpDateTime, error) {
	payload, err := gnpQueryPayloadWithDataTimeout(h, addr, nextSeq(), gnpClassStatus, gnpOpDateTime, nil, gnpQueryTimeout(addr))
	if err != nil {
		return gnpDateTime{}, err
	}
	return decodeGNPDateTime(payload)
}

func readBaseClockOnConn(h *hidrawConn) (gnpDateTime, byte, error) {
	var decodeErr error
	var lastErr error
	for _, addr := range clockProbeAddresses {
		dt, err := readBaseClockOnAddr(h, addr)
		if err == nil {
			return dt, addr, nil
		}
		if decodeErr == nil && strings.Contains(strings.ToLower(err.Error()), "invalid clock") {
			decodeErr = err
		}
		lastErr = err
	}
	if decodeErr != nil {
		return gnpDateTime{}, 0, decodeErr
	}
	if lastErr != nil {
		return gnpDateTime{}, 0, lastErr
	}
	return gnpDateTime{}, 0, errors.New("no base clock address replied")
}

func clockDeviceName(device *jabra_DeviceInfo) string {
	if device != nil && device.deviceName != "" {
		return device.deviceName
	}
	return "Jabra base station"
}

func clockInfoFromGNP(device *jabra_DeviceInfo, addr byte, dt gnpDateTime) ipc.ClockInfo {
	return ipc.ClockInfo{
		DeviceID:  device.deviceID,
		Device:    clockDeviceName(device),
		PID:       device.productID,
		Address:   addr,
		Time:      dt.Format(),
		DayOfWeek: dt.DayOfWeek,
		Weekday:   gnpWeekdayName(dt.DayOfWeek),
	}
}

func readBaseClock(device *jabra_DeviceInfo) (ipc.ClockInfo, error) {
	if !clockCapableBaseForDevice(device) {
		return ipc.ClockInfo{}, errors.New("device does not support base station clock synchronization")
	}
	return readBaseClockVerified(device)
}

func readBaseClockVerified(device *jabra_DeviceInfo) (ipc.ClockInfo, error) {
	h, err := openClockHidraw(device)
	if err != nil {
		return ipc.ClockInfo{}, err
	}
	defer h.close()
	dt, addr, err := readBaseClockOnConn(h)
	if err != nil {
		return ipc.ClockInfo{}, err
	}
	return clockInfoFromGNP(device, addr, dt), nil
}

func syncBaseClock(device *jabra_DeviceInfo) (ipc.ClockSyncResult, error) {
	if !clockCapableBaseForDevice(device) {
		return ipc.ClockSyncResult{}, errors.New("device does not support base station clock synchronization")
	}
	if err := currentSettingDevice(device); err != nil {
		return ipc.ClockSyncResult{}, err
	}
	h, err := openClockHidraw(device)
	if err != nil {
		return ipc.ClockSyncResult{}, err
	}
	defer h.close()

	// Read before write: verify the exact GNP address replies with a valid
	// 7-byte clock payload before sending any write command.
	beforeDT, verifiedAddr, err := readBaseClockOnConn(h)
	if err != nil {
		return ipc.ClockSyncResult{}, fmt.Errorf("cannot verify base clock before writing: %w", err)
	}
	if err := currentSettingDevice(device); err != nil {
		return ipc.ClockSyncResult{}, err
	}

	target := clockNow()
	payload, err := encodeGNPDateTime(target)
	if err != nil {
		return ipc.ClockSyncResult{}, err
	}

	op := startSettingWriteEvidence(device, "clock")
	writeErr := gnpCommand(h, verifiedAddr, nextSeq(), gnpClassStatus, gnpOpDateTime, payload)
	recordSettingEvidence(device, "clock", op, "setting-ack", writeErr)
	if writeErr != nil {
		return ipc.ClockSyncResult{}, fmt.Errorf("sync base clock at address %d: %w", verifiedAddr, writeErr)
	}

	afterDT, readErr := readBaseClockOnAddr(h, verifiedAddr)
	if readErr != nil {
		recordSettingEvidence(device, "clock", op, "setting-readback", readErr)
		return ipc.ClockSyncResult{}, fmt.Errorf("read back base clock at address %d after write: %w", verifiedAddr, readErr)
	}
	deltaSeconds, verifyErr := verifyClockReadback(target, afterDT)
	if verifyErr != nil {
		recordSettingEvidence(device, "clock", op, "setting-readback", verifyErr)
		return ipc.ClockSyncResult{}, verifyErr
	}
	recordSettingEvidence(device, "clock", op, "setting-readback", nil)

	return ipc.ClockSyncResult{
		DeviceID:     device.deviceID,
		Device:       clockDeviceName(device),
		PID:          device.productID,
		Address:      verifiedAddr,
		Before:       clockInfoFromGNP(device, verifiedAddr, beforeDT),
		Target:       clockWallTime(target).Format("2006-01-02 15:04:05"),
		After:        clockInfoFromGNP(device, verifiedAddr, afterDT),
		DeltaSeconds: deltaSeconds,
		Verified:     true,
	}, nil
}

func resolveClockDevice(id *uint16) (*jabra_DeviceInfo, error) {
	if id != nil {
		device := deviceForID(*id)
		if device == nil {
			return nil, fmt.Errorf("device %d is not connected", *id)
		}
		if !clockCapableBaseForDevice(device) {
			return nil, fmt.Errorf("%s (0b0e:%04x) does not support base station clock synchronization", clockDeviceName(device), device.productID)
		}
		return device, nil
	}

	if selected, ok := selectedHeadsetSnapshot(); ok {
		if clockCapableBaseForDevice(selected) {
			return selected, nil
		}
		if selected.deviceConnection == deviceConnectionType_BT {
			if parent := deviceForID(selected.parentDeviceID); clockCapableBaseForDevice(parent) {
				return parent, nil
			}
		}
	}

	snapshots := deviceSnapshots()
	ids := make([]int, 0, len(snapshots))
	for devID := range snapshots {
		ids = append(ids, devID)
	}
	sort.Ints(ids)
	var candidates []*jabra_DeviceInfo
	for _, devID := range ids {
		device := snapshots[devID]
		if clockCapableBaseForDevice(device) {
			candidates = append(candidates, device)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	if len(candidates) > 1 {
		return nil, errors.New("multiple clock-capable base stations are connected; select one first or specify a device ID")
	}
	return nil, errors.New("no supported Jabra base station with clock synchronization found")
}

func (j *jabraAPIBridge) GetDeviceClock(id *uint16) (ipc.ClockInfo, error) {
	device, err := resolveClockDevice(id)
	if err != nil {
		return ipc.ClockInfo{}, err
	}
	return readBaseClock(device)
}

func (j *jabraAPIBridge) SyncDeviceClock(id *uint16) (ipc.ClockSyncResult, error) {
	device, err := resolveClockDevice(id)
	if err != nil {
		return ipc.ClockSyncResult{}, err
	}
	return syncBaseClock(device)
}

func diagnoseClockEligible(device *jabra_DeviceInfo, capabilities *modelcatalog.Capabilities) bool {
	if device == nil || device.isDongle || device.deviceConnection != deviceConnectionType_USB {
		return false
	}
	if device.vendorID != 0 && device.vendorID != jabraVendorID {
		return false
	}
	if capabilities != nil {
		return catalogHasClockProperty(capabilities)
	}
	return isEngage75ClockBasePID(device.productID)
}

func diagnoseBaseClock(device *jabra_DeviceInfo, capabilities *modelcatalog.Capabilities, ready bool) (ipc.DiagnosticCheck, bool) {
	if !diagnoseClockEligible(device, capabilities) {
		return ipc.DiagnosticCheck{}, false
	}
	if !ready {
		return ipc.DiagnosticCheck{
			Feature: "base clock",
			State:   "BLOCKED",
			Detail:  "Management transport unavailable; clock was not probed.",
		}, true
	}
	info, err := readBaseClockVerified(device)
	if err == nil {
		return ipc.DiagnosticCheck{
			Feature: "base clock",
			State:   "PASS",
			Detail:  fmt.Sprintf("%s (%s; address %d; read-only)", info.Time, info.Weekday, info.Address),
		}, true
	}
	detail := protocolDiagnosticError(err)
	state := "UNAVAILABLE"
	if detail == "response format/value rejected by native decoder" {
		state = "FAIL"
	}
	return ipc.DiagnosticCheck{
		Feature: "base clock",
		State:   state,
		Detail:  detail + "; clock sync requires a readable clock reply",
	}, true
}

type clockCommand struct {
	Sync bool
	JSON bool
	Help bool
}

func parseClockArgs(args []string) (clockCommand, error) {
	var cmd clockCommand
	for _, arg := range args {
		switch arg {
		case "--help", "-h", "help":
			cmd.Help = true
			return cmd, nil
		case "sync":
			if cmd.Sync {
				return clockCommand{}, errors.New("usage: jabridge clock [sync] [--json]")
			}
			cmd.Sync = true
		case "--json":
			if cmd.JSON {
				return clockCommand{}, errors.New("usage: jabridge clock [sync] [--json]")
			}
			cmd.JSON = true
		default:
			return clockCommand{}, errors.New("usage: jabridge clock [sync] [--json]")
		}
	}
	return cmd, nil
}

func writeClockUsage(out io.Writer) {
	_, _ = fmt.Fprintln(out, `Usage:
  jabridge clock [--json]       read the base station's internal clock
  jabridge clock sync [--json]  set the base station clock to local computer time

Supports Jabra base stations with a real-time clock (such as Engage 75 / 75 SE).
Reads verify the GNP address before any write, and sync reads back the clock to
confirm the update. Automatic sync on device attach stays off.`)
}

func printClockUsage() {
	writeClockUsage(os.Stdout)
}

func writeClockJSON(out io.Writer, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(encoded))
	return err
}

func writeClockInfo(out io.Writer, info ipc.ClockInfo, asJSON bool) error {
	if asJSON {
		return writeClockJSON(out, info)
	}
	_, err := fmt.Fprintf(out, "%s (0b0e:%04x, address %d)\n  Base clock: %s (%s)\n", info.Device, info.PID, info.Address, info.Time, info.Weekday)
	return err
}

func writeClockSyncResult(out io.Writer, result ipc.ClockSyncResult, asJSON bool) error {
	if asJSON {
		return writeClockJSON(out, result)
	}
	_, err := fmt.Fprintf(
		out,
		"%s (0b0e:%04x, address %d)\n  Before: %s (%s)\n  Target: %s (local)\n  After:  %s (%s, verified read-back, delta %ds)\n",
		result.Device,
		result.PID,
		result.Address,
		result.Before.Time,
		result.Before.Weekday,
		result.Target,
		result.After.Time,
		result.After.Weekday,
		result.DeltaSeconds,
	)
	return err
}

func wrapServiceClockError(err error) error {
	var remote *ipc.RemoteError
	if errors.As(err, &remote) && remote.Code == ipc.ErrCodeMethodNF {
		return errors.New("the running Jabridge service does not support clock commands; restart it with 'jabridge service restart'")
	}
	return err
}

func runServiceClockCLI(client *ipc.Client, ctx context.Context, args []string, out io.Writer) error {
	cmd, err := parseClockArgs(args)
	if err != nil {
		return err
	}
	if cmd.Help {
		writeClockUsage(out)
		return nil
	}
	if !cmd.Sync {
		var info ipc.ClockInfo
		if err := client.Call(ctx, "device.clock", nil, &info); err != nil {
			return wrapServiceClockError(err)
		}
		return writeClockInfo(out, info, cmd.JSON)
	}
	var result ipc.ClockSyncResult
	if err := client.Call(ctx, "device.sync_clock", nil, &result); err != nil {
		return wrapServiceClockError(err)
	}
	return writeClockSyncResult(out, result, cmd.JSON)
}

func clockDisplayValue(timestamp string) string {
	trimmed := strings.TrimSpace(timestamp)
	if len(trimmed) == len("2006-01-02 15:04:05") && trimmed[10] == ' ' && trimmed[13] == ':' && trimmed[16] == ':' {
		return trimmed[:16]
	}
	return trimmed
}

func clockSettingRow(info ipc.ClockInfo, remote bool) deviceSettingValue {
	return deviceSettingValue{
		Clock: &clockSettingValue{
			DeviceID: info.DeviceID,
			Address:  info.Address,
			Time:     info.Time,
			Weekday:  info.Weekday,
			Remote:   remote,
		},
	}
}

func clockTargetDeviceForDirectTUI(device *jabra_DeviceInfo) *jabra_DeviceInfo {
	if device == nil {
		return nil
	}
	if clockCapableBaseForDevice(device) {
		return device
	}
	if device.deviceConnection == deviceConnectionType_BT {
		if parent := deviceForID(device.parentDeviceID); clockCapableBaseForDevice(parent) {
			return parent
		}
	}
	return nil
}

func runClock(args []string) error {
	cmd, err := parseClockArgs(args)
	if err != nil {
		return err
	}
	if cmd.Help {
		printClockUsage()
		return nil
	}
	scanAndAttachDevices()
	refreshDongleChildDevice()
	api := &jabraAPIBridge{}
	if !cmd.Sync {
		info, err := api.GetDeviceClock(nil)
		if err != nil {
			return err
		}
		return writeClockInfo(os.Stdout, info, cmd.JSON)
	}
	result, err := api.SyncDeviceClock(nil)
	if err != nil {
		return err
	}
	return writeClockSyncResult(os.Stdout, result, cmd.JSON)
}
