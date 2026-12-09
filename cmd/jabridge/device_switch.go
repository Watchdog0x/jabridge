package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Watchdog0x/jabridge/internal/history"
)

type switchDeviceItem struct {
	RegistryID int
	Device     *jabra_DeviceInfo
	Active     bool
}

func switchableDevices() []switchDeviceItem {
	snapshots := deviceSnapshots()
	ids := make([]int, 0, len(snapshots))
	for id := range snapshots {
		ids = append(ids, id)
	}
	sort.Ints(ids)

	deviceStateMu.RLock()
	activeDongle := selectedDongle
	activeHeadset := selectedHeadset
	deviceStateMu.RUnlock()

	items := make([]switchDeviceItem, 0, len(ids))
	for _, id := range ids {
		device := snapshots[id]
		if device == nil {
			continue
		}
		active := id == activeHeadset
		if device.isDongle {
			active = id == activeDongle
		}
		items = append(items, switchDeviceItem{RegistryID: id, Device: device, Active: active})
	}
	return items
}

func selectRegistryDevice(registryID int) (result string, actionErr error) {
	device, _ := deviceAt(registryID)
	finish := history.Begin(historyDeviceEvent(device, "select"))
	defer history.EndDeferred(finish, &actionErr)
	name, audioTarget, switchAudio, err := selectRegistryDeviceState(registryID)
	if err != nil {
		return "", err
	}
	if switchAudio {
		if err := followSelectedDeviceAudio(audioTarget); err != nil {
			return "", err
		}
	}
	return name, nil
}

func selectRegistryDeviceState(registryID int) (name, audioTarget string, switchAudio bool, err error) {
	deviceStateMu.Lock()
	device, exists := deviceManager[registryID]
	if !exists || device == nil {
		deviceStateMu.Unlock()
		return "", "", false, fmt.Errorf("device %d is no longer connected", registryID)
	}
	name = device.deviceName
	if device.isDongle {
		selectedDongle = registryID
		if current, ok := deviceManager[selectedHeadset]; ok && current != nil &&
			current.deviceConnection == deviceConnectionType_BT && current.parentDeviceID != device.deviceID {
			selectedHeadset = firstHeadsetForDongleLocked(device.deviceID)
		}
	} else {
		switchAudio = true
		audioTarget = device.deviceName
		selectedHeadset = registryID
		if device.deviceConnection == deviceConnectionType_BT {
			for id, candidate := range deviceManager {
				if candidate != nil && candidate.deviceID == device.parentDeviceID && isWirelessChildParent(candidate) {
					if candidate.isDongle {
						selectedDongle = id
					}
					audioTarget = candidate.deviceName
					break
				}
			}
		}
	}
	deviceStateMu.Unlock()
	requestUIRedraw()
	return name, audioTarget, switchAudio, nil
}

func firstHeadsetForDongleLocked(parentID uint16) int {
	wireless, direct := -1, -1
	for id, device := range deviceManager {
		if device == nil || device.isDongle {
			continue
		}
		if device.deviceConnection == deviceConnectionType_BT && device.parentDeviceID == parentID {
			if wireless == -1 || id < wireless {
				wireless = id
			}
		} else if device.deviceConnection == deviceConnectionType_USB && (direct == -1 || id < direct) {
			direct = id
		}
	}
	if wireless >= 0 {
		return wireless
	}
	return direct
}

func isDECTBaseDevice(device *jabra_DeviceInfo) bool {
	return device != nil && !device.isDongle && device.deviceConnection == deviceConnectionType_USB && isWirelessChildParent(device)
}

func wirelessBaseParent(device *jabra_DeviceInfo) *jabra_DeviceInfo {
	if device == nil || device.deviceConnection != deviceConnectionType_BT {
		return nil
	}
	parent := deviceForID(device.parentDeviceID)
	if parent == nil || parent.deviceID == device.deviceID || !isDECTBaseDevice(parent) {
		return nil
	}
	return parent
}

func displayDeviceKindLabel(device *jabra_DeviceInfo) string {
	if isDECTBaseDevice(device) {
		return "Base"
	}
	return deviceKindLabel(device)
}

func deviceConnectionLabelForSettings(device *jabra_DeviceInfo) string {
	if device != nil && device.deviceConnection == deviceConnectionType_BT {
		if wirelessBaseParent(device) != nil {
			return "Through base"
		}
		return "Through dongle"
	}
	return "Direct USB"
}

func startMenuSettingsLabel(device *jabra_DeviceInfo) string {
	if isDECTBaseDevice(device) {
		return "Base settings"
	}
	switch kind := deviceKindLabel(device); kind {
	case "Camera/room device":
		return "Camera settings"
	case "Controller/adapter":
		return "Controller settings"
	case "":
		return "Device settings"
	default:
		return kind + " settings"
	}
}

func switchDeviceBatteryLabel(battery *batteryStatus) string {
	if battery == nil {
		return ""
	}
	if len(battery.components) > 1 {
		var parts []string
		for _, component := range battery.components {
			if component.levelInPercent <= 100 {
				text := fmt.Sprintf("%s %d%%", component.label, component.levelInPercent)
				if component.charging {
					text += "+"
				}
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	if battery.levelInPercent > 100 {
		return ""
	}
	if battery.charging {
		return fmt.Sprintf("%d%% charging", battery.levelInPercent)
	}
	return fmt.Sprintf("%d%%", battery.levelInPercent)
}

func switchDeviceLabel(item switchDeviceItem) string {
	if item.Device == nil {
		return "  Device: unknown"
	}
	kind := displayDeviceKindLabel(item.Device)
	connection := "USB"
	if !item.Device.isDongle && item.Device.deviceConnection == deviceConnectionType_BT {
		if wirelessBaseParent(item.Device) != nil {
			connection = "through base"
		} else {
			connection = "through dongle"
		}
	}
	details := []string{connection}
	if fw := strings.TrimSpace(item.Device.firmwareVersion); fw != "" {
		details = append(details, "fw "+fw)
	}
	if batt := switchDeviceBatteryLabel(item.Device.batteryStatus); batt != "" {
		details = append(details, batt)
	}
	details = append(details, fmt.Sprintf("0b0e:%04x", item.Device.productID))
	marker := " "
	if item.Active {
		marker = "*"
	}
	return fmt.Sprintf("%s %s: %s (%s)", marker, kind, item.Device.deviceName, strings.Join(details, ", "))
}
