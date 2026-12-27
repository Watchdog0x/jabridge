package main

import (
	"errors"
	"math/bits"

	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
)

func constrainNoiseCycle(device *jabra_DeviceInfo, profile *modelcatalog.Capabilities, definition choiceSettingDefinition) (choiceSettingDefinition, bool) {
	codec, ok := definition.Codec.(noiseCycleCodec)
	if !ok {
		return definition, false
	}
	var route *jabra_DeviceInfo
	if device != nil && device.deviceConnection == deviceConnectionType_BT {
		route = deviceForID(device.parentDeviceID)
	}
	return bindNoiseCycleProfile(definition, codec, profile, route)
}

func bindNoiseCycleProfile(definition choiceSettingDefinition, codec noiseCycleCodec, _ *modelcatalog.Capabilities, route *jabra_DeviceInfo) (choiceSettingDefinition, bool) {
	// A definition may be rebound after reconnecting. Always replace the
	// previous route binding and choices with the current snapshot.
	codec.selections, codec.observed = 0, 0
	codec.route, codec.routeBound = noiseCycleRoute{}, false
	definition.Choices = nil
	if route != nil && route.isDongle {
		codec.route, codec.routeBound = noiseCycleRouteFromDevice(route), true
	}
	// Offer every multi mode subset of the headset supported mode mask
	// while keeping the full cycle first.
	for mask := codec.modes; mask > 0; mask-- {
		if mask&codec.modes == mask && bits.OnesCount8(mask) >= 2 {
			codec.selections |= 1 << mask
			definition.Choices = append(definition.Choices, noiseCycleChoice(mask))
		}
	}
	if len(definition.Choices) == 0 && codec.modes != 0 {
		codec.selections = 1 << codec.modes
		definition.Choices = []settingChoice{noiseCycleChoice(codec.modes)}
	}
	definition.Help = "Choose which modes the noise control button cycles through."
	definition.Codec = codec
	return definition, false
}

// Registry metadata is checked without adding device queries. The attachment
// identity and held HID path also catch an observed dongle re-enumeration.
type noiseCycleRoute struct {
	id, pid                  uint16
	instance, firmware, path string
}

func noiseCycleRouteFromDevice(parent *jabra_DeviceInfo) noiseCycleRoute {
	return noiseCycleRoute{id: parent.deviceID, pid: parent.productID, instance: parent.instance, firmware: parent.firmwareVersion, path: parent.hidrawPath}
}

func noiseCycleRouteCurrent(device *jabra_DeviceInfo, codec noiseCycleCodec) error {
	if !codec.routeBound {
		return nil
	}
	changed := errors.New("dongle connection or firmware changed; reopen Settings before saving")
	if device == nil {
		return changed
	}
	child := deviceForID(device.deviceID)
	if child == nil || child.deviceConnection != deviceConnectionType_BT || validateSettingTarget(child, settingTarget(device)) != nil {
		return changed
	}
	parent := deviceForID(child.parentDeviceID)
	if parent == nil || !parent.isDongle || parent.instance == "" || noiseCycleRouteFromDevice(parent) != codec.route {
		return changed
	}
	return nil
}

func choiceSettingRouteGuard(device *jabra_DeviceInfo, definition choiceSettingDefinition) func(*hidrawConn) error {
	codec, ok := definition.Codec.(noiseCycleCodec)
	if !ok || !codec.routeBound {
		return nil
	}
	return func(h *hidrawConn) error {
		if err := noiseCycleRouteCurrent(device, codec); err != nil {
			return err
		}
		if h == nil || h.path != codec.route.path {
			return errors.New("dongle connection or firmware changed; reopen Settings before saving")
		}
		return nil
	}
}
