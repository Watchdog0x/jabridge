package firmware

import (
	"encoding/xml"
	"slices"
	"testing"
)

func TestCSRLanguageOptionPreservesInstallArguments(t *testing.T) {
	for _, args := range [][]string{{"firmware.zip", "--language", "German", HardwareWriteFlag}, {"--language=0x0407", HardwareWriteFlag, "firmware.zip"}} {
		remaining, language, err := extractCSRLanguageOption(args)
		if err != nil || language != 0x407 {
			t.Fatal(language, err)
		}
		file, accepted, err := parseInstallArgs(remaining)
		if err != nil || file != "firmware.zip" || !accepted {
			t.Fatal("language option damaged normal risk/file parsing", file, accepted, err)
		}
	}
	args := []string{"file.zip", HardwareWriteFlag}
	remaining, language, err := extractCSRLanguageOption(args)
	if err != nil || language != 0 || !slices.Equal(remaining, args) {
		t.Fatal("ordinary install arguments changed")
	}
	for _, args := range [][]string{{"--language"}, {"--language=invalid"}, {"--language=German", "--language=English"}, {"--language", "--i-accept-risk"}} {
		if _, _, err := extractCSRLanguageOption(args); err == nil {
			t.Fatal("invalid language options were accepted", args)
		}
	}
}

func TestCSRLanguagePreflightWorksByDefaultWithoutEnvGate(t *testing.T) {
	t.Setenv("JABRIDGE_ENABLE_CSR17_LANGUAGE", "")
	manifest, contents := languageManifestFixture(t)
	xmlBytes, err := xml.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := writeFirmwareArchiveFixture(t, string(xmlBytes), contents)
	if err := ValidateInstallInput([]string{archivePath, "--language", "German"}); err != nil {
		t.Fatalf("voice language preflight failed without opt in env var: %v", err)
	}
}
