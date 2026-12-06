package firmware

import "testing"

func TestIsEngageDECTBase(t *testing.T) {
	engageBases := []uint16{
		// Engage 45 SE
		0x1126,
		// Engage 65 / 65 SE
		0x1118, 0x111a, 0x111b, 0x1123, 0x1124,
		0x1146, 0x1147, 0x1148, 0x114f, 0x1150, 0x1151,
		// Engage 75 / 75 SE
		0x1110, 0x1112, 0x1113, 0x111d, 0x111e, 0x111f, 0x1120,
		0x1140, 0x1141, 0x1142, 0x114a, 0x114b, 0x114c, 0x114d,
	}
	for _, pid := range engageBases {
		if !IsEngageDECTBase(pid) {
			t.Errorf("IsEngageDECTBase(0x%04x) = false, want true", pid)
		}
	}

	nonBases := []uint16{
		// Bootloaders
		0x1111, 0x1119, 0x1125,
		// Legacy Pro 9xx bases
		0x1016, 0x1017, 0x1018, 0x1021, 0x1022, 0x1023,
		// Link 400 DECT dongles
		0x1131, 0x1136,
		// Engage headsets (wireless/USB headset PIDs)
		0x1116, 0x111c, 0x1145, 0x1149,
		// Link 380 / Link 390 / Evolve2 / Speak / unknown
		0x24c7, 0x2e57, 0x24b9, 0x0422, 0x0000, 0xffff,
	}
	for _, pid := range nonBases {
		if IsEngageDECTBase(pid) {
			t.Errorf("IsEngageDECTBase(0x%04x) = true, want false", pid)
		}
	}
}
