package firmware

import (
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"strings"
	"testing"
	"time"
)

func TestProtocol17SplitArchiveValidationAndPlan(t *testing.T) {
	xmlData, err := os.ReadFile("testdata/evolve3-65-language-info.xml")
	if err != nil {
		t.Fatal(err)
	}
	var manifest BuildVector
	if err := xml.Unmarshal(xmlData, &manifest); err != nil {
		t.Fatal(err)
	}
	contents := map[string][]byte{}
	for i, file := range manifest.Files {
		contents[file.Name] = bytes.Repeat([]byte{byte(i + 1)}, 105)
	}
	path := writeFirmwareArchiveFixture(t, string(xmlData), contents)

	// Bug #5a: validateExtendedCSRArchive must accept distinct tunepack versions
	// (0.2.1 != manifest 1.0.1) alongside main firmware (1.0.1).
	if err := validateExtendedCSRArchive(path); err != nil {
		t.Fatalf("validateExtendedCSRArchive rejected real Protocol 17 split bundle: %v", err)
	}

	// Bug #5b: partition 0 shared between firmware and tunepack must plan cleanly.
	planBoth, err := prepareExtendedCSRPlanWithTunes(&manifest, contents, 17, 0x0409, true, false, "0.1.0")
	if err != nil {
		t.Fatalf("prepareExtendedCSRPlanWithTunes (both changed) failed: %v", err)
	}
	if len(planBoth.Stages) != 2 || planBoth.Stages[0].Kind != "language" || planBoth.Stages[1].Kind != "firmware" {
		t.Fatalf("expected [language, firmware], got %+v", planBoth.Stages)
	}
	langImg := planBoth.Stages[0].Images[0]
	fwImg := planBoth.Stages[1].Images[0]
	if langImg.Version != ([3]byte{0, 2, 1}) || !langImg.SplitLanguage || langImg.Partition != 0 || planBoth.Stages[0].TunesVersion != "0.2.1" {
		t.Fatalf("language image metadata wrong: %+v stage=%+v", langImg, planBoth.Stages[0])
	}
	if fwImg.Version != ([3]byte{1, 0, 1}) || fwImg.SplitLanguage || fwImg.Partition != 0 {
		t.Fatalf("firmware image metadata wrong: %+v", fwImg)
	}

	// JabraCLI 1.7.83.0 tunes comparison: if tunes version already matches 0.2.1
	// and language is unchanged, only queue firmware stage.
	planFWOnly, err := prepareExtendedCSRPlanWithTunes(&manifest, contents, 17, 0x0409, true, false, "0.2.1")
	if err != nil {
		t.Fatalf("prepareExtendedCSRPlanWithTunes (firmware only) failed: %v", err)
	}
	if len(planFWOnly.Stages) != 1 || planFWOnly.Stages[0].Kind != "firmware" {
		t.Fatalf("expected firmware-only stage when tunes already match, got %+v", planFWOnly.Stages)
	}

	// If firmware already matches 1.0.1 but tunes version differs, queue language only.
	planTunesOnly, err := prepareExtendedCSRPlanWithTunes(&manifest, contents, 17, 0x0409, false, false, "0.1.0")
	if err != nil {
		t.Fatalf("prepareExtendedCSRPlanWithTunes (tunes only) failed: %v", err)
	}
	if len(planTunesOnly.Stages) != 1 || planTunesOnly.Stages[0].Kind != "language" {
		t.Fatalf("expected language-only stage when only tunes changed, got %+v", planTunesOnly.Stages)
	}

	// Explicit reinstall when both firmware and tunes match still splits partition 0
	// into two rebooted stages instead of colliding in one stage.
	planReinstall, err := prepareExtendedCSRPlanWithTunes(&manifest, contents, 17, 0x0409, false, false, "0.2.1")
	if err != nil {
		t.Fatalf("prepareExtendedCSRPlanWithTunes (reinstall) failed: %v", err)
	}
	if len(planReinstall.Stages) != 2 || planReinstall.Stages[0].Kind != "language" || planReinstall.Stages[1].Kind != "firmware" {
		t.Fatalf("expected split [language, firmware] reinstall, got %+v", planReinstall.Stages)
	}
}

func TestProtocol17VoiceLanguageSupportsAllTwelveEvolve3PIDs(t *testing.T) {
	allTwelve := []uint16{
		0x2549, 0x254a, 0x254b, // Evolve3 65 Stereo
		0x254c, 0x254d, 0x254e, // Evolve3 65 Mono
		0x254f, 0x2550, 0x2551, // Evolve3 45 Stereo
		0x2552, 0x2553, 0x2554, // Evolve3 45 Mono
	}
	for _, pid := range allTwelve {
		if !VoiceLanguageSupported(pid) {
			t.Fatalf("VoiceLanguageSupported(0x%04x) = false, want true", pid)
		}
	}
	for _, unsupported := range []uint16{0x2e56, 0x253d, 0x1113, 0x24c7} {
		if VoiceLanguageSupported(unsupported) {
			t.Fatalf("VoiceLanguageSupported(0x%04x) = true, want false", unsupported)
		}
	}

	// Verify prepareCSRLanguagePlan works for Evolve3 45 Stereo (0x254f) and Mono (0x2552)
	// as well as Evolve3 65 Mono (0x254c).
	for _, archivePID := range []string{"0x2549", "0x254c", "0x254f", "0x2552"} {
		manifest, contents := languageManifestFixture(t)
		manifest.TargetUSBPIDs = []string{archivePID}
		plan, err := prepareCSRLanguagePlan(manifest, contents, 17, 0x0407)
		if err != nil {
			t.Fatalf("prepareCSRLanguagePlan(%s) failed: %v", archivePID, err)
		}
		if plan.Language != 0x0407 || plan.TuneVersion != ([3]byte{0, 2, 1}) {
			t.Fatalf("unexpected plan for %s: %+v", archivePID, plan)
		}
	}
}

func TestExtendedCSRProtocol17Reads0x74LanguageAndTunesVersion(t *testing.T) {
	peer := &languageIdentityPeer{extendedIdentityPeer: extendedIdentityPeer{pid: 0x254f, protocol: 17}}
	device := USBDevice{VendorID: JabraVendorID, ProductID: 0x254f, SysPath: "isolated-usb", attachment: &usbAttachment{fingerprint: "before"}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	connection, err := identifyExtendedCSRConnection(ctx, peer, device, 64, func() error { return nil })
	if err != nil {
		t.Fatalf("identifyExtendedCSRConnection on Protocol 17 failed: %v", err)
	}
	if connection.Identity.Language != 0x0409 || connection.Identity.TunesVersion != "0.2.1" || peer.legacyReads != 0 {
		t.Fatalf("unexpected Protocol 17 identity: %+v legacyReads=%d", connection.Identity, peer.legacyReads)
	}
}

func TestExtendedCSRProtocol17FailsWhenAfterTunesVersionDisappears(t *testing.T) {
	backend, plan := extendedFixture(true)
	plan.Stages[0].TunesVersion = "0.2.1"
	backend.ids[0].TunesVersion = "0.1.0"
	backend.ids[1].TunesVersion = "" // 2/0x21 failed after language stage
	backend.ids[2].TunesVersion = "0.2.1"
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := runExtendedCSRUpdate(ctx, backend, plan, func(int) error { return nil }, nil)
	if err == nil || !strings.Contains(err.Error(), "tunes version") {
		t.Fatalf("expected tunes version readback error when after.TunesVersion is empty after before was populated, got: %v", err)
	}
}

func TestCSRLanguageMatchesTargetsRejectsMixedAndMismatchedModel(t *testing.T) {
	profile, ok := csr17LanguageProfileForPID(0x2549)
	if !ok {
		t.Fatal("missing Evolve3 65 profile")
	}
	if !profile.matchesTargets([]uint16{0x2549, 0x254a}) {
		t.Fatal("matchesTargets rejected valid Evolve3 65 targets")
	}
	if profile.matchesTargets([]uint16{0x2549, 0x9999}) {
		t.Fatal("matchesTargets accepted mixed foreign PID 0x9999")
	}
	if profile.matchesTargets([]uint16{0x2549, 0x254f}) {
		t.Fatal("matchesTargets accepted mixed Evolve3 45 PID 0x254f")
	}
	badRecovery := firmwareRecoveryState{
		FormatVersion:        1,
		ArchiveSHA256:        strings.Repeat("a", 64),
		ProductName:          "Jabra Evolve3 65",
		FirmwareVersion:      "1.0.1",
		TargetUSBPIDs:        []string{"0x2549", "0x9999"},
		Attempt:              1,
		RuntimePID:           0x2549,
		Protocol:             17,
		Language:             0x0407,
		USBPort:              "isolated-usb",
		TargetIdentitySHA256: strings.Repeat("b", 64),
		Phase:                csrLanguageCommitting,
		CSRLanguage: &csrLanguageRecovery{
			SourceAttachment:   "before",
			SourceLanguage:     0x0409,
			SourceTunesVersion: "0.2.1",
			TuneVersion:        "0.2.1",
		},
	}
	if err := validCSRLanguageRecovery(badRecovery); err == nil {
		t.Fatal("validCSRLanguageRecovery accepted mixed foreign PID target")
	}

	// PrepareInteractiveLanguageInstall works by default without env opt in and
	// still rejects an Evolve3 65 archive for an Evolve3 45 PID upfront.
	t.Setenv("JABRIDGE_ENABLE_CSR17_LANGUAGE", "")
	manifest, contents := languageManifestFixture(t)
	xmlBytes, err := xml.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := writeFirmwareArchiveFixture(t, string(xmlBytes), contents)
	if _, err := PrepareInteractiveLanguageInstall(archivePath, 0x254f, "att-1", 0x0407); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("PrepareInteractiveLanguageInstall did not reject mismatched Evolve3 65 archive for 0x254f upfront: %v", err)
	}
}
