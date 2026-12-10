package firmware

import (
	"context"
	"encoding/binary"
	"testing"
)

func TestSitelImageVersionAllowedForSoundPrompts(t *testing.T) {
	if !sitelImageVersionAllowed(27, "4.1.3", "4.2.7") {
		t.Fatal("target 27 sound prompts with valid lagging version should be allowed")
	}
	if !sitelImageVersionAllowed(28, "4.1.3", "4.2.7") {
		t.Fatal("target 28 sound prompts with valid lagging version should be allowed")
	}
	for _, bad := range []string{"", "4.1", "abc", "4.1.x"} {
		if sitelImageVersionAllowed(27, bad, "4.2.7") {
			t.Fatalf("malformed target 27 version %q should be rejected", bad)
		}
	}
	for _, target := range []byte{3, 29, 4, 5} {
		if sitelImageVersionAllowed(target, "4.1.3", "4.2.7") {
			t.Fatalf("target %d should require exact release version", target)
		}
		if !sitelImageVersionAllowed(target, "4.2.7", "4.2.7") {
			t.Fatalf("target %d with exact release version should be allowed", target)
		}
	}
}

func TestSitelEngage50IIAcceptsLaggingSoundPromptsAndChecksOwnVersion(t *testing.T) {
	profile, ok := sitelProfileForPID(0x4051)
	if !ok {
		t.Fatal("Engage 50 II profile missing")
	}
	bootID := uint32(JabraVendorID)<<16 | uint32(profile.BootPID)

	// Engage 50 II targets: 3 (firmware, area 0), 29 (controller, area 4), 27 (prompts, area 3).
	fwImg := makeSitelFlashTestImage(3, "4.2.7", profile.BootPID, 0x08008000, 512, false)
	fwImg.File.UpdateOrder = 0
	ctrlData := make([]byte, 0x500)
	ctrlBase := uint32(0x08020000)
	for j, off := range []uint32{0x80, 0x90, 0xa0, 0xc0} {
		binary.LittleEndian.PutUint32(ctrlData[0x400+j*4:], 0x08005000+off)
	}
	binary.LittleEndian.PutUint32(ctrlData[0x80:], 0x0b0e4032)
	copy(ctrlData[0xc0:], append([]byte("4.2.7"), 0))
	ctrlImg := sitelPlannedImage{
		File:     GnVFile{Name: "29.hex", SitelHidTargetID: "29", GNPAddress: "1", Version: "4.2.7", Content: "firmware", UpdateOrder: 1},
		Segments: []hexImageSegment{{Address: ctrlBase, Data: ctrlData}},
	}
	tunesImg := makeSitelFlashTestImage(27, "4.1.3", profile.BootPID, 0x08040000, 512, true)
	tunesImg.File.UpdateOrder = 2

	images := []sitelPlannedImage{fwImg, ctrlImg, tunesImg}
	if err := profile.validateImages(images, "4.2.7"); err != nil {
		t.Fatalf("validateImages rejected lagging sound prompts: %v", err)
	}

	peer := &recordingSitelPeer{
		info: sitelDeviceInfo{
			ID:              bootID,
			ImageInfoOffset: 0x100,
			SectorSize:      256,
			WriteSize:       128,
		},
		areas: map[byte]sitelArea{
			0: {Address: 0x08008000, Size: 0x4000},
			4: {Address: 0x08020000, Size: 0x4000},
			3: {Address: 0x08040000, Size: 0x4000},
		},
		memory: map[uint32]byte{},
	}
	if _, prepared, err := prepareSitelTransfer(context.Background(), peer, images, "4.2.7"); err != nil || len(prepared) != 3 {
		t.Fatalf("prepareSitelTransfer with lagging prompts = (len %d, %v), want (3, nil)", len(prepared), err)
	}

	// Mismatched firmware or controller version must still be refused.
	badFW := []sitelPlannedImage{makeSitelFlashTestImage(3, "4.1.3", profile.BootPID, 0x08008000, 512, false), ctrlImg, tunesImg}
	badFW[0].File.UpdateOrder = 0
	if err := profile.validateImages(badFW, "4.2.7"); err == nil {
		t.Fatal("validateImages accepted mismatched firmware target 3 version")
	}

	badCtrl := []sitelPlannedImage{fwImg, makeSitelFlashTestImage(29, "4.1.3", profile.BootPID, 0x08020000, 512, false), tunesImg}
	badCtrl[1].File.UpdateOrder = 1
	if err := profile.validateImages(badCtrl, "4.2.7"); err == nil {
		t.Fatal("validateImages accepted mismatched controller target 29 version")
	}

	// Mismatched HEX header inside the lagging sound prompts image must still fail prepare.
	badTunes := makeSitelFlashTestImage(27, "4.0.0", profile.BootPID, 0x08040000, 512, true)
	badTunes.File.Version = "4.1.3"
	badTunes.File.UpdateOrder = 2
	if _, _, err := prepareSitelTransfer(context.Background(), peer, []sitelPlannedImage{fwImg, ctrlImg, badTunes}, "4.2.7"); err == nil {
		t.Fatal("prepareSitelTransfer accepted sound prompts image whose HEX version did not match its manifest version")
	}
}
