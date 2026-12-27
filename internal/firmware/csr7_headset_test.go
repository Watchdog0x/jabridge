package firmware

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// addr8Peer puts the Link 390 test peer (which only answers GNP address 1)
// behind GNP address 8: frames sent to 8 reach it as 1, its replies from 1
// come back as from 8. sentTo8 counts frames the host really addressed to 8.
type addr8Peer struct {
	inner   *csr7Peer
	sentTo8 int
	other   int
}

func (p *addr8Peer) Write(ctx context.Context, raw []byte) error {
	if len(raw) > 1 && raw[1] == 8 {
		p.sentTo8++
		raw = append([]byte(nil), raw...)
		raw[1] = 1
	} else {
		p.other++
	}
	return p.inner.Write(ctx, raw)
}

func (p *addr8Peer) Read(ctx context.Context) ([]byte, error) {
	packet, err := p.inner.Read(ctx)
	if err == nil && len(packet) > 2 && packet[2] == 1 {
		packet = append([]byte(nil), packet...)
		packet[2] = 8
		// ACKs echo the request's destination at byte 6.
		if len(packet) > 6 && packet[4] == 0xca && packet[5] == 0xff && packet[6] == 1 {
			packet[6] = 8
		}
	}
	return packet, err
}

type headsetCSR7Backend struct {
	io            *addr8Peer
	before, after csrExtendedIdentity
	address       byte
}

func (b *headsetCSR7Backend) connection(id csrExtendedIdentity) csrExtendedConnection {
	return csrExtendedConnection{IO: b.io, Identity: id, Address: b.address, ReportSize: 64, Close: func() error { return nil }}
}
func (b *headsetCSR7Backend) Open(ctx context.Context) (csrExtendedConnection, error) {
	return b.connection(b.before), ctx.Err()
}
func (b *headsetCSR7Backend) Reconnect(ctx context.Context, _ csrExtendedIdentity) (csrExtendedConnection, error) {
	return b.connection(b.after), ctx.Err()
}

func headsetFixture(image link390CSR7Image) (*headsetCSR7Backend, USBDevice) {
	before := csrExtendedIdentity{PID: 0x2e58, Port: "isolated-port", Attachment: "old-generation", Serial: "fixture-only", Variant: "0158", Version: "0.0.1", FirmwareProtocols: []byte{7}}
	after := before
	after.Attachment, after.Version = "new-generation", fmt.Sprintf("%d.%d.%d", image.Version[0], image.Version[1], image.Version[2])
	peer := &addr8Peer{inner: &csr7Peer{image: image.Data, version: image.Version}}
	return &headsetCSR7Backend{io: peer, before: before, after: after, address: 8}, USBDevice{VendorID: JabraVendorID, ProductID: 0x2e58}
}

func TestCSR7HeadsetTransferAtAddress8(t *testing.T) {
	_, image := csr7Fixture()
	backend, device := headsetFixture(image)
	var phases []string
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := runCSR7SingleImageUpdate(ctx, backend, image, "", "", func(_ csrExtendedIdentity, phase string) error { phases = append(phases, phase); return nil }, nil, csr7HeadsetTarget(device))
	if err != nil || backend.io.inner.state != 5 || fmt.Sprint(phases) != "[headset-csr7-transferring headset-csr7-committing]" {
		t.Fatalf("err=%v state=%d phases=%v", err, backend.io.inner.state, phases)
	}
	if backend.io.sentTo8 == 0 || backend.io.other != 0 {
		t.Fatalf("frames to 8: %d, elsewhere: %d", backend.io.sentTo8, backend.io.other)
	}
}

func TestCSR7HeadsetConnectionCheck(t *testing.T) {
	_, image := csr7Fixture()
	device := USBDevice{VendorID: JabraVendorID, ProductID: 0x2e58}
	for _, tc := range []struct {
		name string
		edit func(*headsetCSR7Backend)
	}{
		{"address 1", func(b *headsetCSR7Backend) { b.address = 1 }},
		{"other PID", func(b *headsetCSR7Backend) { b.before.PID = 0x2e62 }},
		{"no protocol 7", func(b *headsetCSR7Backend) { b.before.FirmwareProtocols = []byte{16} }},
	} {
		backend, _ := headsetFixture(image)
		tc.edit(backend)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := runCSR7SingleImageUpdate(ctx, backend, image, "", "", func(csrExtendedIdentity, string) error { return nil }, nil, csr7HeadsetTarget(device))
		cancel()
		if err == nil || backend.io.sentTo8+backend.io.other != 0 {
			t.Errorf("%s: err=%v writes=%d", tc.name, err, backend.io.sentTo8+backend.io.other)
		}
	}
}

const performManifestXML = `<buildVector version="2.51.0" productName="Jabra Granite"><maxPreloadCount>10</maxPreloadCount><maxBlePreloadCount>10</maxBlePreloadCount><targetUsbPids><usbPid>0x2e58</usbPid></targetUsbPids><minFirmwareUpdaterAppVersion>5.0.0.0</minFirmwareUpdaterAppVersion><files><file name="update_package_2_51_0_US_EN.bin"><content>firmware</content><version>2.51.0</version><target>headset</target><language id="0x0409">English</language><partition>0</partition></file></files></buildVector>`

func performArchiveFixtureXML(t *testing.T, xml string) string {
	t.Helper()
	return writeFirmwareArchiveFixture(t, xml, map[string][]byte{"update_package_2_51_0_US_EN.bin": make([]byte, 573)})
}

func performArchiveFixture(t *testing.T) string {
	t.Helper()
	return performArchiveFixtureXML(t, performManifestXML)
}

func TestCSR7HeadsetArchiveRoutingAndTargetCheck(t *testing.T) {
	t.Setenv("JABRIDGE_ENABLE_CSR7_HEADSET_FIRMWARE", "")
	path := performArchiveFixture(t)
	manifest, err := parseFirmwareManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if !isCSR7HeadsetBinaryManifest(manifest) || isLink390BinaryManifest(manifest) {
		t.Fatal("Perform package misclassified")
	}
	if _, err := loadCSR7HeadsetArchive(path); err != nil {
		t.Fatal(err)
	}
	if err := validateCSRInstallArchive(path, 7); err != nil {
		t.Fatal(err)
	}
	if err := validateNativeCSRArchive(path); err == nil {
		t.Fatal("the .gnv check accepted a .bin")
	}
	if err := checkLink390FirmwareTarget(7, manifest, 0x2e58); err != nil {
		t.Fatal("Link 390 target check rejected a headset package:", err)
	}
	for _, pid := range []uint16{0x2e58, 0x2e62, 0x2e68} {
		if err := checkCSR7HeadsetFirmwareTarget(7, manifest, pid); err != nil {
			t.Fatalf("Perform PID 0x%04x rejected by default: %v", pid, err)
		}
	}
	if err := checkCSR7HeadsetFirmwareTarget(7, manifest, 0x2e56); err == nil {
		t.Fatal("headset firmware accepted for a Link 390")
	}
	// Hardware write confirmation stays mandatory before flashing.
	t.Setenv(HardwareWriteEnv, "")
	previous := commandLineRiskAccepted.Swap(false)
	defer commandLineRiskAccepted.Store(previous)
	if err := flashBoundCSR7Headset(&firmwareSnapshot{path: path}, USBDevice{VendorID: JabraVendorID, ProductID: 0x2e58}, firmwareTransferPreparation{}, firmwareRecoveryState{}); err == nil || !strings.Contains(err.Error(), HardwareWriteFlag) {
		t.Fatalf("flashBoundCSR7Headset bypassed requireHardwareWrites: %v", err)
	}
	link390 := link390ArchiveFixture(t, nil)
	l390, err := parseFirmwareManifest(link390)
	if err != nil || isCSR7HeadsetBinaryManifest(l390) {
		t.Fatal("Link 390 package taken for a headset package", err)
	}
}

// Loading the state reads every protocol-7 "csr7-" phase as a Link 390
// record and refuses other PIDs, so the headset saves its own phases. Each
// saved headset record must load on the next run.
func TestCSR7HeadsetRecoveryRecordLoads(t *testing.T) {
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
	_, image := csr7Fixture()
	backend, device := headsetFixture(image)
	var loadedPhases []string
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := runCSR7SingleImageUpdate(ctx, backend, image, "", "", func(id csrExtendedIdentity, phase string) error {
		state := csr7CrashState(id, phase)
		state.ProductName, state.FirmwareVersion, state.TargetUSBPIDs, state.RuntimePID = "Jabra Perform 75", "2.51.0", []string{"0x2e58"}, id.PID
		if err := saveFirmwareRecoveryState(state); err != nil {
			return err
		}
		loaded, err := loadFirmwareRecoveryState()
		if err != nil {
			return fmt.Errorf("phase %s: the next run cannot load the record: %w", phase, err)
		}
		if isLink390CSR7Recovery(loaded) {
			return fmt.Errorf("phase %s: record taken for a Link 390 one", phase)
		}
		if err := validCSR7HeadsetRecovery(loaded, device); err != nil {
			return err
		}
		loadedPhases = append(loadedPhases, loaded.Phase)
		return nil
	}, nil, csr7HeadsetTarget(device))
	if err != nil || fmt.Sprint(loadedPhases) != "[headset-csr7-transferring headset-csr7-committing]" {
		t.Fatalf("err=%v phases=%v", err, loadedPhases)
	}
	// A "csr7-" phase with a Perform PID still fails, as a Link 390 record.
	old := csr7CrashState(backend.before, csr7Transferring)
	old.RuntimePID, old.TargetUSBPIDs = 0x2e58, []string{"0x2e58"}
	if err := saveFirmwareRecoveryState(old); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFirmwareRecoveryState(); err == nil {
		t.Fatal("a csr7- record with a Perform PID loads; the Link 390 check changed")
	}
	bad := csr7CrashState(backend.before, csr7HeadsetCommitting)
	bad.RuntimePID = 0x2e99
	if err := saveFirmwareRecoveryState(bad); err == nil {
		if _, err := loadFirmwareRecoveryState(); err == nil {
			t.Fatal("headset record with a PID outside the allowlist loaded")
		}
	}
}

// The generic extended identification drops an endpoint whose voice language
// reads 0. The headset is identified like the Link 390, at address 8.
func TestCSR7HeadsetIdentityAllowsMissingLanguage(t *testing.T) {
	device := USBDevice{VendorID: JabraVendorID, ProductID: 0x2e58, SysPath: "isolated-port", attachment: &usbAttachment{fingerprint: "isolated-generation"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peer := &extendedIdentityPeer{pid: 0x2e58, noLanguage: true, protocol: 7}
	if _, err := identifyExtendedCSRConnection(ctx, peer, device, 64, func() error { return nil }); err == nil {
		t.Fatal("the generic identification accepts language 0 now; this no longer shows the bug")
	}
	peer = &extendedIdentityPeer{pid: 0x2e58, noLanguage: true, protocol: 7}
	connection, err := identifyCSRConnection(ctx, peer, device, 64, func() error { return nil }, true)
	if err != nil {
		t.Fatal(err)
	}
	if connection.Address != 8 || connection.Identity.Language != 0 || peer.destructive != 0 {
		t.Fatal(connection.Address, connection.Identity, peer.destructive)
	}
	if err := validateCSR7HeadsetConnection(device)(connection); err != nil {
		t.Fatal(err)
	}
	link := USBDevice{VendorID: JabraVendorID, ProductID: 0x2e56, SysPath: "isolated-port", attachment: &usbAttachment{fingerprint: "isolated-generation"}}
	peer = &extendedIdentityPeer{pid: 0x2e56, both: true, noLanguage: true, protocol: 7}
	connection, err = identifyCSRConnection(ctx, peer, link, 64, func() error { return nil }, true)
	if err != nil || connection.Address != 1 {
		t.Fatal("Link 390 identification changed:", err, connection.Address)
	}
}

func TestCSR7HeadsetBackendUsesHeadsetOpener(t *testing.T) {
	calls := 0
	backend := &nativeLink390CSR7Backend{device: USBDevice{VendorID: JabraVendorID, ProductID: 0x2e58}, open: func(context.Context, USBDevice) (csrExtendedConnection, error) {
		calls++
		return csrExtendedConnection{}, errors.New("isolated")
	}}
	if _, err := backend.Open(context.Background()); err == nil || calls != 1 {
		t.Fatal("headset opener not used", err, calls)
	}
	// No opener: the Link 390 one runs and refuses a Perform PID before any I/O.
	backend.open = nil
	if _, err := backend.Open(context.Background()); err == nil || !strings.Contains(err.Error(), "not a Link 390") {
		t.Fatal(err)
	}
	if _, err := openCSR7HeadsetConnection(context.Background(), USBDevice{VendorID: JabraVendorID, ProductID: 0x2e56}); err == nil {
		t.Fatal("headset opener accepted a Link 390")
	}
}

// Preflight and the interactive check use the single-file loader, not the
// multi-part (extended) check. A German package shows the difference: the
// extended check takes it, the single-file loader wants one English image.
func TestCSR7HeadsetPreflightUsesSingleFileLoader(t *testing.T) {
	english := performArchiveFixture(t)
	german := performArchiveFixtureXML(t, strings.Replace(performManifestXML, `<language id="0x0409">English</language>`, `<language id="0x0407">German</language>`, 1))
	if err := validateExtendedCSRArchive(german); err != nil {
		t.Fatal("the extended check refuses it now; pick another difference:", err)
	}
	if err := ValidateInstallInput([]string{english}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateInstallInput([]string{german}); err == nil || !strings.Contains(err.Error(), "English") {
		t.Fatal("preflight did not use the single-file loader:", err)
	}
	sys := t.TempDir()
	for name, value := range map[string]string{"busnum": "1\n", "devnum": "2\n"} {
		if err := os.WriteFile(filepath.Join(sys, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	devices := []USBDevice{{VendorID: JabraVendorID, ProductID: 0x2e58, SysPath: sys}}
	if _, err := interactiveInstallBindingForDevices(english, 0x2e58, devices); err != nil {
		t.Fatal(err)
	}
	if _, err := interactiveInstallBindingForDevices(german, 0x2e58, devices); err == nil || !strings.Contains(err.Error(), "English") {
		t.Fatal("interactive check did not use the single-file loader:", err)
	}
}

func TestCSR7HeadsetPIDAllowlist(t *testing.T) {
	for pid, want := range map[uint16]bool{0x2e58: true, 0x2e62: true, 0x2e68: true, 0x2e56: false, 0x2e50: false, 0x2e99: false} {
		if isCSR7HeadsetPID(pid) != want {
			t.Errorf("0x%04x: got %v", pid, !want)
		}
	}
	other := performArchiveFixtureXML(t, strings.Replace(performManifestXML, "0x2e58", "0x2e99", 1))
	manifest, err := parseFirmwareManifest(other)
	if err != nil {
		t.Fatal(err)
	}
	if isCSR7HeadsetBinaryManifest(manifest) {
		t.Fatal("single .bin for an unknown PID taken for a Perform package")
	}
	if err := validateCSRInstallArchive(other, 7); err == nil {
		t.Fatal("single .bin for an unknown PID accepted")
	}
}
