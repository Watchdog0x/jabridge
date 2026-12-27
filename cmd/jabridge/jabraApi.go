// jabraApi — pure-Go Jabra device API (no cgo, no libjabra.so).
//
// Replaces the original CGo-based jabraApi.go with native Go
// implementations using:
//   - /sys/bus/usb/devices       for USB device enumeration
//   - /dev/hidrawN               for GNP protocol queries/commands
//   - /sys/class/power_supply    for battery status
//   - HTTP to sdkbackend.jabra.com for firmware metadata
//
// All types and function signatures are preserved so tui.go and
// jabraCodes.go compile unchanged.

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Watchdog0x/jabridge/daemon"
	firmwaretool "github.com/Watchdog0x/jabridge/internal/firmware"
	"github.com/Watchdog0x/jabridge/internal/headsetvolume"
	"github.com/Watchdog0x/jabridge/internal/history"
	"golang.org/x/sys/unix"
)

// ── Types (unchanged from original) ──────────────────────────────────

type jabra_DeviceInfo struct {
	volumeAttachment *headsetvolume.Attachment
	deviceID         uint16
	instance         string
	productID        uint16
	vendorID         uint16
	deviceName       string
	usbDevicePath    string
	usbGeneration    string // Kernel attachment for this instance; never refreshed in place.
	isDongle         bool
	searchConnect    bool // Effective daemon permission; display only, never authorization.
	boundReset       bool // UI hint only; the server checks the current target again.
	serialNumber     string
	variantType      string
	firmwareVersion  string
	firmwareIdentity string
	deviceConnection deviceConnectionType
	parentDeviceID   uint16
	featureFlags     *featureFlags
	batteryStatus    *batteryStatus
	pairingList      *pairingList
	// pure-Go additions
	hidrawPath          string // /dev/hidrawN for GNP
	powerSupply         string // /sys/class/power_supply/... path
	gnpDestination      byte
	gnpDestinationKnown bool
	metadataProbeAt     time.Time
	childIdentityAt     time.Time
	controlDiagnostic   string
	controlParts        []controlPart
	controlTopology     string
	partsCheckedAt      time.Time
}

type batteryComponent int

const (
	batteryHeadband batteryComponent = 1
	batteryCombined batteryComponent = 2
	batteryRight    batteryComponent = 3
	batteryLeft     batteryComponent = 4
	batteryCradle   batteryComponent = 5
)

type batteryComponentStatus struct {
	label          string
	levelInPercent uint8
	charging       bool
	component      batteryComponent
}

type batteryStatus struct {
	levelInPercent uint8
	charging       bool
	batteryLow     bool
	component      batteryComponent
	components     []batteryComponentStatus
}

type deviceListType int

const (
	searchResult deviceListType = iota
	pairedDevices
	searchComplete
)

type pairedDevice struct {
	deviceName    string
	deviceBTAddr  [6]byte
	isConnected   bool
	databaseIndex uint16
	bluetoothType byte
}

type pairingList struct {
	count         uint16
	listType      deviceListType
	pairedDevices []pairedDevice
}

type featureFlags struct {
	busyLight       bool
	factoryReset    bool
	pairingList     bool
	remoteMMI       bool
	musicEqualizer  bool
	onHeadDetection bool
}

type devices map[int]*jabra_DeviceInfo
type deviceConnectionType int

const (
	deviceConnectionType_USB deviceConnectionType = iota
	deviceConnectionType_BT
)

type menuItem struct {
	id    int
	label string
}

var (
	deviceStateMu     sync.RWMutex
	deviceManager     devices
	selectedHeadset   = -1
	selectedDongle    = -1
	dongleChildMisses int

	startMenu             = []menuItem{}
	dongleSettingsLines   = []menuItem{}
	dongleSettingsValues  = []deviceSettingValue{}
	headsetSettingsLines  = []menuItem{}
	headsetSettingsValues = []deviceSettingValue{}

	searchDeviceList *pairingList = &pairingList{
		count:         0,
		listType:      searchResult,
		pairedDevices: make([]pairedDevice, 0),
	}

	firstScanComplete atomic.Bool
)

func cloneDeviceInfo(device *jabra_DeviceInfo) *jabra_DeviceInfo {
	if device == nil {
		return nil
	}
	clone := *device
	clone.controlParts = append([]controlPart(nil), device.controlParts...)
	if device.featureFlags != nil {
		features := *device.featureFlags
		clone.featureFlags = &features
	}
	if device.batteryStatus != nil {
		battery := *device.batteryStatus
		battery.components = append([]batteryComponentStatus(nil), device.batteryStatus.components...)
		clone.batteryStatus = &battery
	}
	if device.pairingList != nil {
		pairings := *device.pairingList
		pairings.pairedDevices = append([]pairedDevice(nil), device.pairingList.pairedDevices...)
		clone.pairingList = &pairings
	}
	return &clone
}

func deviceSnapshots() devices {
	deviceStateMu.RLock()
	defer deviceStateMu.RUnlock()
	snapshot := make(devices, len(deviceManager))
	for id, device := range deviceManager {
		snapshot[id] = cloneDeviceInfo(device)
	}
	return snapshot
}

func deviceAt(index int) (*jabra_DeviceInfo, bool) {
	deviceStateMu.RLock()
	defer deviceStateMu.RUnlock()
	device, exists := deviceManager[index]
	return cloneDeviceInfo(device), exists && device != nil
}

func selectedDongleSnapshot() (*jabra_DeviceInfo, bool) {
	deviceStateMu.RLock()
	defer deviceStateMu.RUnlock()
	device, exists := deviceManager[selectedDongle]
	return cloneDeviceInfo(device), exists && device != nil
}

func selectedHeadsetSnapshot() (*jabra_DeviceInfo, bool) {
	deviceStateMu.RLock()
	defer deviceStateMu.RUnlock()
	device, exists := deviceManager[selectedHeadset]
	return cloneDeviceInfo(device), exists && device != nil
}

func updateDeviceByID(deviceID uint16, update func(*jabra_DeviceInfo)) bool {
	deviceStateMu.Lock()
	defer deviceStateMu.Unlock()
	for _, device := range deviceManager {
		if device != nil && device.deviceID == deviceID {
			update(device)
			return true
		}
	}
	return false
}

// ── GNP protocol constants (from RE of jfwu + libjabra.so) ───────────

const (
	gnpReportID  byte = 0x05
	gnpReportLen int  = 63
	gnpSrcHost   byte = 0x08
	gnpSrcDongle byte = 0x01 // dongle responds to src=0x01 (from live probe)
	gnpFlagQuery byte = 0x40
	gnpFlagCmd   byte = 0x80

	gnpClassDevInfo        byte = 0x02 // device name, serial, fw version, etc.
	gnpClassLegacyStatus   byte = 0x04 // legacy feature and busylight operations
	gnpClassFirmwareUpdate byte = 0x0f
	gnpClassStatus         byte = 0x12 // current STATUS command group

	// GNP opcodes — class 0x02 (DeviceInfo)
	gnpOpDeviceName     byte = 0x00 // → len-prefixed UTF-8
	gnpOpSerialNumber   byte = 0x01 // → len-prefixed ASCII
	gnpOpDeviceInfo     byte = 0x02 // → proto(1B) + variant(2B BE)
	gnpOpFirmwareVer    byte = 0x03 // → len-prefixed ASCII
	gnpOpVersionEncoded byte = 0x0e // → 6 bytes (padding + major.minor.patch)

	// Status and legacy-status operations.
	gnpOpBattery           byte = 0x02 // STATUS__HS_BATTERY → [flags, level, ...]
	gnpOpBusyStatePresence byte = 0x08 // STATUS__BUSY_STATE → GET: [0|1]; SET: [busy, 0x01]
	gnpOpBusylight         byte = 0x22 // legacy class 0x04 GET: [0|1]; SET: [0x01=on, 0x00=off]
	gnpOpFeatureList       byte = 0x2d // → 12 bytes capability bitmap

	// Current Jabra Device Pairing SDK command surface, recovered from the
	// official managed package and kept separate from older device-specific
	// status classes.
	gnpClassPairingDevice byte = 0x0d
	gnpClassConfig        byte = 0x13
	gnpOpDisconnectAll    byte = 0x05
	gnpOpDeleteDBRecord   byte = 0x2a
	gnpOpSearchEnable     byte = 0x20
	gnpOpSearchDisable    byte = 0x21
	gnpOpBluetoothConnect byte = 0x24
	gnpOpDeviceStatus     byte = 0x26
	gnpOpGetDBRecord      byte = 0x28
	gnpOpGetDBName        byte = 0x32
	gnpOpBluetoothPair    byte = 0x30
	gnpOpAutoPairing      byte = 0x40
	gnpOpFactoryDefaultBT byte = 0x13
)

// ── Hidraw transport (minimal, for GNP queries) ──────────────────────

type hidrawConn struct {
	controlPort    string
	controlOwner   *controlPermit
	controlRelease func()
	control        *firmwaretool.ControlHidraw
	f              *os.File
	path           string
	reportSize     int
}

func openHidraw(path string) (*hidrawConn, error) {
	return openHidrawWithPermit(path, nil)
}

func openHidrawWithPermit(path string, permit *controlPermit) (*hidrawConn, error) {
	return openHidrawCoordinated(path, permit, controlUSBParent, func(path string) (*hidrawConn, error) {
		return openHidrawRaw(path, permit)
	})
}

// Only the OS open is replaceable in tests; identity and permit checks still run.
var openHidrawRaw = func(path string, _ *controlPermit) (*hidrawConn, error) {
	control, err := firmwaretool.OpenControlHidraw(path)
	if err != nil {
		return nil, err
	}
	return &hidrawConn{control: control, path: path, reportSize: control.Layout.OutputBytes}, nil
}

func (h *hidrawConn) close() {
	release := h.controlRelease
	h.controlRelease = nil
	if release != nil {
		defer release()
	}
	if h.control != nil {
		_ = h.control.Close()
		h.control = nil
		return
	}
	if h.f != nil {
		_ = h.f.Close()
		h.f = nil
	}
}

func (h *hidrawConn) write(report []byte) error {
	if h.control != nil {
		return h.control.Write(report)
	}
	if h.reportSize > 0 && len(report) != h.reportSize {
		if len(report) > h.reportSize {
			return fmt.Errorf("GNP report exceeds device output size")
		}
		padded := make([]byte, h.reportSize)
		copy(padded, report)
		report = padded
	}
	n, err := h.f.Write(report)
	if err != nil {
		return err
	}
	if n < len(report)-1 {
		return fmt.Errorf("hidraw short write: %d/%d", n, len(report))
	}
	return nil
}

func (h *hidrawConn) read(timeout time.Duration) ([]byte, error) {
	if h.control != nil {
		return h.control.Read(timeout)
	}
	fd := int(h.f.Fd())
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 256)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("hidraw read timeout")
		}
		milliseconds := int((remaining + time.Millisecond - 1) / time.Millisecond)
		pollFDs := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		ready, err := unix.Poll(pollFDs, milliseconds)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("hidraw poll: %w", err)
		}
		if ready == 0 {
			return nil, fmt.Errorf("hidraw read timeout")
		}
		if pollFDs[0].Revents&unix.POLLIN == 0 && pollFDs[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return nil, fmt.Errorf("hidraw poll failed: revents=0x%x", pollFDs[0].Revents)
		}
		n, err := unix.Read(fd, buf)
		if err == nil && n > 0 {
			if buf[0] != gnpReportID {
				continue // skip non-GNP reports
			}
			return append([]byte(nil), buf[:n]...), nil
		}
		if err == nil && n == 0 {
			return nil, fmt.Errorf("hidraw poll failed: revents=0x%x", pollFDs[0].Revents)
		}
		if err == unix.EAGAIN || err == unix.EWOULDBLOCK {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("hidraw read: %w", err)
		}
	}
}

func buildGNPReport(destination, seq, packetType, class, op byte, payload []byte) ([]byte, error) {
	packetLength := 6 + len(payload)
	if packetLength > 0x3f || packetLength+1 > gnpReportLen {
		return nil, fmt.Errorf("GNP payload too large: %d bytes", len(payload))
	}
	buf := make([]byte, gnpReportLen)
	buf[0] = gnpReportID
	buf[1] = destination
	buf[2] = 0x00
	buf[3] = seq
	buf[4] = packetType | byte(packetLength)
	buf[5] = class
	buf[6] = op
	copy(buf[7:], payload)
	return buf, nil
}

func gnpQueryWithPayload(h *hidrawConn, destination, seq, class, op byte, payload []byte) ([]byte, error) {
	return gnpQueryWithPayloadTimeout(h, destination, seq, class, op, payload, 5*time.Second)
}

func gnpQueryWithPayloadTimeout(h *hidrawConn, destination, seq, class, op byte, payload []byte, timeout time.Duration) ([]byte, error) {
	permit, err := controlExchangePermit(h)
	if err != nil {
		return nil, err
	}
	defer permit.release()
	gnpIOMu.Lock()
	defer gnpIOMu.Unlock()
	buf, err := buildGNPReport(destination, seq, gnpFlagQuery, class, op, payload)
	if err != nil {
		return nil, err
	}
	if err := h.write(buf); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := h.read(time.Until(deadline))
		if err != nil {
			return nil, err
		}
		// Strip report ID and ignore unrelated asynchronous events or replies
		// left in the shared endpoint queue.
		if len(resp) > 0 && resp[0] == gnpReportID {
			resp = resp[1:]
		}
		if matchesGNPQueryReply(resp, destination, seq, class, op) {
			return resp, nil
		}
	}
	return nil, fmt.Errorf("GNP query 0x%02x/0x%02x timed out", class, op)
}

func matchesGNPQueryReply(resp []byte, source, seq, class, op byte) bool {
	if len(resp) < 5 || resp[0] != 0 || resp[1] != source || resp[2] != seq || resp[3]&0xc0 != 0xc0 {
		return false
	}
	if resp[4] == 0xfe {
		return true
	}
	return len(resp) >= 6 && resp[4] == class && resp[5] == op
}

func parseGNPReplyPayload(resp []byte, seq, class, op byte) ([]byte, error) {
	if len(resp) > 0 && resp[0] == gnpReportID {
		resp = resp[1:]
	}
	if len(resp) < 5 {
		return nil, fmt.Errorf("response too short: %d bytes", len(resp))
	}
	if resp[4] == 0xFE {
		errCode := byte(0)
		if len(resp) > 5 {
			errCode = resp[5]
		}
		return nil, fmt.Errorf("GNP NAK: 0x%02x", errCode)
	}
	if len(resp) < 6 {
		return nil, fmt.Errorf("response header too short: %d bytes", len(resp))
	}
	if resp[2] != seq {
		return nil, fmt.Errorf("GNP reply sequence mismatch: got 0x%02x, want 0x%02x", resp[2], seq)
	}
	if resp[3]&0xc0 != 0xc0 {
		return nil, fmt.Errorf("GNP packet is not a reply: 0x%02x", resp[3])
	}
	if resp[4] != class || resp[5] != op {
		return nil, fmt.Errorf("GNP reply command mismatch: got 0x%02x/0x%02x, want 0x%02x/0x%02x", resp[4], resp[5], class, op)
	}
	length := int(resp[3] & 0x3f)
	if length < 6 || length > len(resp) {
		return nil, fmt.Errorf("invalid GNP reply length: %d", length)
	}
	return append([]byte(nil), resp[6:length]...), nil
}

// gnpQueryPayload sends a query and returns just the data payload
// (stripping the header: dst, src, seq, flags, class, op).
func gnpQueryPayload(h *hidrawConn, src, seq, class, op byte) ([]byte, error) {
	return gnpQueryPayloadWithData(h, src, seq, class, op, nil)
}

func gnpQueryPayloadWithData(h *hidrawConn, destination, seq, class, op byte, requestData []byte) ([]byte, error) {
	resp, err := gnpQueryWithPayload(h, destination, seq, class, op, requestData)
	if err != nil {
		return nil, err
	}
	return parseGNPReplyPayload(resp, seq, class, op)
}

func gnpQueryPayloadWithDataTimeout(h *hidrawConn, destination, seq, class, op byte, requestData []byte, timeout time.Duration) ([]byte, error) {
	resp, err := gnpQueryWithPayloadTimeout(h, destination, seq, class, op, requestData, timeout)
	if err != nil {
		return nil, err
	}
	return parseGNPReplyPayload(resp, seq, class, op)
}

// gnpCommand sends a GNP command (flag 0x80) and waits for ACK.
func gnpCommand(h *hidrawConn, src, seq, class, op byte, payload []byte) error {
	return gnpCommandTimeout(h, src, seq, class, op, payload, 5*time.Second)
}

func gnpCommandTimeout(h *hidrawConn, src, seq, class, op byte, payload []byte, timeout time.Duration) error {
	permit, err := controlExchangePermit(h)
	if err != nil {
		return err
	}
	defer permit.release()
	gnpIOMu.Lock()
	defer gnpIOMu.Unlock()
	buf, err := buildGNPReport(src, seq, gnpFlagCmd, class, op, payload)
	if err != nil {
		return err
	}
	if err := h.write(buf); err != nil {
		return err
	}
	// Wait for ACK (byte[3]=0xca, byte[4]=0xff)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := h.read(time.Until(deadline))
		if err != nil {
			return fmt.Errorf("ACK: %w", err)
		}
		if len(resp) > 0 && resp[0] == gnpReportID {
			resp = resp[1:]
		}
		matched, replyErr := matchGNPWriteReply(resp, src, seq)
		if matched {
			return replyErr
		}
		// Keep reading (might get events before ACK)
	}
	return fmt.Errorf("ACK timeout")
}

func matchGNPWriteReply(resp []byte, source, seq byte) (bool, error) {
	if len(resp) < 5 || resp[0] != 0 || resp[1] != source || resp[2] != seq || resp[3]&0xc0 != 0xc0 {
		return false, nil
	}
	length := int(resp[3] & 0x3f)
	if length < 5 || length > len(resp) {
		return false, nil
	}
	if resp[4] == 0xff {
		return true, nil
	}
	if resp[4] == 0xfe && length >= 6 {
		return true, fmt.Errorf("GNP NAK: 0x%02x", resp[5])
	}
	return false, nil
}

// openDeviceHidraw opens a GNP hidraw connection for the given device.
// Returns nil if the device doesn't have a hidraw path.
func openDeviceHidraw(dev *jabra_DeviceInfo) *hidrawConn {
	h, _ := openDeviceHidrawResult(dev)
	return h
}

func openDeviceHidrawResult(dev *jabra_DeviceInfo) (*hidrawConn, error) {
	if controlDeviceBusy(dev) {
		return nil, errControlBusy
	}
	if dev == nil || dev.hidrawPath == "" {
		return nil, errors.New("device has no management interface")
	}
	h, err := openHidraw(dev.hidrawPath)
	if err != nil {
		return nil, err
	}
	if scopedControlPort(h.controlPort) {
		port, pathErr := filepath.EvalSymlinks(dev.usbDevicePath)
		vid, vidErr := readHexFile(filepath.Join(h.controlPort, "idVendor"))
		pid, pidErr := readHexFile(filepath.Join(h.controlPort, "idProduct"))
		if pathErr != nil || port != h.controlPort || vidErr != nil || pidErr != nil || vid != dev.vendorID || pid != dev.productID {
			h.close()
			return nil, errLink390Identity
		}
	}
	return h, nil
}

// gnpSeqCounter is a monotonic sequence counter for GNP packets.
var (
	gnpSeqMu      sync.Mutex
	gnpIOMu       sync.Mutex
	gnpSeqCounter byte = 0x20
)

func nextSeq() byte {
	gnpSeqMu.Lock()
	defer gnpSeqMu.Unlock()
	s := gnpSeqCounter
	gnpSeqCounter++
	return s
}

// ── USB enumeration via sysfs ────────────────────────────────────────

const jabraVendorID uint16 = 0x0b0e

type usbDev struct {
	sysPath      string
	vendorID     uint16
	productID    uint16
	manufacturer string
	product      string
	serial       string
}

var enumerateJabraUSB = realEnumerateJabraUSB

func realEnumerateJabraUSB() ([]usbDev, error) {
	root := "/sys/bus/usb/devices"
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var devs []usbDev
	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		vid, err := readHexFile(filepath.Join(dir, "idVendor"))
		if err != nil || vid != jabraVendorID {
			continue
		}
		pid, _ := readHexFile(filepath.Join(dir, "idProduct"))
		devs = append(devs, usbDev{
			sysPath:      dir,
			vendorID:     vid,
			productID:    pid,
			manufacturer: readTextFile(filepath.Join(dir, "manufacturer")),
			product:      readTextFile(filepath.Join(dir, "product")),
			serial:       readTextFile(filepath.Join(dir, "serial")),
		})
	}
	return devs, nil
}

func readHexFile(path string) (uint16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 16, 16)
	return uint16(n), err
}

func readTextFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ── Hidraw discovery ─────────────────────────────────────────────────

func findHidrawForPID(vid, pid uint16) string {
	paths := findHidrawPathsForPID(vid, pid)
	if len(paths) > 0 {
		return paths[0]
	}
	return ""
}

func findHidrawPathsForPID(vid, pid uint16) []string {
	entries, _ := os.ReadDir("/sys/class/hidraw")
	paths := make([]string, 0)
	for _, entry := range entries {
		ueventPath := filepath.Join("/sys/class/hidraw", entry.Name(), "device", "uevent")
		data, err := os.ReadFile(ueventPath)
		if err != nil {
			continue
		}
		if hidUeventMatches(data, vid, pid) {
			paths = append(paths, filepath.Join("/dev", entry.Name()))
		}
	}
	return paths
}

func hidUeventMatches(data []byte, vid, pid uint16) bool {
	for _, line := range strings.Split(string(data), "\n") {
		value, found := strings.CutPrefix(strings.TrimSpace(line), "HID_ID=")
		if !found {
			continue
		}
		parts := strings.Split(value, ":")
		if len(parts) != 3 {
			return false
		}
		gotVID, vidErr := strconv.ParseUint(parts[1], 16, 32)
		gotPID, pidErr := strconv.ParseUint(parts[2], 16, 32)
		return vidErr == nil && pidErr == nil && uint16(gotVID) == vid && uint16(gotPID) == pid
	}
	return false
}

// ── Power supply discovery ───────────────────────────────────────────

func findPowerSupplyPath(vid, pid uint16, serial string) string {
	paths := findPowerSupplyPaths(vid, pid, serial)
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}

func findPowerSupplyPaths(vid, pid uint16, serial string) []string {
	entries, _ := os.ReadDir("/sys/class/power_supply")
	vidPid := fmt.Sprintf("%04X:%04X", vid, pid)
	paths := make([]string, 0)
	seen := make(map[string]bool)
	add := func(path string) {
		if !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	if serial != "" {
		for _, entry := range entries {
			path := filepath.Join("/sys/class/power_supply", entry.Name())
			uevent, err := os.ReadFile(filepath.Join(path, "uevent"))
			if err == nil && strings.Contains(string(uevent), serial) {
				add(path)
			}
		}
	}
	for _, entry := range entries {
		p := filepath.Join("/sys/class/power_supply", entry.Name())
		if strings.Contains(strings.ToUpper(entry.Name()), vidPid) {
			add(p)
		}
	}
	return paths
}

// ── Dongle detection ─────────────────────────────────────────────────

const (
	gnpDefaultTimeout  = 900 * time.Millisecond
	gnpAddress4Timeout = 1500 * time.Millisecond
)

func gnpQueryTimeout(destination byte) time.Duration {
	if destination == 4 {
		return gnpAddress4Timeout
	}
	return gnpDefaultTimeout
}

func isWirelessChildParent(device *jabra_DeviceInfo) bool {
	return device != nil && (device.isDongle || firmwaretool.WirelessFirmwareParent(device.productID))
}

func isKnownDonglePID(pid uint16) bool {
	switch pid {
	// Current public model-catalog IDs.
	case 0xa345, 0xa346, // Link 360
		0x245d, 0x245e, 0x24ae, // Link 370
		0x24c7, 0x24c8, 0x24c9, 0x24ca, 0x24e9, // Link 380
		0x2e50, 0x2e51, 0x2e56, 0x2e57, // Link 390
		0x1131, 0x1132, 0x1133, 0x1134, 0x1135, 0x1136, // Link 400
		0x0a17, 0x2483, 0x2484: // historical IDs retained for discovery
		return true
	}
	return false
}

func isAccessoryName(name string) bool {
	lower := strings.ToLower(name)
	for _, marker := range []string{"deskstand", "desk stand", "charger", "cradle", "busy light", "busylight"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func deviceForID(deviceID uint16) *jabra_DeviceInfo {
	deviceStateMu.RLock()
	defer deviceStateMu.RUnlock()
	for _, dev := range deviceManager {
		if dev.deviceID == deviceID {
			return cloneDeviceInfo(dev)
		}
	}
	return nil
}

func decodeLengthPrefixedString(payload []byte) (string, bool) {
	if len(payload) == 0 {
		return "", false
	}
	length := int(payload[0])
	if length == 0 || length > len(payload)-1 {
		return "", false
	}
	return string(payload[1 : 1+length]), true
}

// ── Device scan + attach (replaces Jabra_InitializeV2 callbacks) ─────

func scanAndAttachDevices() {
	usbDevs, err := enumerateJabraUSB()
	if err != nil {
		return
	}
	present := make(map[string]bool, len(usbDevs))
	for _, device := range usbDevs {
		if !isAccessoryName(device.product) {
			present[device.sysPath] = true
		}
	}
	removeMissingUSBDevices(present)

	for _, usbDevice := range usbDevs {
		if isAccessoryName(usbDevice.product) {
			continue
		}
		device, added := registerUSBDevice(usbDevice)
		if !added {
			refreshKnownUSBMetadata(usbDevice, time.Now())
			continue
		}
		updateDeviceSnapshot(device, func(current *jabra_DeviceInfo) {
			current.metadataProbeAt = time.Now()
		})
		enrichUSBDevice(device)
		refreshNewDeviceData(device)
	}
}

var (
	lookupHidrawForPID    = findHidrawForPID
	lookupPowerSupplyPath = findPowerSupplyPath
)

func registerUSBDevice(usbDevice usbDev) (*jabra_DeviceInfo, bool) {
	device := &jabra_DeviceInfo{
		productID:        usbDevice.productID,
		vendorID:         usbDevice.vendorID,
		deviceName:       usbDevice.product,
		usbDevicePath:    usbDevice.sysPath,
		serialNumber:     usbDevice.serial,
		isDongle:         isKnownDonglePID(usbDevice.productID),
		deviceConnection: deviceConnectionType_USB,
	}
	if !isNewDevice(device) {
		return nil, false
	}
	device.hidrawPath = lookupHidrawForPID(usbDevice.vendorID, usbDevice.productID)
	device.powerSupply = lookupPowerSupplyPath(usbDevice.vendorID, usbDevice.productID, usbDevice.serial)
	device.featureFlags = &featureFlags{}
	if headsetvolume.KnownModel(device.productID) {
		device.volumeAttachment, _ = headsetvolume.Capture(device.usbDevicePath)
	}
	if device.isDongle {
		device.pairingList = &pairingList{listType: searchComplete, pairedDevices: []pairedDevice{}}
	}
	device.usbGeneration = captureScopedUSBGeneration(device)

	// Publish the sysfs identity before optional protocol enrichment. Devices
	// such as Speak 510 do not answer headset GNP addresses; their absence must
	// not hold the service registry behind several read timeouts.
	addDevice(device)
	requestUIRedraw()
	return device, true
}

func enrichUSBDevice(device *jabra_DeviceInfo) {
	if device == nil {
		return
	}
	if controlDeviceBusy(device) {
		return
	}
	if len(controlPartPlans(device)) > 0 {
		refreshControlParts(device)
		return
	}
	path, destination, found := discoverGNPControlEndpoint(device)
	updateDeviceSnapshot(device, func(stored *jabra_DeviceInfo) {
		stored.controlDiagnostic = device.controlDiagnostic
	})
	if !found {
		return
	}
	device.hidrawPath = path
	device.gnpDestination = destination
	device.gnpDestinationKnown = true
	h := openDeviceHidraw(device)
	if h == nil {
		return
	}
	defer h.close()
	const probeTimeout = 400 * time.Millisecond
	if device.deviceName == "" {
		payload, err := gnpQueryPayloadWithDataTimeout(h, destination, nextSeq(), gnpClassDevInfo, gnpOpDeviceName, nil, probeTimeout)
		if err == nil {
			if name, ok := decodeLengthPrefixedString(payload); ok {
				device.deviceName = name
			}
		}
	}
	if device.serialNumber == "" {
		payload, err := gnpQueryPayloadWithDataTimeout(h, destination, nextSeq(), gnpClassDevInfo, gnpOpSerialNumber, nil, probeTimeout)
		if err == nil {
			if serial, ok := decodeLengthPrefixedString(payload); ok {
				device.serialNumber = serial
			}
		}
	}
	if variant := readUSBDeviceVariant(h, device, probeTimeout); variant != "" {
		device.variantType = variant
	}
	for _, destination := range firmwareReadDestinations(device) {
		payload, err := gnpQueryPayloadWithDataTimeout(h, destination, nextSeq(), gnpClassDevInfo, gnpOpFirmwareVer, nil, probeTimeout)
		if err == nil {
			if version, decodeErr := decodeFirmwareVersionPayload(payload); decodeErr == nil {
				device.firmwareVersion = version
				break
			}
		}
	}
	updateDeviceSnapshot(device, func(stored *jabra_DeviceInfo) {
		stored.hidrawPath = device.hidrawPath
		stored.gnpDestination = device.gnpDestination
		stored.gnpDestinationKnown = device.gnpDestinationKnown
		stored.deviceName = device.deviceName
		stored.serialNumber = device.serialNumber
		stored.variantType = device.variantType
		stored.firmwareVersion = device.firmwareVersion
	})
	if device.isDongle {
		requestFullPollRefresh()
	}
}

func readUSBDeviceVariant(h *hidrawConn, device *jabra_DeviceInfo, probeTimeout time.Duration) string {
	if device != nil && !device.isDongle && device.deviceConnection == deviceConnectionType_USB && firmwaretool.IsEngageDECTBase(device.productID) {
		// Engage DECT bases report base component 00-xx on address 1, whereas
		// Jabra's model catalog indexes them by headset variant (01-46/47/48).
		// Try the docked headset (address 10) first, then wireless (address 4).
		for _, probe := range []struct {
			address byte
			timeout time.Duration
		}{{10, probeTimeout}, {4, gnpAddress4Timeout}} {
			payload, err := gnpQueryPayloadWithDataTimeout(h, probe.address, nextSeq(), gnpClassDevInfo, gnpOpDeviceInfo, nil, probe.timeout)
			if err == nil {
				if variant, ok := decodeDeviceVariant(payload); ok && strings.HasPrefix(variant, "01-") {
					return variant
				}
			}
		}
	}
	for _, destination := range firmwareReadDestinations(device) {
		payload, err := gnpQueryPayloadWithDataTimeout(h, destination, nextSeq(), gnpClassDevInfo, gnpOpDeviceInfo, nil, probeTimeout)
		if err == nil {
			if variant, ok := decodeDeviceVariant(payload); ok {
				return variant
			}
		}
	}
	return ""
}

func discoverGNPControlEndpoint(device *jabra_DeviceInfo) (string, byte, bool) {
	if device == nil {
		return "", 0, false
	}
	allPaths := findHidrawPathsForDevice(device)
	paths := filterGNPManagementPaths(allPaths, firmwaretool.HasControlLayout)
	if len(paths) == 0 {
		device.controlDiagnostic = "No supported management report. Run jabridge debug to check permissions and descriptors."
		return "", 0, false
	}
	destinations := firmwareReadDestinations(device)
	var attempts []string
	path, destination, found := firstResponsiveGNPEndpoint(paths, destinations, func(path string, destination byte) bool {
		err := probeGNPEndpointDetail(path, destination)
		result := "reply received"
		if err != nil {
			result = err.Error()
		}
		attempts = append(attempts, fmt.Sprintf("%s address %d: %s", filepath.Base(path), destination, result))
		return err == nil
	})
	device.controlDiagnostic = strings.Join(attempts, "; ")
	return path, destination, found
}

func filterGNPManagementPaths(paths []string, supportsGNP func(string) bool) []string {
	filtered := make([]string, 0, len(paths))
	for _, path := range paths {
		if supportsGNP(path) {
			filtered = append(filtered, path)
		}
	}
	return filtered
}

func firstResponsiveGNPEndpoint(
	paths []string,
	destinations []byte,
	probe func(string, byte) bool,
) (string, byte, bool) {
	for _, path := range paths {
		for _, destination := range destinations {
			if probe(path, destination) {
				return path, destination, true
			}
		}
	}
	return "", 0, false
}

func probeGNPEndpointDetail(path string, destination byte) error {
	const endpointProbeTimeout = 180 * time.Millisecond
	h, err := openHidraw(path)
	if err != nil {
		return fmt.Errorf("open: %s", diagnosticError(err))
	}
	defer h.close()
	var attempts []string
	for _, operation := range []byte{gnpOpDeviceInfo, gnpOpDeviceName, gnpOpFirmwareVer} {
		_, queryErr := gnpQueryPayloadWithDataTimeout(
			h, destination, nextSeq(), gnpClassDevInfo, operation, nil, endpointProbeTimeout,
		)
		if queryErr == nil {
			return nil
		}
		result := diagnosticError(queryErr)
		if strings.Contains(queryErr.Error(), "timeout") {
			result = "timeout"
		}
		if strings.Contains(queryErr.Error(), "GNP NAK") {
			result = "device rejected query"
		}
		attempts = append(attempts, fmt.Sprintf("IDENT/%02x=%s", operation, result))
	}
	return errors.New(strings.Join(attempts, ", "))
}

func refreshNewDeviceData(device *jabra_DeviceInfo) {
	if device == nil {
		return
	}
	if device.isDongle && supportsValidatedPairingReads(device.productID) {
		if pairings, err := getPairingList(device.deviceID); err == nil {
			updateDeviceByID(device.deviceID, func(stored *jabra_DeviceInfo) {
				stored.pairingList = pairings
				stored.featureFlags.pairingList = true
			})
		}
	} else if !device.isDongle {
		if battery, err := getBatteryStatus(device.deviceID); err == nil {
			updateDeviceByID(device.deviceID, func(stored *jabra_DeviceInfo) {
				stored.batteryStatus = battery
			})
		}
	}
}

const idleFullPollInterval = 20 * time.Second

var fullPollRefreshRequested atomic.Bool

func requestFullPollRefresh() {
	fullPollRefreshRequested.Store(true)
}

func consumeFullPollRefresh() bool {
	return fullPollRefreshRequested.Swap(false)
}

func currentDeviceSelection() (headset, dongle int) {
	deviceStateMu.RLock()
	headset, dongle = selectedHeadset, selectedDongle
	deviceStateMu.RUnlock()
	return headset, dongle
}

type devicePollScheduler struct {
	fullInterval time.Duration
	nextFull     time.Time
	prevHeadset  int
	prevDongle   int
	scan         func()
	refreshChild func()
	refreshData  func(includeChild bool)
	selection    func() (headset, dongle int)
	consumeForce func() bool
}

func newDevicePollScheduler() *devicePollScheduler {
	return &devicePollScheduler{
		fullInterval: idleFullPollInterval,
		prevHeadset:  -1,
		prevDongle:   -1,
		scan:         scanAndAttachDevices,
		refreshChild: refreshDongleChildDevice,
		refreshData:  refreshSelectedDeviceDataWithChild,
		selection:    currentDeviceSelection,
		consumeForce: consumeFullPollRefresh,
	}
}

func (s *devicePollScheduler) init(now time.Time) {
	s.scan()
	s.consumeForce()
	s.refreshData(true)
	s.prevHeadset, s.prevDongle = s.selection()
	s.nextFull = now.Add(s.fullInterval)
}

func (s *devicePollScheduler) step(now time.Time) {
	s.scan()
	headset, dongle := s.selection()
	forced := s.consumeForce()
	selectionChanged := headset != s.prevHeadset || dongle != s.prevDongle
	// Keep wireless discovery responsive without rereading the entire
	// pairing database on every tick while only a dongle is present.
	if headset < 0 && !selectionChanged && !forced && now.Before(s.nextFull) {
		s.refreshChild()
		afterHeadset, afterDongle := s.selection()
		if afterHeadset < 0 && afterHeadset == headset && afterDongle == dongle && !s.consumeForce() {
			s.prevHeadset, s.prevDongle = afterHeadset, afterDongle
			return
		}
		// A wireless headset connected (or selection/refresh changed) during the
		// child probe: fetch pairing list and battery on this same tick without
		// probing the child a second time.
		s.refreshData(false)
		finalHeadset, finalDongle := s.selection()
		s.prevHeadset, s.prevDongle = finalHeadset, finalDongle
		if finalHeadset != afterHeadset || finalDongle != afterDongle {
			s.nextFull = time.Time{}
		} else {
			s.nextFull = now.Add(s.fullInterval)
		}
		return
	}

	s.refreshData(true)
	afterHeadset, afterDongle := s.selection()
	s.prevHeadset, s.prevDongle = afterHeadset, afterDongle
	// If selection changed during refresh (for example a wireless headset
	// detached on miss #2 after getPairingList ran), force a follow-up full
	// refresh on the next tick instead of deferring pairing updates for 20s.
	if afterHeadset != headset || afterDongle != dongle {
		s.nextFull = time.Time{}
		return
	}
	s.nextFull = now.Add(s.fullInterval)
}

// pollDevices runs the device scan loop (replaces udev monitoring).
func pollDevices(ctx context.Context) {
	nativeSearch.Lock()
	nativeSearch.parent = ctx
	nativeSearch.Unlock()
	defer func() { _ = stopNativeSearch() }()

	scheduler := newDevicePollScheduler()
	// Initial scan
	scheduler.init(time.Now())
	firstScanComplete.Store(true)
	requestUIRedraw()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			scheduler.step(now)
		}
	}
}

func removeMissingUSBDevices(present map[string]bool) {
	deviceStateMu.Lock()
	changed := false
	for id, device := range deviceManager {
		if device == nil || device.deviceConnection != deviceConnectionType_USB || device.usbDevicePath == "" {
			continue
		}
		if !present[device.usbDevicePath] {
			if controlDeviceBusy(device) {
				continue
			}
			delete(deviceManager, id)
			changed = true
		}
	}
	if changed {
		selectedDongle = firstDeviceIndexLocked(true)
		selectedHeadset = firstDeviceIndexLocked(false)
	}
	deviceStateMu.Unlock()
	if changed {
		requestUIRedraw()
	}
}

func firstDeviceIndexLocked(wantDongle bool) int {
	selected := -1
	for id, device := range deviceManager {
		if device != nil && device.isDongle == wantDongle && (selected == -1 || id < selected) {
			selected = id
		}
	}
	return selected
}

func refreshSelectedDeviceData() {
	refreshSelectedDeviceDataWithChild(true)
}

func refreshSelectedDeviceDataWithChild(includeChild bool) {
	for _, device := range deviceSnapshots() {
		refreshControlParts(device)
	}
	if dongle, exists := selectedDongleSnapshot(); exists && supportsValidatedPairingReads(dongle.productID) {
		updated, err := getPairingList(dongle.deviceID)
		if err != nil {
			updated = nil
		}
		changed := false
		if updated != nil {
			updateDeviceByID(dongle.deviceID, func(stored *jabra_DeviceInfo) {
				if !pairingListsEqual(stored.pairingList, updated) {
					stored.pairingList = updated
					changed = true
				}
				if stored.featureFlags != nil {
					stored.featureFlags.pairingList = true
				}
			})
		}
		if changed {
			requestUIRedraw()
		}
	}
	if includeChild {
		refreshDongleChildDevice()
	}

	if headset, exists := selectedHeadsetSnapshot(); exists {
		updated, err := getBatteryStatus(headset.deviceID)
		if err == nil {
			changed := false
			updateDeviceByID(headset.deviceID, func(stored *jabra_DeviceInfo) {
				if !batteryStatusesEqual(stored.batteryStatus, updated) {
					stored.batteryStatus = updated
					changed = true
				}
			})
			if changed {
				requestUIRedraw()
			}
		} else if !errors.Is(err, errControlBusy) {
			changed := false
			updateDeviceByID(headset.deviceID, func(stored *jabra_DeviceInfo) {
				if stored.batteryStatus != nil {
					stored.batteryStatus = nil
					changed = true
				}
			})
			if changed {
				requestUIRedraw()
			}
		}
	}
}

const dectChildIdentityRefreshInterval = 30 * time.Second

func queryDongleChildIdentity(
	transport firmwaretool.OtaTransport,
	parent *jabra_DeviceInfo,
	existing *jabra_DeviceInfo,
	now time.Time,
) (productID uint16, name, serial string, refreshedIdentity bool, err error) {
	productID, err = firmwaretool.QueryChildProductID(transport, nextSeq(), gnpAddress4Timeout)
	if err != nil || productID == 0 {
		return productID, "", "", false, err
	}
	needsSerial := firmwaretool.SupportsWirelessFirmware(parent.productID, productID)
	// Address-4 replies on DECT bases take ~500ms each. When the paired child's
	// PID has not changed and its name/serial were recently confirmed, skip the
	// extra two address-4 queries on every 2-second poll so gnpIOMu stays free.
	if firmwaretool.IsEngageDECTBase(parent.productID) &&
		existing != nil &&
		existing.productID == productID &&
		existing.deviceName != "" &&
		(!needsSerial || existing.serialNumber != "") &&
		!existing.childIdentityAt.IsZero() &&
		now.Sub(existing.childIdentityAt) >= 0 &&
		now.Sub(existing.childIdentityAt) < dectChildIdentityRefreshInterval {
		return productID, existing.deviceName, existing.serialNumber, false, nil
	}
	name, err = firmwaretool.QueryChildName(transport, nextSeq(), gnpAddress4Timeout)
	if err != nil {
		return productID, "", "", false, err
	}
	if needsSerial {
		serial, err = firmwaretool.QueryChildSerial(transport, nextSeq(), gnpAddress4Timeout)
		if err == nil && serial == "" {
			err = errors.New("wireless headset serial is unavailable")
		}
	}
	return productID, name, serial, true, err
}

func refreshDongleChildDevice() {
	defer applySelectedConnectionPreference()
	dongle, exists := selectedDongleSnapshot()
	if headset, ok := selectedHeadsetSnapshot(); ok {
		if headset.deviceConnection == deviceConnectionType_USB && firmwaretool.WirelessFirmwareParent(headset.productID) {
			dongle, exists = headset, true
		} else if headset.deviceConnection == deviceConnectionType_BT {
			if parent, ok := deviceAt(int(headset.parentDeviceID)); ok && firmwaretool.WirelessFirmwareParent(parent.productID) {
				dongle, exists = parent, true
			}
		}
	}
	if !exists || dongle.hidrawPath == "" {
		removeDongleChildAfterMiss()
		return
	}
	permit, permitErr := controlDevicePermit(dongle, false)
	if permitErr != nil {
		return
	}
	defer permit.release()

	var existingChild *jabra_DeviceInfo
	for _, device := range deviceSnapshots() {
		if device != nil && device.deviceConnection == deviceConnectionType_BT && device.parentDeviceID == dongle.deviceID {
			existingChild = device
			break
		}
	}

	now := time.Now()
	gnpIOMu.Lock()
	transport, err := firmwaretool.OpenControlHidraw(dongle.hidrawPath)
	if err == nil {
		defer func() { _ = transport.Close() }()
	}
	var productID uint16
	var name string
	var serial string
	var refreshedIdentity bool
	if err == nil {
		productID, name, serial, refreshedIdentity, err = queryDongleChildIdentity(transport, dongle, existingChild, now)
	}
	gnpIOMu.Unlock()
	if errors.Is(err, errControlBusy) {
		return
	}
	if err != nil || productID == 0 {
		removeDongleChildAfterMiss()
		return
	}
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("Jabra headset (PID %04x)", productID)
	}
	changed := upsertDongleChildIdentityAt(dongle.deviceID, productID, name, serial, refreshedIdentity, now)
	if refreshDongleChildMetadata(dongle.deviceID) {
		changed = true
	}
	if changed {
		requestUIRedraw()
	}
}

func upsertDongleChild(parentID, productID uint16, name string) bool {
	return upsertDongleChildIdentity(parentID, productID, name, "")
}

func upsertDongleChildIdentity(parentID, productID uint16, name, serial string) bool {
	return upsertDongleChildIdentityAt(parentID, productID, name, serial, true, time.Now())
}

func upsertDongleChildIdentityAt(parentID, productID uint16, name, serial string, refreshedIdentity bool, now time.Time) bool {
	deviceStateMu.Lock()
	defer deviceStateMu.Unlock()
	dongleChildMisses = 0
	controlPath := ""
	for _, device := range deviceManager {
		if device != nil && device.deviceID == parentID {
			controlPath = device.hidrawPath
			break
		}
	}
	for _, device := range deviceManager {
		if device != nil && device.deviceConnection == deviceConnectionType_BT && device.parentDeviceID == parentID {
			changed := device.productID != productID || device.deviceName != name || device.hidrawPath != controlPath || serial != "" && serial != device.serialNumber
			if changed {
				device.instance = newDeviceInstance()
				device.firmwareVersion, device.variantType, device.serialNumber = "", "", ""
				device.metadataProbeAt = time.Time{}
				device.childIdentityAt = now
			} else if refreshedIdentity {
				device.childIdentityAt = now
			}
			if serial != "" {
				device.serialNumber = serial
			}
			device.productID = productID
			device.deviceName = name
			device.hidrawPath = controlPath
			return changed
		}
	}
	id := 0
	for {
		if _, exists := deviceManager[id]; !exists {
			break
		}
		id++
	}
	deviceManager[id] = &jabra_DeviceInfo{
		deviceID:         uint16(id),
		instance:         newDeviceInstance(),
		productID:        productID,
		vendorID:         jabraVendorID,
		deviceName:       name,
		serialNumber:     serial,
		hidrawPath:       controlPath,
		parentDeviceID:   parentID,
		deviceConnection: deviceConnectionType_BT,
		featureFlags:     &featureFlags{},
		childIdentityAt:  now,
	}
	if selectedHeadset == -1 {
		selectedHeadset = id
	}
	return true
}

func propagateDECTHeadsetVariant(parentID uint16, variant string) bool {
	if !strings.HasPrefix(strings.ToUpper(variant), "01-") {
		return false
	}
	propagated := false
	updateDeviceByID(parentID, func(stored *jabra_DeviceInfo) {
		if stored.deviceConnection == deviceConnectionType_USB &&
			firmwaretool.IsEngageDECTBase(stored.productID) &&
			!strings.HasPrefix(strings.ToUpper(stored.variantType), "01-") {
			stored.variantType = variant
			propagated = true
		}
	})
	return propagated
}

func refreshDongleChildMetadata(parentID uint16) bool {
	var child *jabra_DeviceInfo
	for _, device := range deviceSnapshots() {
		if device != nil && device.deviceConnection == deviceConnectionType_BT && device.parentDeviceID == parentID {
			child = device
			break
		}
	}
	if child == nil {
		return false
	}
	if child.firmwareVersion != "" && child.variantType != "" {
		return propagateDECTHeadsetVariant(parentID, child.variantType)
	}
	if !child.metadataProbeAt.IsZero() && time.Since(child.metadataProbeAt) < 30*time.Second {
		return propagateDECTHeadsetVariant(parentID, child.variantType)
	}
	now := time.Now()
	updateDeviceByID(child.deviceID, func(stored *jabra_DeviceInfo) {
		stored.metadataProbeAt = now
	})
	version := child.firmwareVersion
	if version == "" {
		if value, err := readFirmwareVersion(child); err == nil {
			version = value
		}
	}
	variant := child.variantType
	if variant == "" {
		if value, err := readDeviceVariant(child); err == nil {
			variant = value
		}
	}
	propagated := propagateDECTHeadsetVariant(parentID, variant)
	if version == child.firmwareVersion && variant == child.variantType {
		return propagated
	}
	updateDeviceByID(child.deviceID, func(stored *jabra_DeviceInfo) {
		stored.firmwareVersion = version
		stored.variantType = variant
	})
	return true
}

func removeDongleChildAfterMiss() {
	deviceStateMu.Lock()
	dongleChildMisses++
	if dongleChildMisses < 2 {
		deviceStateMu.Unlock()
		return
	}
	changed := false
	for id, device := range deviceManager {
		if device != nil && device.deviceConnection == deviceConnectionType_BT {
			delete(deviceManager, id)
			changed = true
		}
	}
	if changed {
		selectedHeadset = firstDeviceIndexLocked(false)
	}
	deviceStateMu.Unlock()
	if changed {
		requestUIRedraw()
	}
}

func pairingListsEqual(left, right *pairingList) bool {
	if left == nil || right == nil {
		return left == right
	}
	if left.count != right.count || left.listType != right.listType || len(left.pairedDevices) != len(right.pairedDevices) {
		return false
	}
	for index := range left.pairedDevices {
		if left.pairedDevices[index] != right.pairedDevices[index] {
			return false
		}
	}
	return true
}

func batteryStatusesEqual(left, right *batteryStatus) bool {
	if left == nil || right == nil {
		return left == right
	}
	if left.levelInPercent != right.levelInPercent || left.charging != right.charging ||
		left.batteryLow != right.batteryLow || left.component != right.component ||
		len(left.components) != len(right.components) {
		return false
	}
	for index := range left.components {
		if left.components[index] != right.components[index] {
			return false
		}
	}
	return true
}

/****************************************************************************/
/*                           GENERAL UTILITIES                              */
/****************************************************************************/

func loadDongleSettings() ([]menuItem, []deviceSettingValue, error) {
	if currentTUIBackend() != nil {
		return loadIPCSettings(settingScopeDongle)
	}
	dongle, exists := selectedDongleSnapshot()
	if !exists {
		return nil, nil, fmt.Errorf("no dongle connected")
	}
	lines := []menuItem{
		{id: -1, label: infoLine("Device", dongle.deviceName)},
		{id: -1, label: infoLine("USB ID", fmt.Sprintf("0b0e:%04x", dongle.productID))},
	}
	firmware := getFirmwareVersion(dongle.deviceID)
	if firmware == "" {
		firmware = "Unknown"
	}
	lines = append(lines, menuItem{id: -1, label: infoLine("Firmware", firmware)})
	remembered := 0
	if dongle.pairingList != nil {
		remembered = len(dongle.pairingList.pairedDevices)
	}
	lines = append(lines, menuItem{id: -1, label: infoLine("Remembered devices", fmt.Sprint(remembered))})
	return lines, readSupportedDeviceSettings(dongle, settingScopeDongle), nil
}

func loadHeadsetSettingsScope(scope settingScope) ([]menuItem, []deviceSettingValue, error) {
	if currentTUIBackend() != nil {
		return loadIPCSettings(scope)
	}
	headset, exists := selectedHeadsetSnapshot()
	if !exists {
		return nil, nil, fmt.Errorf("no headset connected")
	}
	connection := deviceConnectionLabelForSettings(headset)
	lines := []menuItem{
		{id: -1, label: infoLine("Device", headset.deviceName)},
		{id: -1, label: infoLine("Connection", connection)},
		{id: -1, label: infoLine("USB ID", fmt.Sprintf("0b0e:%04x", headset.productID))},
	}
	values := filterControllerSettings(headset, readSupportedDeviceSettings(headset, settingScopeHeadset), scope == settingScopeController)
	if scope == settingScopeHeadset {
		if target := clockTargetDeviceForDirectTUI(headset); target != nil {
			if info, err := readBaseClock(target); err == nil && strings.TrimSpace(info.Time) != "" {
				values = append([]deviceSettingValue{clockSettingRow(info, false)}, values...)
			}
		}
	}
	return lines, values, nil
}

func updateStartMenu() {
	startMenu = []menuItem{}
	if dongle, dongleExists := selectedDongleSnapshot(); dongleExists {
		startMenu = append(startMenu,
			menuItem{id: 2, label: "Dongle settings"},
		)
		if currentTUIBackend() != nil && pairingUIAllowed(dongle) {
			startMenu = append(startMenu, menuItem{id: 0, label: "Find headset"})
		}
		if pairingUIAllowed(dongle) {
			count := 0
			if dongle.pairingList != nil {
				count = len(dongle.pairingList.pairedDevices)
			}
			if count > 0 {
				startMenu = append(startMenu, menuItem{id: 1, label: fmt.Sprintf("Remembered devices (%d)", count)})
			}
		}
	}
	if headset, headsetExists := selectedHeadsetSnapshot(); headsetExists {
		if !controllerWithoutHeadset(headset) {
			startMenu = append(startMenu, menuItem{id: 6, label: startMenuSettingsLabel(headset)})
		}
		if hasController(headset) {
			startMenu = append(startMenu, menuItem{id: 7, label: "Link Call Control settings"})
		}
	}
	if len(deviceSnapshots()) > 1 {
		startMenu = append(startMenu, menuItem{id: 3, label: "Switch device"})
	}
	if _, dongleExists := selectedDongleSnapshot(); dongleExists {
		startMenu = append(startMenu, menuItem{id: 4, label: "Firmware"})
	} else if _, headsetExists := selectedHeadsetSnapshot(); headsetExists {
		startMenu = append(startMenu, menuItem{id: 4, label: "Firmware"})
	}
	startMenu = append(startMenu, menuItem{id: 5, label: "Quit"})

	if currentTUIBackend() != nil {
		startMenu = append(startMenu[:len(startMenu)-1], menuItem{id: 8, label: "Sound"}, menuItem{id: 5, label: "Quit"})
	}
}

func isNewDevice(deviceInfo *jabra_DeviceInfo) bool {
	for _, existing := range deviceSnapshots() {
		if existing.productID != deviceInfo.productID || existing.deviceConnection != deviceInfo.deviceConnection {
			continue
		}
		if deviceInfo.serialNumber != "" && existing.serialNumber == deviceInfo.serialNumber {
			return false
		}
		if deviceInfo.usbDevicePath != "" && existing.usbDevicePath == deviceInfo.usbDevicePath {
			return false
		}
	}
	return true
}

func addDevice(deviceInfo *jabra_DeviceInfo) {
	deviceStateMu.Lock()
	defer deviceStateMu.Unlock()
	if deviceManager == nil {
		deviceManager = make(devices)
	}
	id := 0
	for {
		if _, exists := deviceManager[id]; !exists {
			break
		}
		id++
	}
	deviceInfo.deviceID = uint16(id)
	deviceInfo.instance = newDeviceInstance()
	if deviceInfo.isDongle {
		if selectedDongle == -1 {
			selectedDongle = id
		}
	} else {
		if selectedHeadset == -1 {
			selectedHeadset = id
		}
	}
	deviceManager[id] = cloneDeviceInfo(deviceInfo)
}

// factoryResetConfirmed is called only after the TUI and IPC handler have both
// checked their explicit pairing-loss confirmations.
func factoryResetConfirmed(deviceID uint16) error {
	return factoryResetConfirmedWith(deviceID, openDeviceHidraw)
}

func factoryResetConfirmedWith(deviceID uint16, open func(*jabra_DeviceInfo) *hidrawConn) (resultErr error) {
	dongle, err := selectedDongleDevice()
	if err != nil {
		return err
	}
	entry := historyDeviceEvent(dongle, "reset")
	entry.Method, entry.Operation, entry.Phase = "device.reset", history.NextOperation(), "start"
	history.Record(entry)
	started := time.Now()
	outcome := resetRefused
	defer func() {
		entry.DurationMS = time.Since(started).Milliseconds()
		entry.ResetOutcome = string(outcome)
		if value := recover(); value != nil {
			entry.Phase = "error"
			entry.Error = "panic"
			history.Record(entry)
			panic(value)
		}
		if resultErr != nil {
			entry.Phase = "error"
			entry.Error = history.Classify(resultErr)
		} else {
			entry.Phase = "ok"
		}
		history.Record(entry)
	}()
	if deviceID != dongle.deviceID {
		return fmt.Errorf("factory reset target %d is not the selected dongle %d", deviceID, dongle.deviceID)
	}
	if !supportsValidatedFactoryReset(dongle.productID) {
		return fmt.Errorf("factory reset is not enabled for dongle PID 0x%04x: %w", dongle.productID, ErrNotSupported)
	}
	h := open(dongle)
	if h == nil {
		return fmt.Errorf("open dongle GNP interface")
	}
	defer h.close()

	// Link 370 and Link 380 use the Bluetooth device factory default command.
	// It clears the dongle pairing database and disconnects any attached headset.
	if err := gnpCommand(h, gnpSrcDongle, nextSeq(), gnpClassPairingDevice, gnpOpFactoryDefaultBT, nil); err != nil {
		if isGNPNAKError(err) {
			outcome = resetRejected
		} else {
			outcome = resetUnknown
		}
		return err
	}
	outcome = resetRequested
	requestFullPollRefresh()
	return nil
}

// getSupportedFeature queries the device via GNP class=0x04 op=0x2d.
// The response is a 12-byte capability bitmap. The bitmap encoding is:
// pairs of bytes where byte[0] is the feature ID and byte[1] is flags.
// Observed: 11 81 21 81 31 81 41 81 51 81 61 82
// → feature IDs: 0x11, 0x21, 0x31, 0x41, 0x51, 0x61 with flags 0x81/0x82.
// Returns an empty feature set if the exact query cannot be validated. It is
// safer to hide a feature than to expose an unsupported device write.
func getSupportedFeature(deviceID uint16) *featureFlags {
	ff := &featureFlags{}
	dev := deviceForID(deviceID)

	if dev != nil && dev.hidrawPath != "" {
		if h := openDeviceHidraw(dev); h != nil {
			defer h.close()
			src := gnpSrcHost
			if dev.isDongle {
				src = gnpSrcDongle
			}
			payload, err := gnpQueryPayload(h, src, nextSeq(), gnpClassLegacyStatus, gnpOpFeatureList)
			if err == nil && len(payload) >= 2 {
				// Parse feature bitmap — pairs of (id, flags)
				for i := 0; i+1 < len(payload); i += 2 {
					featureID := payload[i]
					enabled := payload[i+1]&0x80 != 0
					if !enabled {
						continue
					}
					switch featureID {
					case 0x11:
						ff.busyLight = true
					case 0x21:
						ff.factoryReset = true
					case 0x31:
						ff.pairingList = true
					case 0x41:
						ff.remoteMMI = true
					case 0x51:
						ff.musicEqualizer = true
					case 0x61:
						ff.onHeadDetection = true
					}
				}
				return ff
			}
		}
	}
	return ff
}

/****************************************************************************/
/*                               BLUETOOTH                                  */
/****************************************************************************/

func selectedDongleDevice() (*jabra_DeviceInfo, error) {
	dongle, exists := selectedDongleSnapshot()
	if !exists || dongle == nil {
		return nil, fmt.Errorf("no dongle found")
	}
	if dongle.hidrawPath == "" {
		return nil, fmt.Errorf("dongle has no GNP hidraw interface")
	}
	return dongle, nil
}

func setDongleInBTPairing(pairing bool) (resultErr error) {
	dongle, exists := selectedDongleSnapshot()
	if !exists || dongle == nil {
		return fmt.Errorf("no dongle found")
	}
	entry := historyDeviceEvent(dongle, "pairing-search")
	entry.Method = "bt.pair"
	finish := history.Begin(entry)
	defer history.EndDeferred(finish, &resultErr)
	if !supportsExperimentalDongleWrites(dongle.productID) {
		return fmt.Errorf("pairing mode is not enabled for dongle PID 0x%04x: %w", dongle.productID, ErrNotSupported)
	}
	if dongle.hidrawPath == "" {
		return fmt.Errorf("dongle has no GNP hidraw interface")
	}
	h := openDeviceHidraw(dongle)
	if h == nil {
		return fmt.Errorf("open dongle GNP interface")
	}
	defer h.close()

	op := gnpOpSearchDisable
	payload := []byte{0x03}
	if pairing {
		op = gnpOpSearchEnable
		payload = []byte{0x07, 60}
	}
	return gnpCommand(h, gnpSrcDongle, nextSeq(), gnpClassPairingDevice, op, payload)
}

func connectNewDevice(pairingID uint16) error {
	return fmt.Errorf("connecting a search result requires its current service session: %w", ErrNotSupported)
}

func getPairingList(deviceID uint16) (*pairingList, error) {
	dongle := deviceForID(deviceID)
	if dongle == nil || !dongle.isDongle || dongle.hidrawPath == "" {
		return nil, fmt.Errorf("pairing list unavailable for device %d", deviceID)
	}
	if !supportsValidatedPairingReads(dongle.productID) {
		return nil, fmt.Errorf("pairing reads are not enabled for dongle PID 0x%04x: %w", dongle.productID, ErrNotSupported)
	}
	h := openDeviceHidraw(dongle)
	if h == nil {
		return nil, fmt.Errorf("open dongle GNP interface")
	}
	defer h.close()

	return readPairingList([]byte{0x00, 0x01}, func(op byte, request []byte) ([]byte, error) {
		return gnpQueryPayloadWithData(h, gnpSrcDongle, nextSeq(), gnpClassPairingDevice, op, request)
	})
}

func readPairingList(bluetoothTypes []byte, query func(byte, []byte) ([]byte, error)) (*pairingList, error) {
	result := &pairingList{listType: pairedDevices, pairedDevices: make([]pairedDevice, 0)}
	querySucceeded := false
	var lastErr error
	for _, bluetoothType := range bluetoothTypes {
		index := uint16(0)
		for records := 0; records < 256; records++ {
			request := []byte{byte(index), byte(index >> 8), bluetoothType}
			namePayload, readErr := query(gnpOpGetDBName, request)
			if readErr != nil {
				lastErr = readErr
				break
			}
			querySucceeded = true
			nextIndex, name, parseErr := parsePairingName(namePayload)
			if parseErr != nil {
				break
			}
			if name != "" {
				recordPayload, recordErr := query(gnpOpGetDBRecord, request)
				if recordErr == nil {
					if device, recordParseErr := parsePairingRecord(name, recordPayload, index, bluetoothType); recordParseErr == nil {
						result.pairedDevices = append(result.pairedDevices, device)
					}
				}
			}
			if nextIndex == 0xffff || nextIndex == index {
				break
			}
			index = nextIndex
		}
	}
	result.pairedDevices = deduplicatePairedDevices(result.pairedDevices)
	result.count = uint16(len(result.pairedDevices))
	if !querySucceeded && lastErr != nil {
		return nil, fmt.Errorf("read pairing list: %w", lastErr)
	}
	return result, nil
}

func deduplicatePairedDevices(devices []pairedDevice) []pairedDevice {
	result := make([]pairedDevice, 0, len(devices))
	indexes := make(map[string]int, len(devices))
	for _, device := range devices {
		key := fmt.Sprintf("addr:%x", device.deviceBTAddr)
		if device.deviceBTAddr == [6]byte{} {
			key = "name:" + strings.ToLower(strings.TrimSpace(device.deviceName))
		}
		if index, exists := indexes[key]; exists {
			if device.isConnected {
				result[index].isConnected = true
			}
			continue
		}
		indexes[key] = len(result)
		result = append(result, device)
	}
	return result
}

func parsePairingName(payload []byte) (uint16, string, error) {
	if len(payload) < 2 {
		return 0, "", fmt.Errorf("pairing name response too short: %d", len(payload))
	}
	nextIndex := binary.LittleEndian.Uint16(payload[:2])
	name := strings.Trim(string(payload[2:]), "\x00 \t\r\n")
	return nextIndex, name, nil
}

func parsePairingRecord(name string, payload []byte, databaseIndex uint16, bluetoothType byte) (pairedDevice, error) {
	if len(payload) < 12 {
		return pairedDevice{}, fmt.Errorf("pairing record response too short: %d", len(payload))
	}
	device := pairedDevice{
		deviceName: name, isConnected: payload[2] == 3,
		databaseIndex: databaseIndex, bluetoothType: bluetoothType,
	}
	copy(device.deviceBTAddr[:], payload[6:12])
	return device, nil
}

func getAutoPairing() (bool, error) {
	dongle, err := selectedDongleDevice()
	if err != nil {
		return false, err
	}
	definition, exists := findBoolSettingDefinition(settingScopeDongle, "auto-pairing")
	if !exists {
		return false, fmt.Errorf("auto-pairing definition is missing")
	}
	return readBoolSetting(dongle, definition)
}

func setAutoPairing(autoPairing bool) error {
	dongle, err := selectedDongleDevice()
	if err != nil {
		return err
	}
	definition, exists := findBoolSettingDefinition(settingScopeDongle, "auto-pairing")
	if !exists {
		return fmt.Errorf("auto-pairing definition is missing")
	}
	return writeBoolSetting(dongle, definition, autoPairing)
}

/****************************************************************************/
/*                             BATTERY STATUS                               */
/****************************************************************************/

// getBatteryStatus reads the headset's STATUS__HS_BATTERY value first and
// falls back to Linux power_supply for a directly connected headset. The
// status payload stores flags at byte 0 and battery percent at byte 1. An
// earlier preview queried the wrong status operation and displayed RSSI-like
// bytes above 200 percent as battery.
func getBatteryStatus(deviceID uint16) (*batteryStatus, error) {
	dev := deviceForID(deviceID)
	if dev == nil || dev.isDongle {
		dev, _ = selectedHeadsetSnapshot()
	}
	if dev == nil {
		return nil, ErrNotSupported
	}
	status, gnpErr := readGNPBatteryStatus(dev)
	if gnpErr == nil {
		return status, nil
	}
	if errors.Is(gnpErr, errControlBusy) {
		return nil, gnpErr
	}
	if dev.deviceConnection != deviceConnectionType_USB {
		return nil, fmt.Errorf("battery unavailable through the dongle for %s: %w", dev.deviceName, gnpErr)
	}

	// A direct USB connection may expose a kernel-validated battery if its GNP
	// endpoint does not answer. Never use that value for a wireless child: the
	// selected connection remains the source of truth.
	paths := []string{}
	if dev.powerSupply != "" {
		paths = append(paths, dev.powerSupply)
	} else {
		paths = findPowerSupplyPaths(dev.vendorID, dev.productID, dev.serialNumber)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("battery unavailable: no Linux power_supply for %s", dev.deviceName)
	}
	components := make([]batteryComponentStatus, 0, len(paths))
	for index, path := range paths {
		component, err := readBatteryComponent(path, index, len(paths))
		if err != nil {
			continue
		}
		components = append(components, component)
	}
	if len(components) == 0 {
		return nil, fmt.Errorf("battery unavailable: no valid 0-100 capacity for %s", dev.deviceName)
	}
	return aggregateBatteryComponents(components), nil
}

func readGNPBatteryStatus(device *jabra_DeviceInfo) (*batteryStatus, error) {
	h, destination, err := settingTransport(device)
	if err != nil {
		return nil, err
	}
	defer h.close()
	payload, err := gnpQueryPayloadWithDataTimeout(
		h, destination, nextSeq(), gnpClassStatus, gnpOpBattery, nil, gnpQueryTimeout(destination),
	)
	if err != nil {
		return nil, err
	}
	return decodeGNPBatteryPayload(payload)
}

func decodeGNPBatteryPayload(payload []byte) (*batteryStatus, error) {
	if len(payload) < 2 {
		return nil, fmt.Errorf("battery response returned %d bytes", len(payload))
	}
	flags := payload[0]
	level, err := validatedBatteryCapacity(int(payload[1]))
	if err != nil {
		return nil, err
	}
	status := &batteryStatus{
		levelInPercent: level,
		charging:       flags&0x01 != 0,
		batteryLow:     flags&0x02 != 0,
		component:      batteryHeadband,
	}
	if flags&0x80 == 0 {
		return status, nil
	}
	if len(payload) < 5 {
		return nil, fmt.Errorf("multi-battery response returned %d bytes", len(payload))
	}
	count := int(payload[4])
	if count == 0 {
		return status, nil
	}
	if count > 16 || len(payload) < 5+count*3 {
		return nil, fmt.Errorf("invalid multi-battery count %d for %d bytes", count, len(payload))
	}
	status.component = batteryCombined
	status.components = make([]batteryComponentStatus, 0, count)
	for index := 0; index < count; index++ {
		offset := 5 + index*3
		unitLevel, levelErr := validatedBatteryCapacity(int(payload[offset]))
		if levelErr != nil {
			return nil, fmt.Errorf("battery unit %d: %w", index+1, levelErr)
		}
		label, component := gnpBatteryComponent(payload[offset+2], index)
		status.components = append(status.components, batteryComponentStatus{
			label: label, levelInPercent: unitLevel, component: component,
		})
	}
	return status, nil
}

func gnpBatteryComponent(address byte, index int) (string, batteryComponent) {
	switch address {
	case 4:
		return "Right", batteryRight
	case 5:
		return "Left", batteryLeft
	case 21:
		return "Case", batteryCradle
	default:
		return fmt.Sprintf("Battery %d", index+1), batteryHeadband
	}
}

func readBatteryComponent(powerSupplyPath string, index, total int) (batteryComponentStatus, error) {
	capacity, err := readIntFile(filepath.Join(powerSupplyPath, "capacity"))
	if err != nil {
		return batteryComponentStatus{}, fmt.Errorf("read battery capacity: %w", err)
	}
	level, err := validatedBatteryCapacity(capacity)
	if err != nil {
		return batteryComponentStatus{}, err
	}
	label, component := batteryLabelForPath(powerSupplyPath, index, total)
	result := batteryComponentStatus{label: label, levelInPercent: level, component: component}
	if status, err := os.ReadFile(filepath.Join(powerSupplyPath, "status")); err == nil {
		result.charging = strings.EqualFold(strings.TrimSpace(string(status)), "Charging")
	}
	return result, nil
}

func batteryLabelForPath(path string, index, total int) (string, batteryComponent) {
	name := strings.ToLower(filepath.Base(path))
	switch {
	case strings.Contains(name, "left"):
		return "Left", batteryLeft
	case strings.Contains(name, "right"):
		return "Right", batteryRight
	case strings.Contains(name, "case") || strings.Contains(name, "cradle"):
		return "Case", batteryCradle
	case total <= 1:
		return "Headset", batteryHeadband
	default:
		return fmt.Sprintf("Battery %d", index+1), batteryHeadband
	}
}

func aggregateBatteryComponents(components []batteryComponentStatus) *batteryStatus {
	if len(components) == 0 {
		return nil
	}
	result := &batteryStatus{
		levelInPercent: components[0].levelInPercent,
		component:      components[0].component,
		components:     append([]batteryComponentStatus(nil), components...),
	}
	if len(components) > 1 {
		result.component = batteryCombined
	}
	for _, component := range components {
		if component.levelInPercent < result.levelInPercent {
			result.levelInPercent = component.levelInPercent
		}
		result.charging = result.charging || component.charging
		result.batteryLow = result.batteryLow || component.levelInPercent <= 10
	}
	return result
}

func validatedBatteryCapacity(capacity int) (uint8, error) {
	if capacity < 0 || capacity > 100 {
		return 0, fmt.Errorf("invalid battery capacity %d", capacity)
	}
	return uint8(capacity), nil
}

func readIntFile(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}

/****************************************************************************/
/*                               FIRMWARE                                   */
/****************************************************************************/

// getFirmwareVersion queries the device via GNP class=0x02, op=0x03.
// Confirmed from jfwu capture: TX 05 08 00 03 46 02 03 → RX has
// byte[6]=length, byte[7..]=ASCII version string.
func getFirmwareVersion(deviceID uint16) string {
	dev := deviceForID(deviceID)
	if dev == nil {
		return ""
	}
	if dev.firmwareVersion != "" {
		return dev.firmwareVersion
	}
	version, err := readFirmwareVersion(dev)
	if err != nil {
		return err.Error()
	}
	updateDeviceByID(deviceID, func(stored *jabra_DeviceInfo) {
		stored.firmwareVersion = version
	})
	return version
}

func readFirmwareVersion(dev *jabra_DeviceInfo) (string, error) {
	h, defaultDestination, err := settingPartTransport(dev, "firmware", 0)
	if err != nil {
		return "", err
	}
	defer h.close()
	var failures []string
	destinations := append([]byte{defaultDestination}, firmwareReadDestinations(dev)...)
	destinations = uniqueDestinations(destinations)
	for _, destination := range destinations {
		payload, readErr := gnpQueryPayloadWithDataTimeout(
			h, destination, nextSeq(), gnpClassDevInfo, gnpOpFirmwareVer, nil, gnpQueryTimeout(destination),
		)
		if readErr != nil {
			failures = append(failures, fmt.Sprintf("address %d: %v", destination, readErr))
			continue
		}
		version, decodeErr := decodeFirmwareVersionPayload(payload)
		if decodeErr == nil {
			return version, nil
		}
		failures = append(failures, fmt.Sprintf("address %d: %v", destination, decodeErr))
	}
	return "", fmt.Errorf("read firmware: %s", strings.Join(failures, "; "))
}

func readDeviceVariant(dev *jabra_DeviceInfo) (string, error) {
	h, destination, err := settingTransport(dev)
	if err != nil {
		return "", err
	}
	defer h.close()
	payload, err := gnpQueryPayloadWithDataTimeout(
		h, destination, nextSeq(), gnpClassDevInfo, gnpOpDeviceInfo, nil, gnpQueryTimeout(destination),
	)
	if err != nil {
		return "", err
	}
	variant, ok := decodeDeviceVariant(payload)
	if !ok {
		return "", errors.New("invalid device variant response")
	}
	return variant, nil
}

func uniqueDestinations(values []byte) []byte {
	result := make([]byte, 0, len(values))
	for _, value := range values {
		found := false
		for _, existing := range result {
			if existing == value {
				found = true
				break
			}
		}
		if !found {
			result = append(result, value)
		}
	}
	return result
}

func firmwareReadDestinations(dev *jabra_DeviceInfo) []byte {
	if len(controlPartPlans(dev)) > 0 {
		if part, ready := findControlPart(dev, "headset"); ready {
			return []byte{part.Address}
		}
		return nil
	}
	destinations := make([]byte, 0, 5)
	appendDestination := func(destination byte) {
		for _, existing := range destinations {
			if existing == destination {
				return
			}
		}
		destinations = append(destinations, destination)
	}
	if dev != nil && dev.gnpDestinationKnown {
		appendDestination(dev.gnpDestination)
	}
	if dev != nil && dev.isDongle {
		appendDestination(gnpSrcDongle)
		return destinations
	}
	if dev != nil && dev.deviceConnection == deviceConnectionType_BT {
		appendDestination(4)
		return destinations
	}
	if dev != nil && firmwaretool.IsEngageDECTBase(dev.productID) {
		// Engage DECT bases manage settings and firmware on address 1 (or 8).
		// Never lock onto address 3 (the display controller on Engage 75 / 75 SE).
		for _, destination := range []byte{1, gnpSrcHost} {
			appendDestination(destination)
		}
		return destinations
	}
	// Direct headsets normally answer at HS_BT_USB (8), while controllers,
	// speakerphones, and older bases can use other device addresses.
	for _, destination := range []byte{gnpSrcHost, 3, 1, 0, 2} {
		appendDestination(destination)
	}
	return destinations
}

func decodeFirmwareVersionPayload(payload []byte) (string, error) {
	version, ok := decodeLengthPrefixedString(payload)
	if !ok {
		return "", errors.New("invalid length-prefixed firmware version")
	}
	return version, nil
}

func decodeDeviceVariant(payload []byte) (string, bool) {
	if len(payload) < 3 || payload[0] < 2 || payload[0] > 8 || int(payload[0])+1 != len(payload) {
		return "", false
	}
	parts := make([]string, 0, int(payload[0]))
	for _, value := range payload[1:] {
		parts = append(parts, fmt.Sprintf("%02X", value))
	}
	return strings.Join(parts, "-"), true
}

// ── Busylight GNP control ────────────────────────────────────────────

var (
	busylightCommandTimeout     = 2 * time.Second
	busylightReadbackTimeout    = 500 * time.Millisecond
	busylightReadbackRetryDelay = 100 * time.Millisecond
)

type busylightTarget struct {
	device        *jabra_DeviceInfo
	transport     *jabra_DeviceInfo
	destination   byte
	wirelessChild bool
}

func resolveBusylightTarget(dev *jabra_DeviceInfo) (busylightTarget, bool) {
	if dev == nil {
		return busylightTarget{}, false
	}
	if dev.deviceConnection == deviceConnectionType_BT {
		parent := deviceForID(dev.parentDeviceID)
		if !isWirelessChildParent(parent) || parent.hidrawPath == "" {
			return busylightTarget{}, false
		}
		return busylightTarget{
			device:        dev,
			transport:     parent,
			destination:   4,
			wirelessChild: true,
		}, true
	}
	transport := dev
	dest := gnpSrcHost
	if dev.isDongle {
		dest = gnpSrcDongle
	} else if part, ok := findControlPart(dev, "headset"); ok && part.Address != 0 {
		dest = part.Address
		if part.Path != "" && part.Path != dev.hidrawPath {
			cloned := cloneDeviceInfo(dev)
			cloned.hidrawPath = part.Path
			transport = cloned
		}
	} else if dev.gnpDestinationKnown && dev.gnpDestination != 0 {
		dest = dev.gnpDestination
	} else if firmwaretool.IsEngageDECTBase(dev.productID) {
		dest = gnpSrcDongle
	}
	if transport.hidrawPath == "" {
		return busylightTarget{}, false
	}
	return busylightTarget{
		device:      dev,
		transport:   transport,
		destination: dest,
	}, true
}

func selectBusylightTarget() (busylightTarget, error) {
	if headset, ok := selectedHeadsetSnapshot(); ok {
		if target, valid := resolveBusylightTarget(headset); valid {
			return target, nil
		}
	}
	snaps := deviceSnapshots()
	ordered := make([]*jabra_DeviceInfo, 0, len(snaps))
	for _, d := range snaps {
		if d != nil {
			ordered = append(ordered, d)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].deviceID < ordered[j].deviceID
	})
	for _, d := range ordered {
		if d.isDongle {
			continue
		}
		if target, valid := resolveBusylightTarget(d); valid {
			return target, nil
		}
	}
	if dongle, ok := selectedDongleSnapshot(); ok {
		if target, valid := resolveBusylightTarget(dongle); valid {
			return target, nil
		}
	}
	for _, d := range ordered {
		if !d.isDongle {
			continue
		}
		if target, valid := resolveBusylightTarget(d); valid {
			return target, nil
		}
	}
	return busylightTarget{}, fmt.Errorf("busylight: no connected Jabra device with management interface: %w", ErrNotSupported)
}

func isBusylightFallbackError(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return strings.Contains(text, "GNP NAK:") || strings.Contains(text, "timeout") || strings.Contains(text, "timed out")
}

func busylightStateWord(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func verifyBusylightPresenceReadback(h *hidrawConn, dest byte, want bool) error {
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 && busylightReadbackRetryDelay > 0 {
			time.Sleep(busylightReadbackRetryDelay)
		}
		payload, err := gnpQueryPayloadWithDataTimeout(h, dest, nextSeq(), gnpClassStatus, gnpOpBusyStatePresence, nil, busylightReadbackTimeout)
		if err != nil || len(payload) == 0 {
			// Accept the write ACK when the device does not answer 0x12/0x08 readback.
			return nil
		}
		got := payload[0] != 0
		if got == want {
			return nil
		}
		if attempt == 1 {
			return fmt.Errorf("busylight: device readback remained %s", busylightStateWord(got))
		}
	}
	return nil
}

// jabraBusylightSender sends busylight commands via GNP.
// Implements daemon.BusylightSender, daemon.TargetedBusylightSender,
// and daemon.BusylightTargetResolver.
type jabraBusylightSender struct{}

func (s *jabraBusylightSender) ResolveBusylightTargets() (daemon.BusylightTarget, bool, map[daemon.BusylightTarget]bool) {
	snaps := deviceSnapshots()
	reachable := make(map[daemon.BusylightTarget]bool, len(snaps))
	for _, dev := range snaps {
		if dev == nil {
			continue
		}
		if _, valid := resolveBusylightTarget(dev); valid {
			reachable[daemon.BusylightTarget{ID: dev.deviceID, Instance: dev.instance}] = true
		}
	}
	target, err := selectBusylightTarget()
	if err != nil || target.device == nil {
		return daemon.BusylightTarget{}, false, reachable
	}
	active := daemon.BusylightTarget{ID: target.device.deviceID, Instance: target.device.instance}
	reachable[active] = true
	return active, true, reachable
}

func (s *jabraBusylightSender) SetBusylight(on bool) error {
	target, err := selectBusylightTarget()
	if err != nil {
		return err
	}
	return sendBusylightTarget(target, on)
}

func (s *jabraBusylightSender) SetBusylightTarget(target daemon.BusylightTarget, on bool) error {
	dev := findDeviceForBusylightTarget(target)
	if dev == nil {
		return fmt.Errorf("busylight: target device %d is no longer connected: %w", target.ID, ErrNotSupported)
	}
	resolved, valid := resolveBusylightTarget(dev)
	if !valid {
		return fmt.Errorf("busylight: target device %d has no management interface: %w", target.ID, ErrNotSupported)
	}
	return sendBusylightTarget(resolved, on)
}

func findDeviceForBusylightTarget(target daemon.BusylightTarget) *jabra_DeviceInfo {
	if dev := deviceForID(target.ID); dev != nil {
		if target.Instance == "" || dev.instance == target.Instance {
			return dev
		}
	}
	if target.Instance == "" {
		return nil
	}
	for _, dev := range deviceSnapshots() {
		if dev != nil && dev.instance == target.Instance {
			return dev
		}
	}
	return nil
}

func sendBusylightTarget(target busylightTarget, on bool) error {
	h, err := openDeviceHidrawResult(target.transport)
	if err != nil {
		return fmt.Errorf("busylight: %w", err)
	}
	defer h.close()

	busy := byte(0x00)
	if on {
		busy = 0x01
	}

	// Primary command: official Jabra busyStatePresence (STATUS__BUSY_STATE,
	// class 0x12, op 0x08, payload [busy, 0x01]).
	err = gnpCommandTimeout(h, target.destination, nextSeq(), gnpClassStatus, gnpOpBusyStatePresence, []byte{busy, 0x01}, busylightCommandTimeout)
	if err == nil {
		return verifyBusylightPresenceReadback(h, target.destination, on)
	}
	if !isBusylightFallbackError(err) {
		return fmt.Errorf("busylight: %w", err)
	}

	// Legacy fallback: class 0x04, op 0x22, payload [busy] on the resolved
	// destination, plus dongle address 0x01 when routing to a wireless headset.
	legacyDestinations := []byte{target.destination}
	if target.wirelessChild && target.destination != gnpSrcDongle {
		legacyDestinations = append(legacyDestinations, gnpSrcDongle)
	}
	for _, dest := range legacyDestinations {
		err = gnpCommandTimeout(h, dest, nextSeq(), gnpClassLegacyStatus, gnpOpBusylight, []byte{busy}, busylightCommandTimeout)
		if err == nil {
			return nil
		}
		if !isBusylightFallbackError(err) {
			return fmt.Errorf("busylight: %w", err)
		}
	}
	return fmt.Errorf("busylight: device does not support busylight control: %w", ErrNotSupported)
}
