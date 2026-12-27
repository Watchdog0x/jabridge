// Package firmware implements Jabridge firmware information and update flows.
//
// Normal commands list supported devices, read public firmware metadata,
// download files, and verify the target model. They do not write to hardware.
// Firmware installation requires exact target validation and explicit typed or
// automation confirmation. Interrupted-transfer recovery is not qualified.
// No vendor program, library, or firmware is bundled.

package firmware

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/md5" // Jabra publishes MD5 as a release identity checksum.
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Watchdog0x/jabridge/internal/buildinfo"
	"github.com/Watchdog0x/jabridge/internal/history"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"golang.org/x/term"
)

// ── Service and protocol constants ────────────────────────────────────────

const (
	// Jabra's USB vendor ID, universal across every product in their lineup.
	JabraVendorID = 0x0b0e

	// Public firmware metadata service used for compatibility checks.
	MetadataBaseURL = "https://sdkbackend.jabra.com/v4/Firmware"

	// Firmware download host returned by the metadata service.
	DownloadBaseURL = "https://sdkbackend.jabra.com"

	// Timeout budget per HTTP call. Metadata is ~1KB, download can be MBs.
	MetadataTimeout         = 15 * time.Second
	DownloadTimeout         = 30 * time.Minute
	MaxFirmwareSize         = int64(4 << 30)
	MaxExpandedArchiveSize  = int64(256 << 20)
	MaxFirmwareManifestSize = int64(1 << 20)

	// Hardware writes are intentionally opt-in while the native updater is
	// awaiting validation on replaceable test hardware.
	HardwareWriteEnv        = "JABRIDGE_FIRMWARE_ENABLE_HARDWARE_WRITES"
	HardwareWriteAck        = "I_ACCEPT_THE_BRICK_RISK"
	HardwareWriteFlag       = "--i-accept-risk"
	legacyHardwareWriteFlag = "--i-accept-brick-risk"
)

var commandLineRiskAccepted atomic.Bool

// Keep HTTP identification consistent with normal and release builds.
var UserAgent = "Jabridge/" + buildinfo.Version + " (+https://github.com/Watchdog0x/jabridge)"

func requireHardwareWrites() error {
	if !commandLineRiskAccepted.Load() && os.Getenv(HardwareWriteEnv) != HardwareWriteAck {
		return firmwareHistoryError("opt-in-required", fmt.Errorf("firmware installation requires the explicit %s option", HardwareWriteFlag))
	}
	return nil
}

// ── XML response schema (matches observed server response exactly) ─────────

type Firmware struct {
	XMLName    xml.Name  `xml:"Firmware"`
	DeviceName string    `xml:"DeviceName"`
	Status     string    `xml:"Status"`
	Releases   []Release `xml:"Releases>Release"`
}

type Release struct {
	Version          string     `xml:"Version"`
	ReleaseDate      string     `xml:"ReleaseDate"`
	DownloadURL      string     `xml:"DownloadUrl"`
	Stage            string     `xml:"Stage"`
	FileName         string     `xml:"FileName"`
	FileSize         string     `xml:"FileSize"`
	Languages        []Language `xml:"languages>language"`
	OfficialMD5      string     `xml:"-"`
	CompatiblePIDs   []uint16   `xml:"-"`
	FirmwareProtocol []int      `xml:"-"`
}

type Language struct {
	ID   string `xml:"id,attr"`
	Name string `xml:",chardata"`
}

// LatestInfo is the newest firmware entry published for one product ID.
type LatestInfo struct {
	DeviceName  string
	ProductID   uint16
	Version     string
	ReleaseDate string
	FileName    string
	FileSize    string
}

// DownloadResult describes a downloaded firmware file. Downloading does not
// send anything to a device.
type DownloadResult struct {
	Path    string
	Version string
	Format  string
}

var firmwareModelCatalog = modelcatalog.NewClient()

func addOfficialReleaseEvidence(pid uint16, release *Release) error {
	return addOfficialReleaseEvidenceContext(context.Background(), pid, release)
}

func addOfficialReleaseEvidenceContext(parent context.Context, pid uint16, release *Release) error {
	if release == nil {
		return errors.New("missing firmware release")
	}
	state, recovery, err := sitelRecoveryForPID(pid)
	if err != nil {
		return err
	}
	if recovery {
		if release.Version != state.FirmwareVersion {
			return errors.New("firmware recovery requires the version from the unfinished update")
		}
		pid = state.RuntimePID
	}
	ctx, cancel := context.WithTimeout(parent, MetadataTimeout)
	defer cancel()
	evidence, err := firmwareModelCatalog.FirmwareRelease(ctx, pid, release.Version)
	if err != nil {
		return fmt.Errorf("verify firmware in Jabra model catalog: %w", err)
	}
	if _, err := decodeOfficialMD5(evidence.MD5Checksum); err != nil {
		return fmt.Errorf("invalid published firmware checksum: %w", err)
	}
	release.OfficialMD5 = evidence.MD5Checksum
	release.CompatiblePIDs = append([]uint16(nil), evidence.CompatiblePIDs...)
	release.FirmwareProtocol = append([]int(nil), evidence.FirmwareProtocols...)
	return nil
}

// ── USB device enumeration via sysfs ───────────────────────────────────────

type USBDevice struct {
	attachment   *usbAttachment
	SysPath      string
	VendorID     uint16
	ProductID    uint16
	Manufacturer string
	Product      string
	Serial       string
	ViaDongle    bool
	Firmware     string
	Parent       *USBDevice
}

// enumerateUSB walks /sys/bus/usb/devices and returns all devices matching
// the Jabra vendor ID. Pure Go, no cgo, no libusb. Works on any Linux system
// without root.
func enumerateUSB() ([]USBDevice, error) {
	root := "/sys/bus/usb/devices"
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", root, err)
	}

	var devices []USBDevice
	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		vid, err := readHexSysfs(filepath.Join(dir, "idVendor"))
		if err != nil {
			continue // not a device (interface subdir, root hub, etc.)
		}
		if vid != JabraVendorID {
			continue
		}
		pid, err := readHexSysfs(filepath.Join(dir, "idProduct"))
		if err != nil {
			continue
		}
		dev := USBDevice{
			SysPath:      dir,
			VendorID:     vid,
			ProductID:    pid,
			Manufacturer: readTextSysfs(filepath.Join(dir, "manufacturer")),
			Product:      readTextSysfs(filepath.Join(dir, "product")),
			Serial:       readTextSysfs(filepath.Join(dir, "serial")),
		}
		devices = append(devices, dev)
	}
	return devices, nil
}

func readHexSysfs(path string) (uint16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 16, 16)
	if err != nil {
		return 0, err
	}
	return uint16(n), nil
}

func readTextSysfs(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ── Firmware metadata fetch ────────────────────────────────────────────────

// fetchFirmwareInfo queries Jabra's public firmware API for the given product
// and returns the parsed response. VariantType is ignored server-side for
// most products, so we pass empty string.
func fetchFirmwareInfo(pid uint16) (*Firmware, error) {
	return fetchFirmwareInfoContext(context.Background(), pid)
}

func fetchFirmwareInfoContext(ctx context.Context, pid uint16) (*Firmware, error) {
	state, recovery, err := sitelRecoveryForPID(pid)
	if err != nil {
		return nil, err
	}
	if recovery {
		pid = state.RuntimePID
	}
	url := fmt.Sprintf("%s/%x?VendorId=%04x&VariantType=", MetadataBaseURL, pid, JabraVendorID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/xml")

	client := &http.Client{Timeout: MetadataTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http get: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("no firmware catalog entry for product 0x%04x (Jabra does not have metadata for this PID)", pid)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("metadata HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	var fw Firmware
	if err := xml.Unmarshal(body, &fw); err != nil {
		return nil, fmt.Errorf("parse xml: %w (first 200 bytes: %q)", err, trim(body, 200))
	}

	// Sort releases newest-first by version string (semver-ish, decent enough).
	sort.SliceStable(fw.Releases, func(i, j int) bool {
		return compareVersions(fw.Releases[i].Version, fw.Releases[j].Version) > 0
	})
	if recovery {
		for _, release := range fw.Releases {
			if release.Version == state.FirmwareVersion {
				fw.Releases = []Release{release}
				return &fw, nil
			}
		}
		return nil, fmt.Errorf("unfinished firmware version %s is no longer published; keep the original archive for recovery", state.FirmwareVersion)
	}
	return &fw, nil
}

// LatestForPID returns the latest published firmware, or the exact unfinished
// release when the device is in bootloader recovery mode.
func LatestForPID(pid uint16) (LatestInfo, error) {
	info, err := fetchFirmwareInfo(pid)
	if err != nil {
		return LatestInfo{}, err
	}
	if len(info.Releases) == 0 {
		return LatestInfo{}, fmt.Errorf("no firmware releases for PID 0x%04x", pid)
	}
	latest := info.Releases[0]
	return LatestInfo{
		DeviceName:  info.DeviceName,
		ProductID:   pid,
		Version:     latest.Version,
		ReleaseDate: latest.ReleaseDate,
		FileName:    latest.FileName,
		FileSize:    latest.FileSize,
	}, nil
}

// FirmwareDiagnostic verifies metadata and, if already downloaded, the exact
// published file. It never downloads a package or opens a hardware device.
type FirmwareDiagnostic struct {
	Latest            LatestInfo
	Protocols         []int
	ChecksumPublished bool
	Cached            bool
	ChecksumMatches   bool
	NativeLayout      bool
	Stage             string
}

func DiagnoseFirmware(ctx context.Context, pid uint16, cacheDir string) (FirmwareDiagnostic, error) {
	result := FirmwareDiagnostic{Stage: "metadata"}
	metadata, err := fetchFirmwareInfoContext(ctx, pid)
	if err != nil {
		return result, err
	}
	if len(metadata.Releases) == 0 {
		return result, errors.New("no published firmware")
	}
	release := metadata.Releases[0]
	result.Latest = LatestInfo{ProductID: pid, Version: release.Version, FileName: release.FileName, FileSize: release.FileSize}
	result.Stage = "published checksum"
	if err := addOfficialReleaseEvidenceContext(ctx, pid, &release); err != nil {
		return result, err
	}
	result.ChecksumPublished = true
	result.Protocols = append([]int(nil), release.FirmwareProtocol...)
	name := filepath.Base(release.FileName)
	if name == "." || name == "" || name == string(filepath.Separator) {
		return result, errors.New("invalid catalog filename")
	}
	path := filepath.Join(cacheDir, name)
	result.Stage = "cached file"
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		result.Stage = "not downloaded"
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if !info.Mode().IsRegular() {
		return result, errors.New("cached firmware is not a regular file")
	}
	result.Cached = true
	if info.Size() > 64<<20 {
		result.Stage = "file exceeds diagnostic size budget"
		return result, nil
	}
	if info.Size() <= 0 || info.Size() > MaxFirmwareSize {
		return result, errors.New("cached firmware has invalid size")
	}
	digest, err := firmwareFileMD5(path)
	if err != nil {
		return result, err
	}
	if digest != release.OfficialMD5 {
		return result, errors.New("cached firmware checksum mismatch")
	}
	result.ChecksumMatches = true
	result.Stage = "native layout"
	for _, protocol := range result.Protocols {
		if (protocol == 10 || protocol == 13) && NativeFirmwareProtocolSupported(pid, protocol) {
			_, err := loadPanaCast50Archive(path)
			result.NativeLayout = err == nil
			break
		}
		if protocol == 11 && NativeFirmwareProtocolSupported(pid, protocol) {
			_, err := loadUVCCameraArchive(path)
			result.NativeLayout = err == nil
			break
		}
		if protocol == 12 && NativeFirmwareProtocolSupported(pid, protocol) {
			_, err := loadSitelOTAArchive(path)
			result.NativeLayout = err == nil
			break
		}
		if protocol == 5 && NativeFirmwareProtocolSupported(pid, protocol) {
			_, err := loadConexantImage(path)
			result.NativeLayout = err == nil
			break
		}
		if protocol == 1 && NativeFirmwareProtocolSupported(pid, protocol) {
			_, err := loadJabraDFUImage(path)
			result.NativeLayout = err == nil
			break
		}
		if protocol == 7 {
			result.NativeLayout = validateCSRInstallArchive(path, protocol) == nil
			break
		}
		if protocol == 16 || protocol == 17 {
			result.NativeLayout = validateExtendedCSRArchive(path) == nil
			break
		}
		if protocol == 4 && NativeFirmwareProtocolSupported(pid, protocol) {
			if _, dect := sitelDECTProfileForPID(pid); dect {
				_, err := loadSitelDECTArchive(path)
				result.NativeLayout = err == nil
			} else {
				_, _, err := loadSitelImages(path)
				result.NativeLayout = err == nil
			}
			break
		}
	}
	result.Stage = "complete"
	return result, nil
}

// DownloadLatest downloads the latest firmware file without installing it.
func DownloadLatest(pid uint16, outDir string) (DownloadResult, error) {
	return downloadLatest(pid, outDir, os.Stderr)
}

// DownloadLatestQuiet preserves validation without printing over a TUI frame.
func DownloadLatestQuiet(pid uint16, outDir string) (DownloadResult, error) {
	return downloadLatest(pid, outDir, io.Discard)
}

func downloadLatest(pid uint16, outDir string, output io.Writer) (DownloadResult, error) {
	info, err := fetchFirmwareInfo(pid)
	if err != nil {
		return DownloadResult{}, err
	}
	if len(info.Releases) == 0 {
		return DownloadResult{}, fmt.Errorf("no firmware releases for PID 0x%04x", pid)
	}
	latest := info.Releases[0]
	if err := addOfficialReleaseEvidence(pid, &latest); err != nil {
		return DownloadResult{}, err
	}
	filePath, err := downloadFirmwareWithOutput(latest, outDir, output)
	if err != nil {
		return DownloadResult{}, err
	}
	if err := verifyRecoveryDownload(pid, filePath); err != nil {
		return DownloadResult{}, err
	}
	format, err := detectFormat(filePath)
	if err != nil {
		return DownloadResult{}, err
	}
	return DownloadResult{Path: filePath, Version: latest.Version, Format: format.String()}, nil
}

// compareVersions does component-wise numeric semver compare. Avoids the
// classic "1.10.0 < 1.2.0" string-sort bug.
func compareVersions(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		na, _ := strconv.Atoi(pa[i])
		nb, _ := strconv.Atoi(pb[i])
		if na != nb {
			if na < nb {
				return -1
			}
			return 1
		}
	}
	return len(pa) - len(pb)
}

func trim(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n])
}

// ── Firmware download ──────────────────────────────────────────────────────

// downloadFirmware streams a release's DownloadUrl to a local file. Supports
// HTTP Range but we just do a single GET here — most firmware files are
// <5 MB and complete in a few seconds even on slow links.
func downloadFirmware(rel Release, outDir string) (string, error) {
	return downloadFirmwareWithOutput(rel, outDir, os.Stderr)
}

func downloadFirmwareWithOutput(rel Release, outDir string, output io.Writer) (string, error) {
	if rel.DownloadURL == "" {
		return "", errors.New("release has empty DownloadUrl")
	}
	if _, err := decodeOfficialMD5(rel.OfficialMD5); err != nil {
		return "", fmt.Errorf("release has no valid official checksum: %w", err)
	}
	url := DownloadBaseURL + rel.DownloadURL

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", UserAgent)

	client := &http.Client{Timeout: DownloadTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("http get: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download HTTP %d", resp.StatusCode)
	}

	// Ensure output directory exists. Name file after the server-side filename
	// if available, else synthesize from version.
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir: %w", err)
	}
	name := strings.TrimSpace(rel.FileName)
	if name == "" {
		name = fmt.Sprintf("firmware-%s.bin", rel.Version)
	}
	name = filepath.Base(name)
	if name == "." || name == string(filepath.Separator) {
		return "", errors.New("release has an invalid FileName")
	}
	outPath := filepath.Join(outDir, name)

	if resp.ContentLength > MaxFirmwareSize {
		return "", fmt.Errorf("firmware is too large: %d bytes", resp.ContentLength)
	}
	f, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			if cachedErr := validateCachedFirmware(outPath, rel, resp.ContentLength); cachedErr != nil {
				return "", fmt.Errorf("existing firmware file is not reusable: %w", cachedErr)
			}
			if _, err := fmt.Fprintf(output, "[jabridge firmware] using existing verified file %s\n", outPath); err != nil {
				return "", err
			}
			return outPath, nil
		}
		return "", fmt.Errorf("create without overwrite: %w", err)
	}
	complete := false
	defer func() {
		_ = f.Close()
		if !complete {
			_ = os.Remove(outPath)
		}
	}()

	digest := md5.New() // #nosec G401 -- compared with Jabra's published release checksum.
	written, err := io.Copy(io.MultiWriter(f, digest), io.LimitReader(resp.Body, MaxFirmwareSize+1))
	if err != nil {
		return "", fmt.Errorf("copy: %w", err)
	}
	if written > MaxFirmwareSize {
		return "", fmt.Errorf("firmware exceeded %d bytes", MaxFirmwareSize)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close: %w", err)
	}
	actualMD5 := base64.StdEncoding.EncodeToString(digest.Sum(nil))
	if actualMD5 != rel.OfficialMD5 {
		return "", fmt.Errorf("downloaded firmware checksum %s does not match Jabra's published checksum", actualMD5)
	}
	complete = true
	if _, err := fmt.Fprintf(output, "[jabridge firmware] downloaded %d bytes → %s\n", written, outPath); err != nil {
		return "", err
	}
	if _, err := fmt.Fprintln(output, "[jabridge firmware] official release checksum verified"); err != nil {
		return "", err
	}
	return outPath, nil
}

func validateCachedFirmware(path string, release Release, expectedSize int64) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() <= 0 || info.Size() > MaxFirmwareSize {
		return fmt.Errorf("invalid file size %d", info.Size())
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return fmt.Errorf("size %d does not match server size %d", info.Size(), expectedSize)
	}
	if release.OfficialMD5 != "" {
		actualMD5, err := firmwareFileMD5(path)
		if err != nil {
			return err
		}
		if actualMD5 != release.OfficialMD5 {
			return errors.New("cached file does not match Jabra's published checksum")
		}
	}
	format, err := detectFormat(path)
	if err != nil {
		return fmt.Errorf("detect format: %w", err)
	}
	if format == FormatUnknown {
		return errors.New("unknown firmware format")
	}
	if format == FormatGnVArchive {
		manifest, err := parseFirmwareManifest(path)
		if err != nil {
			return err
		}
		if release.Version != "" && manifest.Version != release.Version {
			return fmt.Errorf("archive version %q does not match requested %q", manifest.Version, release.Version)
		}
	}
	return nil
}

func decodeOfficialMD5(value string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, err
	}
	if len(decoded) != md5.Size {
		return nil, fmt.Errorf("decoded length is %d, want %d", len(decoded), md5.Size)
	}
	return decoded, nil
}

func firmwareFileMD5(path string) (string, error) {
	file, info, err := openFirmwareRead(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	digest := md5.New() // #nosec G401 -- compared with Jabra's published release checksum.
	written, err := io.Copy(digest, io.LimitReader(file, MaxFirmwareSize+1))
	if err != nil {
		return "", err
	}
	if written != info.Size() {
		return "", errors.New("firmware changed while hashing")
	}
	return base64.StdEncoding.EncodeToString(digest.Sum(nil)), nil
}

// ── Firmware format detection by magic bytes ──────────────────────────────

type FirmwareFormat int

const (
	FormatUnknown FirmwareFormat = iota
	FormatCSRDFU2
	FormatUSBDFU11
	FormatDfuSeSTM
	FormatGnVArchive // ZIP + info.xml with <buildVector> — Jabra's proprietary CSR-on-ZIP
	FormatPlainZIP
)

func (f FirmwareFormat) String() string {
	switch f {
	case FormatCSRDFU2:
		return "CSR DFU2 firmware"
	case FormatUSBDFU11:
		return "USB DFU-1.1 (standard — compatible with dfu-util)"
	case FormatDfuSeSTM:
		return "DfuSe (STMicro extended DFU — dfu-util with --alt)"
	case FormatGnVArchive:
		return "Jabra firmware archive"
	case FormatPlainZIP:
		return "plain ZIP (unknown contents)"
	}
	return "unknown"
}

// detectFormat reads the first and last bytes of a firmware file to identify
// its format. Based on magic-byte knowledge extracted from jfwu's strings and
// the downloaded BIZ 2400 II sample.
func detectFormat(path string) (FirmwareFormat, error) {
	f, err := os.Open(path)
	if err != nil {
		return FormatUnknown, err
	}
	defer func() { _ = f.Close() }()

	head := make([]byte, 16)
	if _, err := io.ReadFull(f, head); err != nil {
		return FormatUnknown, err
	}

	switch {
	case string(head[:8]) == "CSR-dfu2":
		return FormatCSRDFU2, nil
	case string(head[:5]) == "DfuSe":
		return FormatDfuSeSTM, nil
	case head[0] == 'P' && head[1] == 'K':
		// ZIP — check whether it contains info.xml with <buildVector>.
		// If so, it's a Jabra GnV archive (the proprietary CSR-on-ZIP format).
		if isGnVArchive(path) {
			return FormatGnVArchive, nil
		}
		return FormatPlainZIP, nil
	}

	// Standard USB DFU-1.1 files have the suffix signature "UFD" in the last
	// 16 bytes (DFU suffix struct). Check by reading the tail.
	stat, _ := f.Stat()
	if stat.Size() >= 16 {
		tail := make([]byte, 16)
		if _, err := f.ReadAt(tail, stat.Size()-16); err == nil {
			// DFU suffix: ...DFUxxxxUFD + 4 bytes CRC (dwCRC)
			if tail[8] == 'U' && tail[9] == 'F' && tail[10] == 'D' {
				return FormatUSBDFU11, nil
			}
		}
	}

	return FormatUnknown, nil
}

// isGnVArchive cheaply checks whether a ZIP contains info.xml with a
// <buildVector> root element. Doesn't fully parse — just a format sniff.
func isGnVArchive(path string) bool {
	r, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	for _, f := range r.File {
		if filepath.Base(f.Name) == "info.xml" {
			rc, err := f.Open()
			if err != nil {
				return false
			}
			head := make([]byte, 256)
			n, _ := io.ReadFull(rc, head)
			_ = rc.Close()
			return strings.Contains(string(head[:n]), "<buildVector")
		}
	}
	return false
}

// ── GnV archive manifest parsing ───────────────────────────────────────────

type BuildVector struct {
	XMLName                      xml.Name  `xml:"buildVector"`
	Version                      string    `xml:"version,attr"`
	ProductName                  string    `xml:"productName,attr"`
	ReleaseDate                  string    `xml:"releaseDate,attr"`
	PartialUploadAllowed         string    `xml:"partialUploadAllowed"`
	MaxPreloadCount              int       `xml:"maxPreloadCount"`
	MaxBlePreloadCount           int       `xml:"maxBlePreloadCount"`
	MinFirmwareUpdaterAppVersion string    `xml:"minFirmwareUpdaterAppVersion"`
	TargetUSBPIDs                []string  `xml:"targetUsbPids>usbPid"`
	Files                        []GnVFile `xml:"files>file"`
}

type GnVFile struct {
	Name             string `xml:"name,attr"`
	Content          string `xml:"content"`
	Version          string `xml:"version"`
	Target           string `xml:"target"`
	Subtarget        string `xml:"subtarget"`
	Partition        int    `xml:"partition"`
	CRC              string `xml:"crc"`
	SitelHidTargetID string `xml:"sitelHidTargetId"`
	GNPAddress       string `xml:"gnpAddress"`
	UpdateOrder      int    `xml:"updateOrder"`
	RegionID         string `xml:"regionId"`
	Language         struct {
		ID   string `xml:"id,attr"`
		Name string `xml:",chardata"`
	} `xml:"language"`
}

func parseFirmwareManifest(path string) (*BuildVector, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
	}
	defer func() { _ = r.Close() }()
	return parseFirmwareManifestFiles(r.File)
}

func parseFirmwareManifestAt(reader io.ReaderAt, size int64) (*BuildVector, error) {
	r, err := zip.NewReader(reader, size)
	if err != nil {
		return nil, err
	}
	return parseFirmwareManifestFiles(r.File)
}

func parseFirmwareManifestFiles(files []*zip.File) (*BuildVector, error) {
	manifestCount := 0
	for _, file := range files {
		if filepath.Base(file.Name) == "info.xml" {
			manifestCount++
		}
	}
	if manifestCount != 1 {
		return nil, errors.New("archive needs exactly one info.xml")
	}
	for _, file := range files {
		if filepath.Base(file.Name) != "info.xml" {
			continue
		}
		if file.UncompressedSize64 > uint64(MaxFirmwareManifestSize) {
			return nil, fmt.Errorf("info.xml is too large: %d bytes", file.UncompressedSize64)
		}
		reader, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("open info.xml: %w", err)
		}
		data, readErr := io.ReadAll(io.LimitReader(reader, MaxFirmwareManifestSize+1))
		closeErr := reader.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read info.xml: %w", readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close info.xml: %w", closeErr)
		}
		if int64(len(data)) > MaxFirmwareManifestSize {
			return nil, fmt.Errorf("info.xml exceeds %d bytes", MaxFirmwareManifestSize)
		}
		var manifest BuildVector
		if err := xml.Unmarshal(data, &manifest); err != nil {
			return nil, fmt.Errorf("parse info.xml: %w", err)
		}
		return &manifest, nil
	}
	return nil, errors.New("info.xml not found in archive")
}

// parseGnVArchive opens a GnV archive ZIP, extracts info.xml, parses it, and
// returns the manifest plus a map of file-name → decompressed bytes.
func parseGnVArchive(path string) (*BuildVector, map[string][]byte, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open zip: %w", err)
	}
	defer func() { _ = r.Close() }()

	contents := make(map[string][]byte, len(r.File))
	var infoXML []byte
	var expandedSize int64
	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if _, exists := contents[filepath.Base(f.Name)]; exists {
			return nil, nil, errors.New("ambiguous duplicate archive member name")
		}
		if f.UncompressedSize64 > uint64(MaxExpandedArchiveSize) ||
			expandedSize > MaxExpandedArchiveSize-int64(f.UncompressedSize64) {
			return nil, nil, fmt.Errorf("expanded firmware archive exceeds %d bytes", MaxExpandedArchiveSize)
		}
		expandedSize += int64(f.UncompressedSize64)
		rc, err := f.Open()
		if err != nil {
			return nil, nil, fmt.Errorf("open %s: %w", f.Name, err)
		}
		data, err := io.ReadAll(io.LimitReader(rc, int64(f.UncompressedSize64)+1))
		closeErr := rc.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", f.Name, err)
		}
		if closeErr != nil {
			return nil, nil, fmt.Errorf("close %s: %w", f.Name, closeErr)
		}
		contents[filepath.Base(f.Name)] = data
		if filepath.Base(f.Name) == "info.xml" {
			infoXML = data
		}
	}
	if infoXML == nil {
		return nil, nil, errors.New("info.xml not found in archive")
	}

	var bv BuildVector
	if err := xml.Unmarshal(infoXML, &bv); err != nil {
		return nil, nil, fmt.Errorf("parse info.xml: %w", err)
	}
	return &bv, contents, nil
}

func parseTargetPIDs(values []string) ([]uint16, error) {
	pids := make([]uint16, 0, len(values))
	seen := make(map[uint16]struct{}, len(values))
	for _, raw := range values {
		value := strings.TrimSpace(strings.ToLower(raw))
		value = strings.TrimPrefix(value, "0x")
		if value == "" {
			continue
		}
		parsed, err := strconv.ParseUint(value, 16, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid target USB PID %q: %w", raw, err)
		}
		pid := uint16(parsed)
		if _, duplicate := seen[pid]; duplicate {
			continue
		}
		seen[pid] = struct{}{}
		pids = append(pids, pid)
	}
	if len(pids) == 0 {
		return nil, errors.New("firmware manifest has no target USB PID")
	}
	return pids, nil
}

func validateAttachedFirmwareTarget(path string) error {
	manifest, err := parseFirmwareManifest(path)
	if err != nil {
		return fmt.Errorf("read firmware manifest: %w", err)
	}
	targets, err := parseTargetPIDs(manifest.TargetUSBPIDs)
	if err != nil {
		return err
	}
	devices, err := enumerateFirmwareTargets()
	if err != nil {
		return fmt.Errorf("enumerate Jabra devices: %w", err)
	}
	checksum, err := firmwareFileMD5(path)
	if err != nil {
		return fmt.Errorf("hash firmware: %w", err)
	}

	var catalogErrors []string
	for _, device := range devices {
		if device.VendorID != JabraVendorID {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), MetadataTimeout)
		evidence, lookupErr := firmwareModelCatalog.FirmwareRelease(ctx, device.ProductID, manifest.Version)
		cancel()
		if lookupErr != nil {
			catalogErrors = append(catalogErrors, fmt.Sprintf("0x%04X: %v", device.ProductID, lookupErr))
			continue
		}
		if firmwareReleaseMatchesDevice(checksum, device.ProductID, evidence) {
			fmt.Fprintf(os.Stderr, "[jabridge firmware] official checksum matches attached PID 0x%04X\n", device.ProductID)
			return nil
		}
	}

	targetStrings := make([]string, 0, len(targets))
	for _, target := range targets {
		targetStrings = append(targetStrings, fmt.Sprintf("0x%04X", target))
	}
	attachedStrings := make([]string, 0, len(devices))
	for _, device := range devices {
		attachedStrings = append(attachedStrings, fmt.Sprintf("0x%04X", device.ProductID))
	}
	if len(attachedStrings) == 0 {
		attachedStrings = append(attachedStrings, "none")
	}
	detail := ""
	if len(catalogErrors) > 0 {
		detail = "; catalog check: " + strings.Join(catalogErrors, "; ")
	}
	return fmt.Errorf(
		"firmware %s target %s does not have the published checksum for attached Jabra PID %s%s",
		manifest.Version, strings.Join(targetStrings, ","), strings.Join(attachedStrings, ","), detail,
	)
}

func firmwareReleaseMatchesDevice(checksum string, pid uint16, evidence *modelcatalog.ReleaseEvidence) bool {
	return evidence != nil && checksum != "" && checksum == evidence.MD5Checksum && containsPID(evidence.CompatiblePIDs, pid)
}

func containsPID(values []uint16, wanted uint16) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func firmwareTargetsAttachedDevice(targets []uint16, devices []USBDevice) bool {
	for _, device := range devices {
		for _, target := range targets {
			if device.VendorID == JabraVendorID && device.ProductID == target {
				return true
			}
		}
	}
	return false
}

// Compare declared image checksums independently of the archive's published MD5.
// A local CRC match is not authentication or hardware qualification.
type CRCResult struct {
	FileName      string
	Partition     int
	DeclaredCRC   string
	ComputedCRC32 string
	ComputedCRCC  string
	MatchIEEE     bool
	MatchCastag   bool
	ComputedCSR   string
	MatchCSR      bool
}

func verifyManifestCRCs(bv *BuildVector, contents map[string][]byte) []CRCResult {
	results := make([]CRCResult, 0, len(bv.Files))
	castagnoli := crc32.MakeTable(crc32.Castagnoli)
	for _, f := range bv.Files {
		data, ok := contents[f.Name]
		if !ok {
			results = append(results, CRCResult{FileName: f.Name, Partition: f.Partition, DeclaredCRC: f.CRC})
			continue
		}
		ieee := crc32.ChecksumIEEE(data)
		cast := crc32.Checksum(data, castagnoli)
		csr := csrImageCRC(data)
		declared := strings.ToLower(strings.TrimPrefix(f.CRC, "0x"))
		r := CRCResult{
			FileName:      f.Name,
			Partition:     f.Partition,
			DeclaredCRC:   f.CRC,
			ComputedCRC32: fmt.Sprintf("0x%08x", ieee),
			ComputedCRCC:  fmt.Sprintf("0x%08x", cast),
			MatchIEEE:     fmt.Sprintf("%08x", ieee) == declared,
			MatchCastag:   fmt.Sprintf("%08x", cast) == declared,
			ComputedCSR:   fmt.Sprintf("0x%08x", csr),
			MatchCSR:      fmt.Sprintf("%08x", csr) == declared,
		}
		results = append(results, r)
	}
	return results
}

// ── Jfwu delegation for GnV archives ──────────────────────────────────────

// flashViaJfwu delegates the actual chip-level partition upload to the
// existing jfwu binary. This is the pragmatic path for GnV archives — we
// handle everything around the flash (download, verify, extract) in pure Go
// and only invoke jfwu for the proprietary CSR protocol step.
func flashViaJfwu(archivePath string, extraArgs []string) error {
	if err := requireHardwareWrites(); err != nil {
		return err
	}

	// Vendor binaries are never bundled. Use an explicitly configured path or
	// a binary installed on PATH from an authorized Jabra distribution.
	jfwuBin := os.Getenv("JABRIDGE_FIRMWARE_VENDOR_TOOL")
	if jfwuBin == "" {
		found, err := exec.LookPath("jfwu")
		if err != nil {
			return errors.New("jfwu binary not found; set JABRIDGE_FIRMWARE_VENDOR_TOOL to an authorized Jabra updater or install jfwu on PATH")
		}
		jfwuBin = found
	}
	if info, err := os.Stat(jfwuBin); err != nil || info.IsDir() {
		return fmt.Errorf("invalid JABRIDGE_FIRMWARE_VENDOR_TOOL path %q", jfwuBin)
	}

	abs, err := filepath.Abs(archivePath)
	if err != nil {
		return err
	}

	args := append([]string(nil), extraArgs...)
	if format, detectErr := detectFormat(abs); detectErr == nil && format == FormatGnVArchive {
		manifest, parseErr := parseFirmwareManifest(abs)
		if parseErr != nil {
			return parseErr
		}
		pids, parseErr := parseTargetPIDs(manifest.TargetUSBPIDs)
		if parseErr != nil {
			return parseErr
		}
		if len(pids) == 1 {
			args = append(args, "-p", fmt.Sprintf("%04X", pids[0]))
		}
	}
	// Current JabraCLI FWU syntax, confirmed from the official 1.6.48.0
	// AppImage: jfwu [options] -p <PID> -f <firmware.zip>.
	args = append(args, "-f", abs)

	cmd := exec.Command(jfwuBin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()

	fmt.Fprintf(os.Stderr, "[jabridge firmware] exec: %s %s\n", jfwuBin, strings.Join(args, " "))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("jfwu exited non-zero: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[jabridge firmware] jfwu exit=0 — partition upload completed successfully")
	return nil
}

// ── Flash via dfu-util (standard USB DFU path only) ────────────────────────

func flashViaDfuUtil(firmwarePath string) error {
	if err := requireHardwareWrites(); err != nil {
		return err
	}
	dfuBin, err := exec.LookPath("dfu-util")
	if err != nil {
		return errors.New("dfu-util not found in PATH — install with `sudo pacman -S dfu-util` or the apt/dnf equivalent")
	}
	args := []string{
		"-d", fmt.Sprintf("%04x:", JabraVendorID),
		"-D", firmwarePath,
		"-R", // reset device after transfer
	}
	cmd := exec.Command(dfuBin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	fmt.Fprintf(os.Stderr, "[jabridge firmware] exec: %s %s\n", dfuBin, strings.Join(args, " "))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("dfu-util exited non-zero: %w", err)
	}
	// Do NOT claim success unless exit is 0. This is the draft-is-not-send rule.
	fmt.Fprintln(os.Stderr, "[jabridge firmware] dfu-util exit=0 — firmware transfer completed successfully")
	return nil
}

// ── Format-to-flasher dispatch ─────────────────────────────────────────────
//
// Single source of truth for "which backend flashes which firmware format".
// Factored out so the routing table can be unit-tested without touching
// real USB hardware or the external dfu-util / jfwu binaries.

type flashRoute int

const (
	routeNone flashRoute = iota
	routeDfuUtil
	routeJfwu
)

func (r flashRoute) String() string {
	switch r {
	case routeDfuUtil:
		return "dfu-util"
	case routeJfwu:
		return "jfwu"
	}
	return "none"
}

// routeFor returns the flasher that should handle a given firmware format.
// USB DFU-1.1 → dfu-util (fully open source, no proprietary binary). Every
// other known format routes through jfwu, which is Jabra's own updater and
// speaks the CSR-dfu2 / GnV / DfuSe protocols natively. Unknown formats
// return routeNone — we refuse to flash what we can't identify.
func routeFor(format FirmwareFormat) flashRoute {
	switch format {
	case FormatUSBDFU11:
		return routeDfuUtil
	case FormatCSRDFU2, FormatGnVArchive, FormatDfuSeSTM, FormatPlainZIP:
		return routeJfwu
	}
	return routeNone
}

// flashByFormat is the single entry point used by both `jabridge firmware dev flash` and
// the end-to-end `jabridge firmware dev all` pipeline. It picks the correct backend via
// routeFor and delegates. Error reporting is honest: if no backend handles
// the format, we return an error instead of silently skipping.
func flashByFormat(path string, format FirmwareFormat) error {
	if err := requireHardwareWrites(); err != nil {
		return err
	}
	if format == FormatGnVArchive {
		if err := validateAttachedFirmwareTarget(path); err != nil {
			return err
		}
	}
	route := routeFor(format)
	fmt.Fprintf(os.Stderr, "[jabridge firmware] format=%s → route=%s\n", format.String(), route.String())
	switch route {
	case routeDfuUtil:
		return flashViaDfuUtil(path)
	case routeJfwu:
		return flashViaJfwu(path, nil)
	}
	return fmt.Errorf("no flasher available for format %s — refusing to flash unknown firmware", format.String())
}

// ── CLI ────────────────────────────────────────────────────────────────────

// Run executes the firmware subcommand inside the main Jabridge binary.
func Run(args []string) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(commandFailure); ok {
				if failure.err != nil {
					err = failure.err
				} else {
					err = errors.New(failure.message)
				}
				return
			}
			panic(recovered)
		}
	}()

	if len(args) == 0 {
		cmdStatus()
		return nil
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		switch args[0] {
		case "download", "verify", "install", "manifest":
			usage()
			return nil
		}
	}

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Printf("jabridge firmware %s (%s)\n", buildinfo.Version, buildinfo.Name)
	case "status", "list", "info":
		cmdStatus()
	case "check":
		cmdCheck(args[1:])
	case "download":
		cmdDownload(args[1:])
	case "verify":
		cmdVerify(args[1:])
	case "install":
		cmdInstall(args[1:])
	case "detect":
		cmdDetect(args[1:])
	case "manifest":
		cmdManifest(args[1:])
	case "languages":
		if len(args) != 2 {
			die("usage: jabridge firmware languages FILE")
		}
		languages, err := VoiceLanguages(args[1])
		if err != nil {
			die("voice languages: %v", err)
		}
		for _, language := range languages {
			fmt.Printf("%s (0x%04x)\n", language.Name, language.ID)
		}
	case "-h", "--help", "help":
		usage()

	default:
		usage()
		return fmt.Errorf("unknown firmware command %q", args[0])
	}
	return nil
}

func cmdManifest(args []string) {
	if len(args) < 1 {
		die("usage: jabridge firmware manifest <firmware-file>")
	}
	if format, err := detectFormat(args[0]); err == nil && format == FormatCSRDFU2 {
		printUSBDFUManifest(args[0])
		return
	}
	if manifest, err := parseFirmwareManifest(args[0]); err == nil && isBulkCameraManifest(manifest) {
		archive, err := loadBulkCameraArchive(args[0])
		if err != nil {
			die("camera firmware: %v", err)
		}
		fmt.Printf("Product: %s\nVersion: %s\nCamera package: %d bytes\nPayload and metadata checksums match. No device was changed.\n", archive.Profile.Name, archive.Manifest.Version, archive.Size)
		return
	}
	bv, contents, err := parseGnVArchive(args[0])
	if err != nil {
		die("parse: %v", err)
	}
	fmt.Printf("Product:        %s\n", bv.ProductName)
	fmt.Printf("Version:        %s\n", bv.Version)
	fmt.Printf("Release date:   %s\n", bv.ReleaseDate)
	fmt.Printf("Target USB PID: %s\n", strings.Join(bv.TargetUSBPIDs, ", "))
	fmt.Printf("Min updater:    %s\n", bv.MinFirmwareUpdaterAppVersion)
	fmt.Printf("Partial upload: %s\n", bv.PartialUploadAllowed)
	fmt.Printf("Files (%d):\n", len(bv.Files))
	if isPanaCast50Manifest(bv) {
		archive, err := loadPanaCast50Archive(args[0])
		if err != nil {
			die("PanaCast 50 firmware: %v", err)
		}
		fmt.Printf("PanaCast 50: %s; %d-byte upgrade bundle checked\n", bv.Version, len(archive.Data))
		fmt.Println("Native installation selects the camera's GNP file transfer or USB storage mode. No device was changed.")
		return
	}
	if isUVCCameraManifest(bv) {
		archive, err := loadUVCCameraArchive(args[0])
		if err != nil {
			die("PanaCast 20 firmware: %v", err)
		}
		fmt.Printf("PanaCast 20: main %s, bootloader %s\n", archive.Main.File.Version, archive.Boot.File.Version)
		fmt.Println("The installer selects the required components from the connected camera's version. No device was changed.")
		return
	}
	if isUSBDFUManifest(bv) {
		printUSBDFUManifest(args[0])
		return
	}
	if isSitelOTAManifest(bv) {
		archive, err := loadSitelOTAArchive(args[0])
		if err != nil {
			die("wireless Engage image validation: %v", err)
		}
		fmt.Printf("Wireless Engage: firmware %s, sound prompts %s, region %d\n", bv.Version, archive.Images[1].File.Version, archive.Region)
		fmt.Println("Native installation uses the paired Link 400 or Engage base. The charging cable is not a firmware route. No device was changed.")
		return
	}
	if isSitelDECTManifest(bv) {
		archive, err := loadSitelDECTArchive(args[0])
		if err != nil {
			die("DECT firmware: %v", err)
		}
		fmt.Printf("DECT base: %s; %d ordered components\n", archive.Profile.Name, len(archive.Profile.Targets))
		fmt.Println("Native installation requires the matching base and its docked headset. No device was changed.")
		return
	}
	for _, file := range bv.Files {
		if file.SitelHidTargetID == "" {
			continue
		}
		plan, err := planSitelImages(bv, contents)
		if err != nil {
			die("Sitel image validation: %v", err)
		}
		for _, image := range plan {
			fmt.Printf("  order %d: %s; target ID %s; GNP address %s; %d HEX records verified\n", image.File.UpdateOrder, image.File.Name, image.File.SitelHidTargetID, image.File.GNPAddress, len(image.Segments))
		}
		if _, _, err := loadSitelImages(args[0]); err == nil {
			fmt.Println("Image checks passed. Native Sitel installation and recovery are available for this model. No device was changed.")
		} else {
			fmt.Println("Image checks passed. This Sitel model is not supported by the native installer. No device was changed.")
		}
		return
	}
	if isConexantManifest(bv) {
		image, err := loadConexantImage(args[0])
		if err != nil {
			die("UC Voice firmware: %v", err)
		}
		fmt.Printf("UC Voice: %s %s; %d ordered patch records\n", image.Manifest.ProductName, image.Manifest.Version, len(image.Records))
		fmt.Println("Image checks passed. Native UC Voice installation is available. Real-device installation and recovery still need testing. No device was changed.")
		return
	}
	if isLink390BinaryManifest(bv) {
		image, err := loadLink390CSR7Archive(args[0])
		if err != nil {
			die("Link 390 image validation: %v", err)
		}
		fmt.Printf("Link 390 package: %d bytes; protocol 7 archive layout checked.\n", len(image.Data))
		fmt.Println("Installation is experimental and off by default. Official release and device checks are still required. No device was changed.")
		return
	}
	if isCSR7HeadsetBinaryManifest(bv) {
		image, err := loadCSR7HeadsetArchive(args[0])
		if err != nil {
			die("headset image validation: %v", err)
		}
		fmt.Printf("Single-file headset package: %d bytes; protocol 7 archive layout checked.\n", len(image.Data))
		fmt.Println("Installation is experimental and off by default. Official release and device checks are still required. No device was changed.")
		return
	}
	if isExtendedCSRManifest(bv) {
		if err := validateExtendedCSRArchive(args[0]); err != nil {
			die("extended image validation: %v", err)
		}
		for _, file := range bv.Files {
			data := contents[file.Name]
			chunks, err := otaChunkCountForPayload(len(data), extendedCSRChunkBytes, true)
			if err != nil {
				die("extended image: %v", err)
			}
			fmt.Printf("  partition %d: %s; language %s; %d bytes; %d blocks of at most 52 bytes; computed CRC %08x\n", file.Partition, file.Name, file.Language.ID, len(data), chunks, csrImageCRC(data))
		}
		fmt.Println("Archive layout checked. Installation support still depends on official release metadata and the device protocol. No device was changed.")
		return
	}

	// Sort by partition number for readable display
	files := append([]GnVFile(nil), bv.Files...)
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Partition != files[j].Partition {
			return files[i].Partition < files[j].Partition
		}
		return files[i].Language.ID < files[j].Language.ID
	})
	for _, f := range files {
		size := len(contents[f.Name])
		lang := f.Language.Name
		if lang == "" {
			lang = f.Language.ID
		}
		fmt.Printf("  part %3d  %-60s  %8d B  crc=%s  (%s)\n", f.Partition, f.Name, size, f.CRC, lang)
	}

	// Report actual matches; do not label a checksum mismatch as expected.
	fmt.Println()
	fmt.Println("Image CRC checks (CSR, IEEE and Castagnoli):")
	any := false
	for _, r := range verifyManifestCRCs(bv, contents) {
		if r.MatchIEEE || r.MatchCastag || r.MatchCSR {
			fmt.Printf("  ✓ %s  (%s)\n", r.FileName, crcAlgoName(r))
			any = true
		} else if r.DeclaredCRC != "" {
			fmt.Printf("  FAIL %s: declared image CRC did not match\n", r.FileName)
		}
	}
	if !any {
		fmt.Println("  No declared image CRC matched. Missing CRC metadata is not a verified checksum.")
	}
	fmt.Println("No device was changed. File checks do not prove firmware installation support.")
}

func printUSBDFUManifest(path string) {
	image, err := loadJabraDFUImage(path)
	if err != nil {
		die("USB DFU image validation: %v", err)
	}
	fmt.Printf("USB DFU: %s %s; target 0x%04x; %d payload bytes\n", image.Profile.Name, image.Manifest.Version, image.Profile.DFUPID, len(image.Payload))
	fmt.Println("DFU header, suffix and checksum passed. Official release and device matching are separate checks. No device was changed.")
}

func crcAlgoName(r CRCResult) string {
	if r.MatchCSR {
		return "CSR"
	}
	switch {
	case r.MatchIEEE && r.MatchCastag:
		return "IEEE + Castagnoli"
	case r.MatchIEEE:
		return "IEEE"
	case r.MatchCastag:
		return "Castagnoli"
	}
	return "neither"
}

func usage() {
	fmt.Fprintln(os.Stderr, `jabridge firmware — Jabridge firmware utility (pure Go, no libjabra.so)

Independent community software; not an official Jabra program.

Usage:
  jabridge firmware                  show device and firmware status
  jabridge firmware download         download for the attached device
  jabridge firmware verify FILE      check a file against the device
  jabridge firmware install FILE     run the experimental native installer
  jabridge firmware install FILE --language German

More:
  jabridge firmware download --pid HEX
  jabridge firmware manifest FILE    inspect image metadata without a device
  jabridge firmware languages FILE   list voice languages without a device

Install verifies the file's target and asks the user to type INSTALL. If an
earlier transfer did not finish, running the same command with the exact same
archive enters recovery retry and asks for RECOVER. Changed recovery PIDs are
never guessed.`,
	)
}

func cmdStatus() {
	devs, err := enumerateFirmwareTargets()
	if err != nil {
		die("scan USB devices: %v", err)
	}
	fmt.Printf("jabridge firmware %s\n", buildinfo.Version)
	if len(devs) == 0 {
		fmt.Println("No supported Jabra USB device found.")
		return
	}
	fmt.Printf("%d detected Jabra firmware target(s):\n", len(devs))
	for _, d := range devs {
		name := d.Product
		if name == "" {
			name = "Unknown device"
		}
		fmt.Printf("\n%s\n", name)
		fmt.Printf("  USB:             0b0e:%04x\n", d.ProductID)
		if d.ViaDongle {
			fmt.Println("  Connection:      through dongle")
		}
		installed := "unknown"
		probe := &JabraDevice{
			VendorID:      d.VendorID,
			ProductID:     d.ProductID,
			DeviceName:    name,
			USBDevicePath: d.SysPath,
			SerialNumber:  d.Serial,
			IsDongle:      isDonglePID(d.ProductID),
		}
		if d.ViaDongle && d.Firmware != "" {
			installed = d.Firmware
		} else if !d.ViaDongle {
			if hidrawPath, err := findHidrawForDevice(probe); err == nil {
				probe.HidrawPath = hidrawPath
				if version, err := GetFirmwareVersion(probe); err == nil && version != "" {
					installed = version
				}
			}
		}
		fmt.Printf("  Installed:       %s\n", installed)
		firmware, err := fetchFirmwareInfo(d.ProductID)
		if err != nil || len(firmware.Releases) == 0 {
			fmt.Println("  Latest firmware: unknown")
			continue
		}
		latest := firmware.Releases[0].Version
		fmt.Printf("  Latest firmware: %s\n", latest)
		if installed != "unknown" {
			status := "update available"
			if installed == latest {
				status = "up to date"
			}
			fmt.Printf("  Status:          %s\n", status)
		}
	}
	fmt.Println("\nRead-only check complete. No device was changed.")
}

func connectedDongleChildren(devices []USBDevice) []USBDevice {
	var children []USBDevice
	for _, device := range devices {
		if !isDonglePID(device.ProductID) && !sitelOTAParentPID(device.ProductID) {
			continue
		}
		parent, err := bindUSBDevice(device)
		if err != nil {
			continue
		}
		transport, err := openBoundManagement(parent)
		if err != nil {
			continue
		}
		productID, pidErr := QueryChildProductID(transport, 0x50, 750*time.Millisecond)
		if pidErr != nil || productID == 0 {
			_ = transport.Close()
			continue
		}
		name, nameErr := QueryChildName(transport, 0x51, 750*time.Millisecond)
		if nameErr != nil {
			_ = transport.Close()
			continue
		}
		firmwareVersion, _ := QueryFirmwareVersion(transport, 4, 0x52, 900*time.Millisecond)
		_ = transport.Close()
		if strings.TrimSpace(name) == "" {
			name = fmt.Sprintf("Jabra headset (PID %04x)", productID)
		}
		children = append(children, USBDevice{
			VendorID:  JabraVendorID,
			ProductID: productID,
			Product:   name,
			ViaDongle: true,
			Firmware:  firmwareVersion,
			Parent:    &parent,
		})
	}
	return children
}

func cmdCheck(args []string) {
	if len(args) < 1 {
		die("usage: jabridge firmware check <pid-hex>")
	}
	pid := parsePID(args[0])
	fw, err := fetchFirmwareInfo(pid)
	if err != nil {
		die("fetch: %v", err)
	}
	fmt.Printf("Product: %s (PID 0x%04x)\n", fw.DeviceName, pid)
	fmt.Printf("Status:  %s\n", fw.Status)
	fmt.Printf("Releases (%d):\n", len(fw.Releases))
	for i, r := range fw.Releases {
		marker := "  "
		if i == 0 {
			marker = "→ " // highlight latest
		}
		fmt.Printf("%s%-10s  %s  %s  (%s)\n", marker, r.Version, r.ReleaseDate, r.FileName, r.FileSize)
	}
}

func cmdDownload(args []string) {
	var pid uint16
	havePID := false
	outDir := "./firmware"
	var wantVersion string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--pid":
			if i+1 >= len(args) {
				die("--pid needs a hexadecimal product ID")
			}
			i++
			pid = parsePID(args[i])
			havePID = true
		case "--version":
			if i+1 >= len(args) {
				die("--version needs a firmware version")
			}
			i++
			wantVersion = args[i]
		case "--out":
			if i+1 >= len(args) {
				die("--out needs a directory")
			}
			i++
			outDir = args[i]
		default:
			// Keep the old positional form during the 1.0 preview.
			if !havePID {
				pid = parsePID(args[i])
				havePID = true
			} else if wantVersion == "" {
				wantVersion = args[i]
			} else {
				die("unexpected download argument %q", args[i])
			}
		}
	}
	if !havePID {
		devs, err := enumerateFirmwareTargets()
		if err != nil {
			die("scan USB devices: %v", err)
		}
		switch len(devs) {
		case 0:
			die("no Jabra firmware target found; use --pid HEX for a device that is not attached")
		case 1:
			pid = devs[0].ProductID
		default:
			targets := make([]string, 0, len(devs))
			for _, device := range devs {
				targets = append(targets, fmt.Sprintf("%s (0x%04x)", device.Product, device.ProductID))
			}
			die("more than one firmware target found: %s; choose one with --pid HEX", strings.Join(targets, ", "))
		}
	}

	fw, err := fetchFirmwareInfo(pid)
	if err != nil {
		die("fetch: %v", err)
	}
	if len(fw.Releases) == 0 {
		die("no releases for PID 0x%04x", pid)
	}

	rel := fw.Releases[0] // latest (sorted newest-first)
	if wantVersion != "" {
		found := false
		for _, r := range fw.Releases {
			if r.Version == wantVersion {
				rel = r
				found = true
				break
			}
		}
		if !found {
			die("version %q not found for PID 0x%04x — available: %v", wantVersion, pid, versionsOf(fw.Releases))
		}
	}
	if err := addOfficialReleaseEvidence(pid, &rel); err != nil {
		die("download: %v", err)
	}

	fmt.Fprintf(os.Stderr, "[jabridge firmware] downloading %s %s (%s) from %s\n",
		fw.DeviceName, rel.Version, rel.FileSize, DownloadBaseURL+rel.DownloadURL)
	path, err := downloadFirmware(rel, outDir)
	if err != nil {
		die("download: %v", err)
	}
	if err := verifyRecoveryDownload(pid, path); err != nil {
		die("download: %v", err)
	}

	format, _ := detectFormat(path)
	fmt.Printf("Downloaded: %s\n", path)
	fmt.Printf("Format:     %s\n", format.String())
	fmt.Printf("Version:    %s\n", rel.Version)
	fmt.Printf("Released:   %s\n", rel.ReleaseDate)
	fmt.Println("No device was changed.")
}

func enumerateFirmwareTargets() ([]USBDevice, error) {
	devices, err := enumerateUSB()
	if err != nil {
		return nil, err
	}
	devices = usableFirmwareDevices(devices)
	return append(devices, connectedDongleChildren(devices)...), nil
}

func usableFirmwareDevices(devices []USBDevice) []USBDevice {
	result := make([]USBDevice, 0, len(devices))
	for _, device := range devices {
		name := strings.ToLower(device.Product)
		accessory := strings.Contains(name, "deskstand") || strings.Contains(name, "desk stand") ||
			strings.Contains(name, "charger") || strings.Contains(name, "cradle")
		// The Evolve2 Deskstand has its own Sitel firmware profile, so keep
		// accessories that a native installer can update.
		if _, updatable := sitelProfileForPID(device.ProductID); accessory && (device.VendorID != JabraVendorID || !updatable) {
			continue
		}
		result = append(result, device)
	}
	return result
}

func cmdDetect(args []string) {
	if len(args) < 1 {
		die("usage: jabridge firmware detect <file>")
	}
	format, err := detectFormat(args[0])
	if err != nil {
		die("detect: %v", err)
	}
	fmt.Printf("%s: %s\n", args[0], format.String())
}

func cmdInstall(args []string) {
	cmdInstallChecked(args, nil, "")
}

func cmdInstallChecked(args []string, validateTarget func() error, expectedDigest string) {
	cmdInstallForTarget(args, validateTarget, expectedDigest, 0)
}

func cmdInstallForTarget(args []string, validateTarget func() error, expectedDigest string, preferredPID uint16) {
	cmdInstallForSelection(args, validateTarget, expectedDigest, preferredPID, nil)
}

func beginFirmwareInstallHistory(action string, productID uint16, connection string) func(error) {
	event := history.Event{Component: "firmware", Action: action, USBProduct: productID}
	if productID != 0 {
		event.Connection = connection
	}
	return history.Begin(event)
}

func cmdInstallForSelection(args []string, validateTarget func() error, expectedDigest string, preferredPID uint16, wireless *WirelessFirmwareSelection) {
	remaining, language, languageErr := extractCSRLanguageOption(args)
	if languageErr != nil {
		die("voice language: %v", languageErr)
	}
	args = remaining
	args, previewOptions, previewErr := extractEngage75Options(args)
	preview := previewOptions.preview
	if previewErr != nil {
		die("Engage 75 preview: %v", previewErr)
	}
	if preview && (language != 0 || wireless != nil) {
		die("Engage 75 preview requires the original complete archive and direct USB")
	}
	path, accepted, err := parseInstallArgs(args)
	if err != nil {
		die("firmware install: %v", err)
	}
	if !accepted && !term.IsTerminal(int(os.Stdin.Fd())) {
		dieCoded("opt-in-required", "firmware install needs interactive confirmation; run it in a terminal or use %s for deliberate automation", HardwareWriteFlag)
	}
	if language != 0 {
		if wireless != nil {
			die("connect the headset directly by USB to change its voice language")
		}
		if err := installCSRLanguageChecked(path, language, accepted, validateTarget, expectedDigest, preferredPID); err != nil {
			die("voice language: %v", err)
		}
		return
	}
	if previous, err := loadFirmwareRecoveryState(); err == nil && previous.CSRLanguage != nil {
		dieCoded("recovery-required", "unfinished voice language update found; run the original --language command with the same archive to recover")
	}
	lock, err := acquireFirmwareInstallLock()
	if err != nil {
		die("firmware install: %v", err)
	}
	defer func() { _ = lock.Close() }()
	snapshot, err := freezeFirmwareFile(path)
	if err != nil {
		die("firmware snapshot: %v", err)
	}
	defer func() { _ = snapshot.Close() }()
	if expectedDigest != "" && snapshot.digest != expectedDigest {
		dieCoded("identity-changed", "firmware file changed after selection; select it again")
	}
	path = snapshot.path
	if preview {
		if err := installEngage75PreviewChecked(snapshot, accepted, validateTarget, preferredPID, previewOptions.newAttempt); err != nil {
			die("Engage 75 preview: %v", err)
		}
		return
	}
	if validateTarget != nil {
		if err := validateTarget(); err != nil {
			dieCoded("identity-changed", "firmware target changed: %v", err)
		}
	}
	format, err := detectFormat(path)
	if err != nil {
		die("detect: %v", err)
	}
	if format == FormatCSRDFU2 {
		if err := installUSBDFUChecked(snapshot, accepted, validateTarget); err != nil {
			die("USB DFU install: %v", err)
		}
		return
	}
	if format != FormatGnVArchive {
		die("the native installer currently supports only Jabra firmware archives, got %s", format.String())
	}
	manifest, err := parseFirmwareManifest(path)
	if err != nil {
		die("firmware manifest: %v", err)
	}
	if isBulkCameraManifest(manifest) {
		if err := installBulkCameraChecked(snapshot, accepted, validateTarget, preferredPID); err != nil {
			die("camera firmware: %v", err)
		}
		return
	}
	if isUVCCameraManifest(manifest) {
		if err := installUVCCameraChecked(snapshot, accepted, validateTarget, preferredPID); err != nil {
			die("PanaCast 20 firmware: %v", err)
		}
		return
	}
	if isPanaCast50Manifest(manifest) {
		if err := installPanaCast50Checked(snapshot, accepted, validateTarget, preferredPID); err != nil {
			die("PanaCast 50 firmware: %v", err)
		}
		return
	}
	if isSitelOTAManifest(manifest) {
		if err := installSitelOTAChecked(snapshot, accepted, validateTarget, preferredPID, wireless); err != nil {
			die("wireless Engage firmware: %v", err)
		}
		return
	}
	if isSitelDECTManifest(manifest) {
		if err := installSitelDECTChecked(snapshot, accepted, validateTarget, preferredPID); err != nil {
			die("DECT firmware: %v", err)
		}
		return
	}
	if isConexantManifest(manifest) {
		if err := installConexantChecked(snapshot, accepted, validateTarget, preferredPID); err != nil {
			die("UC Voice firmware: %v", err)
		}
		return
	}
	if isSitelManifest(manifest) {
		if err := installSitelChecked(snapshot, accepted, validateTarget, preferredPID); err != nil {
			die("Sitel firmware: %v", err)
		}
		return
	}
	if isUSBDFUManifest(manifest) {
		if err := installUSBDFUChecked(snapshot, accepted, validateTarget); err != nil {
			die("USB DFU install: %v", err)
		}
		return
	}
	devices, err := enumerateBoundUSB()
	if err != nil {
		die("firmware devices: %v", err)
	}
	device, protocol, err := selectCSRInstallTarget(devices, preferredPID, func(device USBDevice) (int, error) { return validatedCSRProtocol(path, device) })
	if err != nil {
		die("firmware target: %v", err)
	}
	finishInstall := beginFirmwareInstallHistory("firmware-install", device.ProductID, "usb")
	defer func() {
		if value := recover(); value != nil {
			if failure, ok := value.(commandFailure); ok {
				if failure.err != nil {
					finishInstall(failure.err)
				} else {
					finishInstall(errors.New(failure.message))
				}
				panic(value)
			}
			finishInstall(history.ErrPanic)
			panic(value)
		}
		finishInstall(nil)
	}()
	if err := checkLink390FirmwareTarget(protocol, manifest, device.ProductID); err != nil {
		die("firmware support: %v", err)
	}
	if err := checkCSR7HeadsetFirmwareTarget(protocol, manifest, device.ProductID); err != nil {
		die("firmware support: %v", err)
	}
	err = validateCSRInstallArchive(path, protocol)
	if err != nil {
		die("firmware image checks: %v", err)
	}
	transfer, err := prepareFirmwareTransfer(path, manifest)
	if err != nil {
		die("firmware recovery state: %v", err)
	}
	port := filepath.Base(device.SysPath)
	previous, previousErr := loadFirmwareRecoveryState()
	if previousErr == nil && previous.USBPort != "" && previous.USBPort != port {
		dieCoded("recovery-required", "reconnect the device to its original USB port for recovery")
	}
	if transfer.Recovery && previousErr == nil && previous.Phase == csrOTACommitting && protocol == 7 && !isLink390BinaryManifest(manifest) && !isCSR7HeadsetBinaryManifest(manifest) {
		if validateTarget != nil {
			if err := validateTarget(); err != nil {
				dieCoded("identity-changed", "firmware target changed: %v", err)
			}
		}
		// A commit may already have taken effect. Check before replaying it.
		fingerprint := ""
		if device.attachment != nil {
			fingerprint = device.attachment.fingerprint
		}
		installed, err := confirmCSRCommitRecord(previous, fingerprint, func() (string, error) {
			return readBoundFirmwareVersion(device, csrOTAAddress(device), 2*time.Second)
		}, manifest.Version)
		if err != nil {
			die("firmware check: %v", err)
		}
		if installed {
			if err := clearFirmwareRecoveryState(); err != nil {
				die("firmware %s is installed but recovery state cleanup failed: %v", manifest.Version, err)
			}
			fmt.Printf("Firmware %s is installed. The earlier commit is confirmed and nothing was rewritten.\n", manifest.Version)
			return
		}
		fmt.Fprintln(os.Stderr, "The earlier commit did not take effect. Recovery will replay the same archive.")
	}
	transfer.State.USBPort = port
	confirmation := "INSTALL"
	if transfer.Recovery {
		confirmation = "RECOVER"
	}
	if !accepted {
		fmt.Fprintf(os.Stderr, "Firmware: %s %s\n", manifest.ProductName, manifest.Version)
		fmt.Fprintf(os.Stderr, "Target PID: %s\n", strings.Join(manifest.TargetUSBPIDs, ", "))
		if transfer.Recovery {
			if (isLink390CSR7Recovery(previous) && previous.Phase == csr7Committing) || previous.Phase == csr7HeadsetCommitting {
				fmt.Fprintln(os.Stderr, "An earlier firmware commit is unconfirmed. Recovery will only read and check the installed version.")
			} else {
				fmt.Fprintln(os.Stderr, "Unfinished transfer found. Recovery will replay the same archive.")
			}
		}
		if !confirmFirmwareAction(os.Stdin, os.Stderr, confirmation) {
			dieCoded("cancelled", "firmware install cancelled")
		}
	}
	if validateTarget != nil {
		if err := validateTarget(); err != nil {
			dieCoded("identity-changed", "firmware target changed: %v", err)
		}
	}
	fmt.Fprintln(os.Stderr, "WARNING: experimental firmware transfer accepted by the user.")
	commandLineRiskAccepted.Store(true)
	defer commandLineRiskAccepted.Store(false)
	begin := func() error { return saveFirmwareRecoveryState(transfer.State) }
	if protocol == 7 && isLink390BinaryManifest(manifest) {
		err = flashBoundLink390CSR7(snapshot, device, transfer, previous)
	} else if protocol == 7 && isCSR7HeadsetBinaryManifest(manifest) {
		err = flashBoundCSR7Headset(snapshot, device, transfer, previous)
	} else if protocol == 7 {
		err = flashBoundCSR(snapshot, device, begin, func(attachment string) error {
			transfer.State.Phase = csrOTACommitting
			transfer.State.TargetIdentitySHA256 = attachment
			return saveFirmwareRecoveryState(transfer.State)
		})
	} else {
		err = flashBoundExtendedCSR(snapshot, device, protocol, func(identity csrExtendedIdentity) error {
			fingerprint := extendedRecoveryIdentity(identity)
			if previousErr == nil && ((previous.TargetIdentitySHA256 != "" && previous.TargetIdentitySHA256 != fingerprint) || (previous.Language != 0 && previous.Language != identity.Language) || (previous.Protocol != 0 && previous.Protocol != protocol)) {
				return firmwareHistoryError("identity-changed", errors.New("unfinished firmware transfer belongs to a different device, language or protocol"))
			}
			transfer.State.TargetIdentitySHA256 = fingerprint
			transfer.State.Language = identity.Language
			transfer.State.Protocol = protocol
			return saveFirmwareRecoveryState(transfer.State)
		})
	}
	if err != nil {
		if errors.Is(err, errCSRCommitUnconfirmed) {
			die("firmware %s was written and committed but is not confirmed: %v; the recovery record is kept, so run the same install command again to check the version without rewriting", manifest.Version, err)
		}
		die("firmware transfer stopped: %v", err)
	}
	if err := clearFirmwareRecoveryState(); err != nil {
		die("firmware transfer completed but recovery state cleanup failed: %v", err)
	}
}

// validateNativeCSRArchive rejects other Jabra updater formats before saving
// recovery state or opening a device. Protocol-7 CSR/GNP archives contain
// partitioned .gnv files, per-partition CRCs, and a final partition 254.
// Other firmware protocol families use different payloads and commands.
func validateNativeCSRArchive(path string) error {
	unpacked, err := UnpackGnVArchive(path)
	if err != nil {
		return err
	}
	if _, err := parseVersionTriplet(unpacked.Manifest.Version); err != nil {
		return err
	}
	if len(unpacked.Manifest.Files) == 0 {
		return errors.New("archive has no firmware partitions")
	}
	hasFooter := false
	for _, file := range unpacked.Manifest.Files {
		if !strings.EqualFold(filepath.Ext(file.Name), ".gnv") {
			return fmt.Errorf("payload %q is not a CSR/GNP .gnv partition", file.Name)
		}
		if strings.TrimSpace(file.CRC) == "" {
			return fmt.Errorf("payload %q has no partition CRC", file.Name)
		}
		if file.Partition == 254 {
			hasFooter = true
		}
	}
	if !hasFooter {
		return errors.New("archive has no final partition 254")
	}
	partitions, err := BuildOtaPartitions(unpacked, "0x0409")
	if err != nil {
		return err
	}
	if len(partitions) == 0 {
		return errors.New("archive has no usable CSR/GNP partitions")
	}
	return validateNativeCSRPartitionCRCs(partitions)
}

func validateNativeCSRPartitionCRCs(partitions []OtaPartition) error {
	// The manifest CRCs only catch a corrupt image here; Jabra's updater never
	// reads them. The Speak2 40/55 packages list them with the 16-bit halves
	// swapped, and their footer value matches neither order, so the footer may
	// differ only when every other partition uses the swapped order. Installs
	// still need the official catalog checksum for the whole archive.
	normal, swapped, footerOdd := 0, 0, false
	for _, partition := range partitions {
		crc := csrImageCRC(partition.Data)
		switch {
		case partition.CRC32 == crc:
			normal++
		case partition.CRC32 == crc<<16|crc>>16:
			swapped++
		case partition.ID == 254:
			footerOdd = true
		default:
			return fmt.Errorf("partition %d image CRC does not match the manifest", partition.ID)
		}
	}
	if normal > 0 && swapped > 0 {
		return errors.New("archive mixes normal and byte-swapped partition CRCs")
	}
	if footerOdd && (swapped == 0 || swapped != len(partitions)-1) {
		return errors.New("partition 254 image CRC does not match the manifest")
	}
	return nil
}

func confirmFirmwareAction(reader io.Reader, writer io.Writer, confirmation string) bool {
	if _, err := fmt.Fprintf(writer, "Type %s to start the firmware transfer: ", confirmation); err != nil {
		return false
	}
	scanner := bufio.NewScanner(io.LimitReader(reader, 128))
	return scanner.Scan() && strings.TrimSpace(scanner.Text()) == confirmation
}

func parseInstallArgs(args []string) (path string, accepted bool, err error) {
	for _, argument := range args {
		switch argument {
		case HardwareWriteFlag:
			accepted = true
		case legacyHardwareWriteFlag:
			accepted = true
		default:
			if path != "" {
				return "", false, fmt.Errorf("unexpected argument %q", argument)
			}
			path = argument
		}
	}
	if path == "" {
		return "", false, fmt.Errorf("usage: jabridge firmware install FILE [%s]", HardwareWriteFlag)
	}
	return path, accepted, nil
}

func cmdVerify(args []string) {
	if len(args) < 1 {
		die("usage: jabridge firmware verify <firmware.zip>")
	}
	format, err := detectFormat(args[0])
	if err != nil {
		die("detect: %v", err)
	}
	if format == FormatGnVArchive {
		if manifest, err := parseFirmwareManifest(args[0]); err == nil && isBulkCameraManifest(manifest) {
			if _, err := loadBulkCameraArchive(args[0]); err != nil {
				die("verify camera payload: %v", err)
			}
			if err := validateAttachedFirmwareTarget(args[0]); err != nil {
				die("verify camera: %v", err)
			}
			fmt.Println("Camera payload and official archive checksums match an attached model. No device was changed.")
			return
		}
	}
	if format == FormatCSRDFU2 || format == FormatGnVArchive {
		image, parseErr := loadJabraDFUImage(args[0])
		if parseErr == nil {
			devices, err := enumerateUSB()
			if err != nil {
				die("verify USB target: %v", err)
			}
			device, err := selectUSBDFUTarget(devices, image.Profile)
			if err != nil {
				die("verify USB target: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), MetadataTimeout)
			defer cancel()
			if err := verifyUSBDFURelease(ctx, image, device); err != nil {
				die("verify USB DFU file: %v", err)
			}
			fmt.Println("Official firmware bytes, USB DFU format and attached model match. No device was changed.")
			return
		}
		if format == FormatCSRDFU2 {
			die("verify USB DFU format: %v", parseErr)
		}
	}
	if format != FormatGnVArchive {
		die("verify currently requires a GnV archive, got %s", format.String())
	}
	if err := validateAttachedFirmwareTarget(args[0]); err != nil {
		die("verify: %v", err)
	}
	fmt.Println("Official firmware bytes match an attached Jabra device; no device write was performed.")
}

// ── Helpers ────────────────────────────────────────────────────────────────

func parsePID(s string) uint16 {
	s = strings.TrimPrefix(strings.ToLower(s), "0x")
	n, err := strconv.ParseUint(s, 16, 16)
	if err != nil {
		die("invalid pid hex %q: %v", s, err)
	}
	return uint16(n)
}

func displaySerial(serial string) string {
	if serial == "" {
		return ""
	}
	if os.Getenv("JABRIDGE_FIRMWARE_SHOW_SERIAL") == "1" {
		return serial
	}
	return "<redacted>"
}

func versionsOf(rs []Release) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Version
	}
	return out
}

type commandFailure struct {
	message string
	err     error
}

type wrappedCommandError struct {
	message string
	causes  []error
}

func (e *wrappedCommandError) Error() string   { return e.message }
func (e *wrappedCommandError) Unwrap() []error { return e.causes }

func die(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	var causes []error
	for _, arg := range args {
		if err, ok := arg.(error); ok && err != nil {
			causes = append(causes, err)
		}
	}
	var err error
	if len(causes) > 0 {
		err = &wrappedCommandError{message: msg, causes: causes}
	}
	panic(commandFailure{message: msg, err: err})
}

func dieCoded(code, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	var causes []error
	for _, arg := range args {
		if err, ok := arg.(error); ok && err != nil {
			causes = append(causes, err)
		}
	}
	base := errors.New(msg)
	if len(causes) > 0 {
		base = &wrappedCommandError{message: msg, causes: causes}
	}
	panic(commandFailure{message: msg, err: firmwareHistoryError(code, base)})
}

// flashBoundCSR consumes only sealed bytes and the captured USB attachment.
// It never rediscovers a target by PID after the user's confirmation.
func flashBoundCSR(snapshot *firmwareSnapshot, device USBDevice, begin func() error, commit func(attachment string) error) error {
	if err := requireHardwareWrites(); err != nil {
		return err
	}
	if err := validateUSBDevice(device); err != nil {
		return err
	}
	unpacked, err := UnpackGnVArchive(snapshot.path)
	if err != nil {
		return err
	}
	partitions, err := BuildOtaPartitions(unpacked, "0x0409")
	if err != nil {
		return err
	}
	version, err := parseVersionTriplet(unpacked.Manifest.Version)
	if err != nil {
		return err
	}
	transport, err := openBoundCSR(device)
	if err != nil {
		return err
	}
	defer func() { _ = transport.Close() }()
	if err := begin(); err != nil {
		return err
	}
	address := csrOTAAddress(device)
	opts := DefaultCsrOtaOptions()
	opts.Preload = unpacked.Manifest.MaxPreloadCount
	updater := NewCsrOtaUpdater(transport, opts, transport.reportSize, address, device.ProductID)
	updater.recordCommit = func() error {
		if device.attachment == nil {
			return errors.New("firmware target has no captured attachment")
		}
		return commit(device.attachment.fingerprint)
	}
	updater.verifyReattach = func() error {
		return verifyCSRReattach(device, address, unpacked.Manifest.Version, updater.opts.ReattachWait)
	}
	return updater.FlashAll(partitions, version)
}

// csrOTAAddress is the GNP address that protocol-7 updates and their version
// readback use: the headset itself, or the dongle for Link products.
func csrOTAAddress(device USBDevice) byte {
	if isDonglePID(device.ProductID) {
		return 1
	}
	return 8
}
