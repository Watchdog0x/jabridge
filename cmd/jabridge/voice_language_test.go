package main

import (
	"strings"
	"testing"
)

func TestVoiceLanguageDisplayIsReadOnlyAndUsesFullLCID(t *testing.T) {
	for _, pid := range []uint16{0x2549, 0x254f} {
		for _, test := range []struct {
			payload []byte
			name    string
		}{{[]byte{9, 4}, "English (US)"}, {[]byte{7, 4}, "German"}, {[]byte{4, 8}, "Chinese (Simplified)"}, {[]byte{0xff, 0xff}, "Unknown (65535)"}} {
			value, err := voiceLanguageSettingFromPayload(pid, test.payload)
			if err != nil || value.valueName() != test.name || value.editable() || !strings.Contains(value.help(), "Firmware") {
				t.Fatal(pid, value, err)
			}
			info := ipcSettingInfo("headset", value)
			if info.Editable || info.Value != test.name || info.Help == "" {
				t.Fatal(pid, info)
			}
			if _, _, err := applyDeviceSettingFromText(nil, value, "German"); err == nil {
				t.Fatal("language setting used a direct write instead of the firmware path")
			}
		}
		for _, payload := range [][]byte{nil, {9}, {9, 4, 0}} {
			if _, err := voiceLanguageSettingFromPayload(pid, payload); err == nil {
				t.Fatal("invalid LCID payload accepted")
			}
		}
	}
}
