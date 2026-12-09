package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

func TestSwitchableDevicesAreSortedAndMarkActive(t *testing.T) {
	withDeviceState(t, devices{
		4: {deviceID: 4, deviceName: "Second headset", productID: 0x2222},
		1: {deviceID: 1, deviceName: "Link 380", productID: 0x24c7, isDongle: true},
		2: {deviceID: 2, deviceName: "First headset", productID: 0x1111},
	}, 2, 1)
	items := switchableDevices()
	if len(items) != 3 || items[0].RegistryID != 1 || items[1].RegistryID != 2 || items[2].RegistryID != 4 {
		t.Fatalf("switch items = %#v", items)
	}
	if !items[0].Active || !items[1].Active || items[2].Active {
		t.Fatalf("active markers = %#v", items)
	}
}

func TestSelectHeadsetAndDongle(t *testing.T) {
	// Registry tests must not change the developer's real PipeWire defaults.
	oldSnapshot := takeAudioSnapshot
	takeAudioSnapshot = func() (*pipewire.Snapshot, error) { return &pipewire.Snapshot{}, nil }
	t.Cleanup(func() { takeAudioSnapshot = oldSnapshot })
	withDeviceState(t, devices{
		0: {deviceID: 0, deviceName: "Link A", isDongle: true},
		1: {deviceID: 1, deviceName: "USB headset"},
		2: {deviceID: 2, deviceName: "Link B", isDongle: true},
		3: {deviceID: 3, deviceName: "Wireless headset", deviceConnection: deviceConnectionType_BT, parentDeviceID: 2},
	}, 1, 0)

	if _, err := selectRegistryDevice(3); err != nil {
		t.Fatal(err)
	}
	if selectedHeadset != 3 || selectedDongle != 2 {
		t.Fatalf("wireless selection = headset %d dongle %d", selectedHeadset, selectedDongle)
	}
	if _, err := selectRegistryDevice(0); err != nil {
		t.Fatal(err)
	}
	if selectedDongle != 0 || selectedHeadset != 1 {
		t.Fatalf("dongle switch = headset %d dongle %d", selectedHeadset, selectedDongle)
	}
}

func TestSelectedConnectionChoosesMatchingPipeWireName(t *testing.T) {
	withDeviceState(t, devices{
		0: {deviceID: 0, deviceName: "Jabra Link 380", isDongle: true},
		1: {deviceID: 1, deviceName: "Jabra Evolve2 65", deviceConnection: deviceConnectionType_USB},
		2: {deviceID: 2, deviceName: "Jabra Evolve2 65", deviceConnection: deviceConnectionType_BT, parentDeviceID: 0},
	}, 1, 0)
	_, target, follow, err := selectRegistryDeviceState(2)
	if err != nil || !follow || target != "Jabra Link 380" {
		t.Fatalf("dongle route = %q, %v, %v", target, follow, err)
	}
	_, target, follow, err = selectRegistryDeviceState(1)
	if err != nil || !follow || target != "Jabra Evolve2 65" {
		t.Fatalf("USB route = %q, %v, %v", target, follow, err)
	}
}

func TestSelectDECTChildTargetsBaseAudioWithoutSettingDongle(t *testing.T) {
	withDeviceState(t, devices{
		0: {deviceID: 0, deviceName: "Jabra Engage 75 SE", productID: 0x1142, isDongle: false, deviceConnection: deviceConnectionType_USB},
		1: {deviceID: 1, deviceName: "Jabra Engage 75 SE Headset", productID: 0x1149, deviceConnection: deviceConnectionType_BT, parentDeviceID: 0},
	}, 0, -1)
	name, target, follow, err := selectRegistryDeviceState(1)
	if err != nil || !follow || name != "Jabra Engage 75 SE Headset" || target != "Jabra Engage 75 SE" {
		t.Fatalf("DECT child route = name:%q target:%q follow:%v err:%v", name, target, follow, err)
	}
	if selectedHeadset != 1 || selectedDongle != -1 {
		t.Fatalf("selection = headset %d dongle %d, want headset 1 dongle -1", selectedHeadset, selectedDongle)
	}
}

func TestSelectingDonglePrefersItsWirelessHeadsetOverDirectUSB(t *testing.T) {
	withDeviceState(t, devices{
		0: {deviceID: 0, deviceName: "USB headset", deviceConnection: deviceConnectionType_USB},
		1: {deviceID: 1, deviceName: "Link 380", isDongle: true},
		2: {deviceID: 2, deviceName: "Wireless headset", deviceConnection: deviceConnectionType_BT, parentDeviceID: 1},
	}, 0, 1)
	if got := firstHeadsetForDongleLocked(1); got != 2 {
		t.Fatalf("headset for dongle = %d, want wireless child 2", got)
	}
}

func TestIPCDeviceListMarksServiceSelections(t *testing.T) {
	withDeviceState(t, devices{
		4: {deviceID: 4, deviceName: "Link 380", isDongle: true},
		7: {deviceID: 7, deviceName: "USB headset", deviceConnection: deviceConnectionType_USB},
		9: {deviceID: 9, deviceName: "Wireless headset", deviceConnection: deviceConnectionType_BT, parentDeviceID: 4},
	}, 9, 4)
	selected := make(map[uint16]bool)
	for _, device := range (&jabraAPIBridge{}).ListDevices() {
		selected[device.ID] = device.Selected
	}
	if !selected[4] || selected[7] || !selected[9] {
		t.Fatalf("IPC selected flags = %#v", selected)
	}
}

func TestSwitchDeviceLabelIsSimpleAndShowsConnection(t *testing.T) {
	item := switchDeviceItem{Active: true, Device: &jabra_DeviceInfo{
		deviceName: "Evolve2 65", productID: 0x24b7, deviceConnection: deviceConnectionType_BT,
	}}
	label := switchDeviceLabel(item)
	for _, want := range []string{"* Headset", "Evolve2 65", "through dongle", "0b0e:24b7"} {
		if !strings.Contains(label, want) {
			t.Fatalf("label %q does not contain %q", label, want)
		}
	}
}

func TestSwitchDeviceLabelShowsKindDECTBaseFirmwareAndBattery(t *testing.T) {
	t.Run("DECT base and wireless headset", func(t *testing.T) {
		base := &jabra_DeviceInfo{
			deviceID:         0,
			deviceName:       "Jabra Engage 75 SE",
			productID:        0x1142,
			deviceConnection: deviceConnectionType_USB,
			firmwareVersion:  "5.11.0",
		}
		child := &jabra_DeviceInfo{
			deviceID:         1,
			deviceName:       "Jabra Engage 75 SE Headset",
			productID:        0x1149,
			deviceConnection: deviceConnectionType_BT,
			parentDeviceID:   0,
			firmwareVersion:  "5.11.0",
			batteryStatus:    &batteryStatus{levelInPercent: 85, charging: true},
		}
		withDeviceState(t, devices{0: base, 1: child}, 1, -1)

		baseLabel := switchDeviceLabel(switchDeviceItem{RegistryID: 0, Device: base})
		for _, want := range []string{"  Base: Jabra Engage 75 SE", "USB", "fw 5.11.0", "0b0e:1142"} {
			if !strings.Contains(baseLabel, want) {
				t.Fatalf("base label %q missing %q", baseLabel, want)
			}
		}

		childLabel := switchDeviceLabel(switchDeviceItem{RegistryID: 1, Device: child, Active: true})
		for _, want := range []string{"* Headset: Jabra Engage 75 SE Headset", "through base", "fw 5.11.0", "85% charging", "0b0e:1149"} {
			if !strings.Contains(childLabel, want) {
				t.Fatalf("child label %q missing %q", childLabel, want)
			}
		}
		if strings.Contains(childLabel, "through dongle") {
			t.Fatalf("DECT base child mislabeled as dongle: %q", childLabel)
		}
	})

	t.Run("Link 400 DECT dongle keeps through dongle", func(t *testing.T) {
		dongle := &jabra_DeviceInfo{
			deviceID:         0,
			deviceName:       "Jabra Link 400",
			productID:        0x1131,
			isDongle:         true,
			deviceConnection: deviceConnectionType_USB,
		}
		child := &jabra_DeviceInfo{
			deviceID:         1,
			deviceName:       "Jabra Engage 55",
			productID:        0x1116,
			deviceConnection: deviceConnectionType_BT,
			parentDeviceID:   0,
		}
		withDeviceState(t, devices{0: dongle, 1: child}, 1, 0)

		childLabel := switchDeviceLabel(switchDeviceItem{RegistryID: 1, Device: child})
		if !strings.Contains(childLabel, "through dongle") || strings.Contains(childLabel, "through base") {
			t.Fatalf("Link 400 child label = %q, want through dongle", childLabel)
		}
	})

	t.Run("speakerphone camera and multi-component battery", func(t *testing.T) {
		withDeviceState(t, nil, -1, -1)
		speaker := switchDeviceLabel(switchDeviceItem{
			Active: true,
			Device: &jabra_DeviceInfo{
				deviceName:       "Jabra Speak2 75",
				productID:        0x0510,
				deviceConnection: deviceConnectionType_USB,
				firmwareVersion:  "2.5.0",
				batteryStatus:    &batteryStatus{levelInPercent: 60},
			},
		})
		for _, want := range []string{"* Speakerphone: Jabra Speak2 75", "USB", "fw 2.5.0", "60%", "0b0e:0510"} {
			if !strings.Contains(speaker, want) {
				t.Fatalf("speakerphone label %q missing %q", speaker, want)
			}
		}

		camera := switchDeviceLabel(switchDeviceItem{
			Device: &jabra_DeviceInfo{
				deviceName:       "Jabra PanaCast 50",
				productID:        0x0822,
				deviceConnection: deviceConnectionType_USB,
			},
		})
		if !strings.Contains(camera, "Camera/room device: Jabra PanaCast 50") {
			t.Fatalf("camera label = %q", camera)
		}

		buds := switchDeviceLabel(switchDeviceItem{
			Device: &jabra_DeviceInfo{
				deviceName:       "Jabra Evolve2 Buds",
				productID:        0x2550,
				deviceConnection: deviceConnectionType_BT,
				batteryStatus: &batteryStatus{
					levelInPercent: 70,
					components: []batteryComponentStatus{
						{label: "Left", levelInPercent: 70},
						{label: "Right", levelInPercent: 65},
						{label: "Case", levelInPercent: 90, charging: true},
						{label: "Bad", levelInPercent: 230},
					},
				},
			},
		})
		for _, want := range []string{"Left 70%", "Right 65%", "Case 90%+"} {
			if !strings.Contains(buds, want) {
				t.Fatalf("earbuds label %q missing %q", buds, want)
			}
		}
		if strings.Contains(buds, "230") {
			t.Fatalf("earbuds label exposed invalid battery: %q", buds)
		}
	})
}

func TestStartMenuAndSettingsConnectionLabelsForDeviceKindsAndDECTBases(t *testing.T) {
	menuCases := []struct {
		name   string
		device *jabra_DeviceInfo
		want   string
	}{
		{"headset", &jabra_DeviceInfo{deviceID: 1, deviceName: "Jabra Evolve2 65", productID: 0x24b7}, "Headset settings"},
		{"engage 75 se base", &jabra_DeviceInfo{deviceID: 1, deviceName: "Jabra Engage 75 SE", productID: 0x1142, deviceConnection: deviceConnectionType_USB}, "Base settings"},
		{"engage 65 base", &jabra_DeviceInfo{deviceID: 1, deviceName: "Jabra Engage 65", productID: 0x1123, deviceConnection: deviceConnectionType_USB}, "Base settings"},
		{"engage 75 se wireless headset", &jabra_DeviceInfo{deviceID: 2, deviceName: "Jabra Engage 75 SE Headset", productID: 0x1149, deviceConnection: deviceConnectionType_BT}, "Headset settings"},
		{"speakerphone", &jabra_DeviceInfo{deviceID: 1, deviceName: "Jabra Speak2 75", productID: 0x0510}, "Speakerphone settings"},
		{"panacast camera", &jabra_DeviceInfo{deviceID: 1, deviceName: "Jabra PanaCast 50", productID: 0x0822}, "Camera settings"},
		{"unknown device", &jabra_DeviceInfo{deviceID: 1, deviceName: "Unknown Jabra product", productID: 0x9999}, "Device settings"},
	}
	for _, tc := range menuCases {
		t.Run(tc.name, func(t *testing.T) {
			withMenuState(t)
			withDeviceState(t, devices{int(tc.device.deviceID): tc.device}, int(tc.device.deviceID), -1)
			updateStartMenu()
			got := ""
			for _, item := range startMenu {
				if item.id == 6 {
					got = item.label
				}
			}
			if got != tc.want {
				t.Fatalf("start menu item id 6 = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("loadHeadsetSettingsScope uses Through base for DECT wireless child", func(t *testing.T) {
		oldBackend := currentTUIBackend()
		setTUIBackend(nil)
		t.Cleanup(func() { setTUIBackend(oldBackend) })

		deviceModelMu.Lock()
		oldCache := deviceModelCache
		deviceModelCache = map[string]modelCacheEntry{
			"1149::": {err: errors.New("offline"), expiresAt: time.Now().Add(time.Minute)},
		}
		deviceModelMu.Unlock()
		t.Cleanup(func() {
			deviceModelMu.Lock()
			deviceModelCache = oldCache
			deviceModelMu.Unlock()
		})

		withDeviceState(t, devices{
			0: {deviceID: 0, deviceName: "Jabra Engage 75 SE", productID: 0x1142, deviceConnection: deviceConnectionType_USB},
			1: {deviceID: 1, deviceName: "Jabra Engage 75 SE Headset", productID: 0x1149, deviceConnection: deviceConnectionType_BT, parentDeviceID: 0},
		}, 1, -1)

		lines, _, err := loadHeadsetSettingsScope(settingScopeHeadset)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, line := range lines {
			if strings.Contains(line.label, "Through base") {
				found = true
			}
			if strings.Contains(line.label, "Through dongle") {
				t.Fatalf("DECT base child mislabeled as Through dongle: %q", line.label)
			}
		}
		if !found {
			t.Fatalf("expected Through base in settings lines: %#v", lines)
		}
	})

	t.Run("Engage 65 base vs Link 400 dongle connection label", func(t *testing.T) {
		withDeviceState(t, devices{
			0: {deviceID: 0, deviceName: "Jabra Engage 65", productID: 0x1123, deviceConnection: deviceConnectionType_USB},
			1: {deviceID: 1, deviceName: "Jabra Engage 65 Headset", productID: 0x111c, deviceConnection: deviceConnectionType_BT, parentDeviceID: 0},
			2: {deviceID: 2, deviceName: "Jabra Link 400", productID: 0x1131, isDongle: true, deviceConnection: deviceConnectionType_USB},
			3: {deviceID: 3, deviceName: "Jabra Engage 55", productID: 0x1116, deviceConnection: deviceConnectionType_BT, parentDeviceID: 2},
		}, 1, 2)

		if got := deviceConnectionLabelForSettings(deviceForID(1)); got != "Through base" {
			t.Fatalf("Engage 65 child connection = %q, want Through base", got)
		}
		if got := deviceConnectionLabelForSettings(deviceForID(3)); got != "Through dongle" {
			t.Fatalf("Link 400 child connection = %q, want Through dongle", got)
		}
		if got := deviceConnectionLabelForSettings(deviceForID(0)); got != "Direct USB" {
			t.Fatalf("Engage 65 base connection = %q, want Direct USB", got)
		}
	})
}
