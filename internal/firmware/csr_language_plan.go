package firmware

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

type csr17LanguageProfile struct {
	Name       string
	ArchivePID uint16
	PIDs       []uint16
}

// Protocol 17 split-image voice language profiles from DeviceInfo.xml v2.1.1.
var csr17LanguageProfiles = []csr17LanguageProfile{
	{Name: "Evolve3 65", ArchivePID: 0x2549, PIDs: []uint16{0x2549, 0x254a, 0x254b}},
	{Name: "Evolve3 65 Mono", ArchivePID: 0x254c, PIDs: []uint16{0x254c, 0x254d, 0x254e}},
	{Name: "Evolve3 45", ArchivePID: 0x254f, PIDs: []uint16{0x254f, 0x2550, 0x2551}},
	{Name: "Evolve3 45 Mono", ArchivePID: 0x2552, PIDs: []uint16{0x2552, 0x2553, 0x2554}},
}

func csr17LanguageProfileForPID(pid uint16) (csr17LanguageProfile, bool) {
	for _, profile := range csr17LanguageProfiles {
		for _, candidate := range profile.PIDs {
			if candidate == pid {
				return profile, true
			}
		}
	}
	return csr17LanguageProfile{}, false
}

func (p csr17LanguageProfile) matchesPID(target uint16) bool {
	if target == p.ArchivePID {
		return true
	}
	for _, pid := range p.PIDs {
		if target == pid {
			return true
		}
	}
	return false
}

func (p csr17LanguageProfile) matchesTargets(targets []uint16) bool {
	if len(targets) == 0 {
		return false
	}
	for _, target := range targets {
		if !p.matchesPID(target) {
			return false
		}
	}
	return true
}

// VoiceLanguageSupported reports whether pid is a Protocol 17 split-image
// headset supporting native voice language pack updates over direct USB.
func VoiceLanguageSupported(pid uint16) bool {
	_, ok := csr17LanguageProfileForPID(pid)
	return ok
}

func formatCSRVariantType(raw string) string {
	cleaned := strings.ToUpper(strings.TrimSpace(raw))
	if len(cleaned) == 4 && !strings.Contains(cleaned, "-") {
		return cleaned[:2] + "-" + cleaned[2:]
	}
	return cleaned
}

// A language transfer is distinct from reinstalling the main firmware. Both
// files can use partition zero, and the tunes pack has its own version.
type csrLanguagePlan struct {
	Firmware    string
	Language    uint16
	TuneVersion [3]byte
	Partition   byte
	Preload     uint16
	TargetPIDs  []uint16
	Image       []byte
}

func csrLanguageName(language uint16) string {
	switch language {
	case 0x0409:
		return "English (US)"
	case 0x0407:
		return "German"
	case 0x040c:
		return "French"
	case 0x0411:
		return "Japanese"
	case 0x0412:
		return "Korean"
	case 0x0804:
		return "Chinese (Simplified)"
	}
	return fmt.Sprintf("Unknown (%d)", language)
}

func VoiceLanguageName(language uint16) string { return csrLanguageName(language) }

func parseCSRLanguage(value string) (uint16, error) {
	if strings.EqualFold(strings.TrimSpace(value), "English") {
		return 0x409, nil
	}
	if strings.EqualFold(strings.TrimSpace(value), "Chinese") {
		return 0x804, nil
	}
	for _, language := range []uint16{0x409, 0x407, 0x40c, 0x411, 0x412, 0x804} {
		if strings.EqualFold(strings.TrimSpace(value), csrLanguageName(language)) {
			return language, nil
		}
	}
	number, err := strconv.ParseUint(strings.TrimSpace(value), 0, 16)
	if err != nil || number == 0 {
		return 0, errors.New("choose a voice language name or a language ID such as 0x0407")
	}
	if strings.HasPrefix(csrLanguageName(uint16(number)), "Unknown") {
		return 0, errors.New("this voice language is not supported")
	}
	return uint16(number), nil
}

func prepareCSRLanguagePlan(manifest *BuildVector, contents map[string][]byte, protocol int, language uint16) (csrLanguagePlan, error) {
	if manifest == nil || protocol != 17 || language == 0 || manifest.MaxPreloadCount < 1 || manifest.MaxPreloadCount > 10 || len(manifest.Files) == 0 {
		return csrLanguagePlan{}, errors.New("incomplete split-image voice language metadata")
	}
	if _, err := parseVersionTriplet(manifest.Version); err != nil {
		return csrLanguagePlan{}, err
	}
	targets, err := parseTargetPIDs(manifest.TargetUSBPIDs)
	if err != nil || len(targets) == 0 {
		return csrLanguagePlan{}, errors.New("this language package is not for a supported Protocol 17 USB headset model")
	}
	firstProfile, ok := csr17LanguageProfileForPID(targets[0])
	if !ok {
		return csrLanguagePlan{}, errors.New("this language package is not for a supported Protocol 17 USB headset model")
	}
	for _, target := range targets[1:] {
		if !firstProfile.matchesTargets([]uint16{target}) {
			return csrLanguagePlan{}, errors.New("this language package mixes incompatible headset models")
		}
	}
	if strings.HasPrefix(csrLanguageName(language), "Unknown") {
		return csrLanguagePlan{}, errors.New("requested voice language is not supported")
	}
	names := map[string]bool{}
	languages := map[uint16]bool{}
	firmwareFiles := 0
	var selected *GnVFile
	var total int64
	for _, file := range manifest.Files {
		if file.Name == "" || filepath.Base(file.Name) != file.Name || !strings.EqualFold(filepath.Ext(file.Name), ".bin") || names[file.Name] || file.Target != "headset" || file.Partition != 0 || file.SitelHidTargetID != "" {
			return csrLanguagePlan{}, errors.New("invalid split-image voice package target or filename")
		}
		names[file.Name] = true
		data := contents[file.Name]
		total += int64(len(data))
		if len(data) == 0 || total > MaxExpandedArchiveSize {
			return csrLanguagePlan{}, errors.New("missing or oversized split-image data")
		}
		if _, err := parseVersionTriplet(file.Version); err != nil {
			return csrLanguagePlan{}, fmt.Errorf("invalid version for %q: %w", file.Name, err)
		}
		if file.CRC != "" {
			crc, err := parseHexCRC(file.CRC)
			if err != nil || csrImageCRC(data) != crc {
				return csrLanguagePlan{}, errors.New("split-image CRC mismatch")
			}
		}
		switch strings.ToLower(strings.TrimSpace(file.Content)) {
		case "firmware":
			firmwareFiles++
			if file.Version != manifest.Version || file.Language.ID != "" {
				return csrLanguagePlan{}, errors.New("main firmware metadata does not match the package")
			}
		case "tunepack":
			value, err := strconv.ParseUint(file.Language.ID, 0, 16)
			if err != nil || value == 0 || languages[uint16(value)] {
				return csrLanguagePlan{}, errors.New("missing or duplicate voice language image")
			}
			languages[uint16(value)] = true
			if uint16(value) == language {
				chosen := file
				selected = &chosen
			}
		default:
			return csrLanguagePlan{}, errors.New("unknown content in split-image voice package")
		}
	}
	if firmwareFiles != 1 || selected == nil {
		return csrLanguagePlan{}, errors.New("package needs one main firmware image and the exact requested voice language")
	}
	version, err := parseVersionTriplet(selected.Version)
	if err != nil {
		return csrLanguagePlan{}, err
	}
	return csrLanguagePlan{Firmware: manifest.Version, Language: language, TuneVersion: version, Partition: byte(selected.Partition), Preload: uint16(manifest.MaxPreloadCount), TargetPIDs: targets, Image: append([]byte(nil), contents[selected.Name]...)}, nil
}
