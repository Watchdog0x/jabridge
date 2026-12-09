package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/buttons"
	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
	"github.com/Watchdog0x/jabridge/internal/buildinfo"
	"github.com/Watchdog0x/jabridge/internal/firmware"
	"github.com/Watchdog0x/jabridge/internal/history"
)

var errPackagedServiceNotRunning = errors.New("the Jabridge service is not running or does not match this app; restart it with your package manager's service, for example: systemctl --user restart jabridge.service")

type tuiIPCBackend struct {
	mu           sync.RWMutex
	client       *ipc.Client
	socket       string
	dial         func(context.Context) (*ipc.Client, error)
	closed       bool
	active       map[*ipc.Client]struct{}
	actionGate   chan struct{}
	capsLoaded   bool
	capabilities ipc.ServiceCapabilities
}

var (
	tuiBackendMu sync.RWMutex
	tuiBackend   *tuiIPCBackend
)

func currentTUIBackend() *tuiIPCBackend {
	tuiBackendMu.RLock()
	defer tuiBackendMu.RUnlock()
	return tuiBackend
}

func setTUIBackend(backend *tuiIPCBackend) {
	tuiBackendMu.Lock()
	tuiBackend = backend
	tuiBackendMu.Unlock()
}

func (backend *tuiIPCBackend) clientSnapshot() *ipc.Client {
	if backend == nil {
		return nil
	}
	backend.mu.RLock()
	defer backend.mu.RUnlock()
	return backend.client
}

func (backend *tuiIPCBackend) replaceClient(client *ipc.Client) {
	backend.mu.Lock()
	if backend.closed && client != nil {
		backend.mu.Unlock()
		_ = client.Close()
		return
	}
	old := backend.client
	backend.client = client
	backend.capsLoaded = false
	backend.capabilities = ipc.ServiceCapabilities{}
	backend.mu.Unlock()
	if old != nil && old != client {
		_ = old.Close()
	}
}

func newTUIIPCBackend(client *ipc.Client, socket string, dial func(context.Context) (*ipc.Client, error)) *tuiIPCBackend {
	return &tuiIPCBackend{client: client, socket: socket, dial: dial, active: make(map[*ipc.Client]struct{}), actionGate: make(chan struct{}, 1)}
}

func (backend *tuiIPCBackend) close() {
	if backend == nil {
		return
	}
	backend.mu.Lock()
	backend.closed = true
	active := backend.active
	backend.active = nil
	backend.mu.Unlock()
	backend.replaceClient(nil)
	for client := range active {
		_ = client.Close()
	}
}

var errTUIServiceNotConnected = errors.New("jabridge service is not connected")

func tuiClientAlive(client *ipc.Client) bool {
	if client == nil {
		return false
	}
	select {
	case <-client.Done():
		return false
	default:
		return true
	}
}

// In the TUI, the persistent client belongs to refresh/subscription. Each action gets
// one connection and one request, so a slow device cannot block status refresh.
func (backend *tuiIPCBackend) call(ctx context.Context, method string, params, result any) error {
	if backend == nil {
		return errTUIServiceNotConnected
	}
	backend.mu.RLock()
	poll, closed, dial, socket := backend.client, backend.closed, backend.dial, backend.socket
	backend.mu.RUnlock()
	if closed || !tuiClientAlive(poll) {
		return errTUIServiceNotConnected
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	var client *ipc.Client
	var err error
	if dial != nil {
		client, err = dial(dialCtx)
	} else {
		client, err = ipc.Dial(dialCtx, socket)
	}
	cancel()
	if err != nil {
		if client != nil {
			_ = client.Close()
		}
		return err
	}
	if client == nil {
		return errTUIServiceNotConnected
	}
	backend.mu.Lock()
	if backend.closed || !tuiClientAlive(backend.client) {
		backend.mu.Unlock()
		_ = client.Close()
		return errTUIServiceNotConnected
	}
	if backend.active == nil {
		backend.active = make(map[*ipc.Client]struct{})
	}
	backend.active[client] = struct{}{}
	backend.mu.Unlock()
	defer func() { _ = client.Close(); backend.mu.Lock(); delete(backend.active, client); backend.mu.Unlock() }()
	return client.Call(ctx, method, params, result)
}

func (backend *tuiIPCBackend) acquireAction(ctx context.Context) (func(), error) {
	if backend == nil {
		return nil, errTUIServiceNotConnected
	}
	backend.mu.Lock()
	if backend.closed || !tuiClientAlive(backend.client) {
		backend.mu.Unlock()
		return nil, errTUIServiceNotConnected
	}
	// Literal backends are also used by the transport tests.
	if backend.actionGate == nil {
		backend.actionGate = make(chan struct{}, 1)
	}
	gate := backend.actionGate
	backend.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func connectTUIService() (*tuiIPCBackend, error) {
	return connectTUIServiceWithOutput(os.Stdout)
}

func connectTUIServiceWithOutput(output io.Writer) (*tuiIPCBackend, error) {
	lease, err := firmware.AcquireDeviceAccess()
	if err != nil {
		return nil, err
	}
	defer func() { _ = lease.Close() }()
	socket := ipcSocketPath()
	if client, version, err := dialServiceVersion(socket, 700*time.Millisecond); err == nil && version == buildinfo.Version && (!buildinfo.SetupEnabled() || !serviceHistoryNeedsSetup(client)) {
		return newTUIIPCBackend(client, socket, nil), nil
	} else if client != nil {
		_ = client.Close()
	}

	// Starting the service from here installs a user unit and enables it. A
	// package-managed build leaves both to the package.
	if !buildinfo.SetupEnabled() {
		return nil, errPackagedServiceNotRunning
	}
	if _, err := fmt.Fprintln(output, "Starting Jabridge service..."); err != nil {
		return nil, err
	}
	installedExecutable, err := installUserFiles()
	if err != nil {
		return nil, fmt.Errorf("install user service: %w", err)
	}
	if err := enableUserService(installedExecutable); err != nil {
		return nil, err
	}
	client, version, err := dialServiceVersion(socket, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if version != buildinfo.Version {
		_ = client.Close()
		return nil, fmt.Errorf("service version %s does not match app version %s", version, buildinfo.Version)
	}
	return newTUIIPCBackend(client, socket, nil), nil
}

func serviceHistoryNeedsSetup(client *ipc.Client) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var status history.RecordingStatus
	if err := client.Call(ctx, "history.status", nil, &status); err != nil {
		return false
	}
	// An app update from RC14 can leave the old read-only home sandbox in
	// place. Normal TUI startup refreshes the managed user unit in that case.
	return status.Enabled && status.Error == "read-only-filesystem"
}

func dialServiceVersion(socket string, timeout time.Duration) (*ipc.Client, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client, err := ipc.DialWithRetry(ctx, socket)
	if err != nil {
		return nil, "", fmt.Errorf("connect to Jabridge service: %w", err)
	}
	var result struct {
		Version string `json:"version"`
	}
	callContext, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	if err := client.Call(callContext, "version", nil, &result); err != nil {
		_ = client.Close()
		return nil, "", err
	}
	return client, result.Version, nil
}

func tuiIPCTimeout(method string) time.Duration {
	switch method {
	case "settings.list", "settings.set", "device.reset.bound":
		return 90 * time.Second
	// Connect can include a prior disconnect; forget can include both waits.
	// Commands and the final state reads add time to the nominal wait budgets.
	case "bt.search.connect", "bt.connect", "bt.disconnect", "bt.forget":
		return 45 * time.Second
	case "diagnostics.device":
		return 30 * time.Second
	case "sound.default", "sound.volume", "sound.mute", "sound.mode", "sound.recover":
		return 25 * time.Second
	default:
		return 15 * time.Second
	}
}

func (backend *tuiIPCBackend) RecoverSound(ctx context.Context, target pipewire.SoundTarget) (pipewire.RecoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, tuiIPCTimeout("sound.recover"))
		defer cancel()
	}
	release, err := backend.acquireAction(ctx)
	if err != nil {
		return pipewire.RecoveryResult{}, err
	}
	defer release()
	var result pipewire.RecoveryResult
	if err := backend.call(ctx, "sound.recover", map[string]any{"target": target}, &result); err != nil {
		return pipewire.RecoveryResult{}, err
	}
	return result, nil
}

func (backend *tuiIPCBackend) serviceCapabilities() (ipc.ServiceCapabilities, error) {
	if backend == nil {
		return ipc.ServiceCapabilities{}, errTUIServiceNotConnected
	}
	backend.mu.RLock()
	if backend.capsLoaded {
		caps := backend.capabilities
		backend.mu.RUnlock()
		return caps, nil
	}
	poll := backend.client
	backend.mu.RUnlock()
	if !tuiClientAlive(poll) {
		return ipc.ServiceCapabilities{}, errTUIServiceNotConnected
	}
	ctx, cancel := context.WithTimeout(context.Background(), tuiIPCTimeout("service.capabilities"))
	defer cancel()
	release, err := backend.acquireAction(ctx)
	if err != nil {
		return ipc.ServiceCapabilities{}, err
	}
	defer release()
	var caps ipc.ServiceCapabilities
	if err := backend.call(ctx, "service.capabilities", nil, &caps); err != nil {
		return ipc.ServiceCapabilities{}, err
	}
	backend.mu.Lock()
	if !backend.closed && backend.client == poll {
		backend.capabilities = caps
		backend.capsLoaded = true
	}
	backend.mu.Unlock()
	return caps, nil
}

func tuiIPCCall(method string, params, result any) error {
	backend := currentTUIBackend()
	ctx, cancel := context.WithTimeout(context.Background(), tuiIPCTimeout(method))
	defer cancel()
	release, err := backend.acquireAction(ctx)
	if err != nil {
		return err
	}
	defer release()
	return backend.call(ctx, method, params, result)
}

func initialTUIServiceSync(backend *tuiIPCBackend) error {
	client := backend.clientSnapshot()
	if client == nil {
		return errors.New("jabridge service is not connected")
	}
	if err := syncTUIState(client); err != nil {
		return err
	}
	firstScanComplete.Store(true)
	return nil
}

func runTUIServiceSync(ctx context.Context, backend *tuiIPCBackend) {
	defer history.CapturePanic(history.Event{Component: "tui", Action: "connect"})
	for {
		client := backend.clientSnapshot()
		if client == nil {
			return
		}
		subscribeContext, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := client.Subscribe(subscribeContext)
		cancel()
		if err != nil {
			if !reconnectTUIService(ctx, backend) {
				return
			}
			continue
		}

		refresh := time.NewTicker(2 * time.Second)
		keepalive := time.NewTicker(20 * time.Second)
		connected := true
		for connected {
			select {
			case <-ctx.Done():
				refresh.Stop()
				keepalive.Stop()
				return
			case <-client.Done():
				connected = false
			case event := <-client.Notifications():
				switch event.Method {
				case "device.attached", "device.detached", "device.battery.update", "device.pairing.update", "sound.changed":
					_ = syncTUIState(client)
				}
			case <-refresh.C:
				if err := syncTUIState(client); err != nil {
					connected = false
				}
			case <-keepalive.C:
				pingContext, stop := context.WithTimeout(ctx, 3*time.Second)
				err := client.Ping(pingContext)
				stop()
				if err != nil {
					connected = false
				}
			}
		}
		refresh.Stop()
		keepalive.Stop()
		if !reconnectTUIService(ctx, backend) {
			return
		}
	}
}

func reconnectTUIService(ctx context.Context, backend *tuiIPCBackend) bool {

	finish := history.Begin(history.Event{Component: "tui", Action: "reconnect"})
	var reconnectErr error
	defer history.EndDeferred(finish, &reconnectErr)
	setStatus("Service disconnected. Reconnecting...", true)
	client, err := ipc.DialWithRetry(ctx, backend.socket)
	if err != nil {
		reconnectErr = err
		return false
	}
	backend.replaceClient(client)
	if err := syncTUIState(client); err != nil {
		reconnectErr = err
		_ = client.Close()
		return false
	}
	setStatus("Service reconnected", false)
	return true
}

func syncTUIState(client *ipc.Client) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var sound pipewire.SoundState
	if err := client.Call(ctx, "sound.list", nil, &sound); err != nil {
		sound = pipewire.SoundState{Error: "Sound unavailable; update and restart the service"}
	}
	updateSoundView(sound)
	var deviceInfos []ipc.DeviceInfo
	if err := client.Call(ctx, "devices.list", nil, &deviceInfos); err != nil {
		return err
	}
	var pairings []ipc.PairedDeviceInfo
	_ = client.Call(ctx, "bt.list", nil, &pairings)
	var features ipc.FeatureInfo
	_ = client.Call(ctx, "device.features", nil, &features)
	replaceTUIDeviceState(deviceInfos, pairings, features)
	return nil
}

func replaceTUIDeviceState(infos []ipc.DeviceInfo, pairings []ipc.PairedDeviceInfo, features ipc.FeatureInfo) {
	manager := make(devices, len(infos))
	serviceDongle, serviceHeadset := -1, -1
	for _, info := range infos {
		connection := deviceConnectionType_USB
		if info.Connection == "dongle" {
			connection = deviceConnectionType_BT
		}
		device := &jabra_DeviceInfo{
			deviceID: info.ID, deviceName: info.Name, productID: info.PID,
			instance: info.Instance, controlTopology: info.Topology,
			vendorID: jabraVendorID, isDongle: info.IsDongle, searchConnect: info.SearchConnect, boundReset: info.BoundReset,
			variantType: info.Variant, firmwareVersion: info.Firmware,
			firmwareIdentity: info.FirmwareIdentity,
			deviceConnection: connection, parentDeviceID: info.ParentID,
			featureFlags: &featureFlags{
				busyLight: features.BusyLight, factoryReset: features.FactoryReset,
				pairingList: features.PairingList, remoteMMI: features.RemoteMMI,
				musicEqualizer: features.MusicEQ, onHeadDetection: features.OnHeadDetect,
			},
		}
		device.batteryStatus = batteryStatusFromIPC(info.Battery)
		for _, part := range info.Parts {
			device.controlParts = append(device.controlParts, controlPart{Role: part.Role, Address: part.Address, Variant: part.Variant, Firmware: part.Firmware, Ready: part.Ready})
		}
		manager[int(info.ID)] = device
		if info.Selected {
			if info.IsDongle {
				serviceDongle = int(info.ID)
			} else {
				serviceHeadset = int(info.ID)
			}
		}
	}
	deviceStateMu.Lock()
	oldDongle, oldHeadset := selectedDongle, selectedHeadset
	newDongle := selectedDongle
	newHeadset := selectedHeadset
	if serviceDongle >= 0 {
		newDongle = serviceDongle
	} else if current := manager[newDongle]; current == nil || !current.isDongle {
		newDongle = firstDeviceIndexIn(manager, true)
	}
	if serviceHeadset >= 0 {
		newHeadset = serviceHeadset
	} else if current := manager[newHeadset]; current == nil || current.isDongle {
		newHeadset = firstDeviceIndexIn(manager, false)
	}
	// Attach bt.list pairings deterministically to the active dongle instead of
	// whichever dongle random map iteration visits first.
	if target := manager[newDongle]; target != nil && target.isDongle {
		list := &pairingList{count: uint16(len(pairings)), listType: pairedDevices}
		for _, pairing := range pairings {
			list.pairedDevices = append(list.pairedDevices, pairedDevice{
				deviceName: pairing.Name, isConnected: pairing.Connected, databaseIndex: uint16(pairing.ID),
			})
		}
		target.pairingList = list
		if len(pairings) > 0 {
			target.featureFlags.pairingList = true
		}
	}
	changed := !reflect.DeepEqual(deviceManager, manager) || oldDongle != newDongle || oldHeadset != newHeadset
	deviceManager = manager
	selectedDongle = newDongle
	selectedHeadset = newHeadset
	deviceStateMu.Unlock()
	if changed {
		requestUIRedraw()
	}
}

func firstDeviceIndexIn(manager devices, dongle bool) int {
	selected := -1
	for id, device := range manager {
		if device != nil && device.isDongle == dongle && (selected < 0 || id < selected) {
			selected = id
		}
	}
	return selected
}

func batteryStatusFromIPC(info *ipc.BatteryInfo) *batteryStatus {
	if info == nil || info.Level > 100 {
		return nil
	}
	status := &batteryStatus{
		levelInPercent: info.Level, charging: info.Charging,
		batteryLow: info.Low, component: batteryComponent(info.Component),
	}
	for _, component := range info.Components {
		if component.Level > 100 {
			continue
		}
		status.components = append(status.components, batteryComponentStatus{
			label: component.Name, levelInPercent: component.Level,
			charging: component.Charging, component: batteryComponent(component.Component),
		})
	}
	return status
}

func loadIPCSettings(scope settingScope) ([]menuItem, []deviceSettingValue, error) {
	deviceName := settingScopeName(scope)
	var response []ipc.SettingInfo
	if err := tuiIPCCall("settings.list", map[string]string{"device": deviceName}, &response); err != nil {
		return nil, nil, err
	}
	device, exists := selectedSettingsDevice(scope)
	if !exists {
		return nil, nil, fmt.Errorf("no %s connected", deviceName)
	}
	connection := tuiDeviceConnectionLabel(device)
	firmwareVer := device.firmwareVersion
	if scope == settingScopeController {
		if part, ok := findControlPart(device, "controller"); ok && strings.TrimSpace(part.Firmware) != "" {
			firmwareVer = part.Firmware
		}
	}
	lines := []menuItem{{id: -1, label: infoLine("Device", device.deviceName)}}
	if scope == settingScopeController {
		lines = append(lines, menuItem{id: -1, label: infoLine("Part", "Link Call Control")})
	}
	if scope != settingScopeDongle {
		lines = append(lines, menuItem{id: -1, label: infoLine("Connection", connection)})
	}
	lines = append(lines,
		menuItem{id: -1, label: infoLine("USB ID", fmt.Sprintf("0b0e:%04x", device.productID))},
		menuItem{id: -1, label: infoLine("Firmware", valueOrUnknown(firmwareVer))},
	)
	if scope == settingScopeDongle {
		lines = append(lines,
			menuItem{id: -1, label: infoLine("Remembered devices", fmt.Sprint(len(responsePairingList(device))))},
		)
	}
	values := make([]deviceSettingValue, 0, len(response))
	for _, setting := range response {
		if scope == settingScopeHeadset && setting.Component == "controller" {
			continue
		}
		editable := setting.Editable
		label := setting.Label
		if editable && setting.Target == nil {
			editable = false
			label += " (reload to edit)"
		}
		remote := &remoteSettingValue{
			Device: setting.Device, Key: setting.Key, Label: label,
			Value: setting.Value, Editable: editable,
			Choices: append([]string(nil), setting.Choices...),
			Help:    setting.Help,
			Group:   setting.Group, RequiresRestart: setting.RequiresRestart,
			Support: setting.Support,
			Kind:    setting.Kind, MaxBytes: setting.MaxBytes,
			Numeric: setting.Numeric, HasBounds: setting.HasBounds,
			Min: setting.Min, Max: setting.Max,
			Target:     setting.Target,
			MayRestart: setting.MayRestart,
			Component:  setting.Component,
		}
		values = append(values, deviceSettingValue{Remote: remote})
	}
	if scope == settingScopeHeadset {
		if row, ok := loadIPCClockRow(device, response); ok {
			values = append([]deviceSettingValue{row}, values...)
		}
	}
	return lines, values, nil
}

func hasClockSettingKey(remoteSettings []ipc.SettingInfo) bool {
	for _, setting := range remoteSettings {
		if setting.Key == "time-format" || setting.Key == "24-hour-format" {
			return true
		}
	}
	return false
}

func clockTargetIDForTUI(device *jabra_DeviceInfo, remoteSettings []ipc.SettingInfo) (uint16, bool) {
	if device == nil || device.isDongle {
		return 0, false
	}
	if device.deviceConnection == deviceConnectionType_USB {
		if isEngage75ClockBasePID(device.productID) || hasClockSettingKey(remoteSettings) {
			return device.deviceID, true
		}
		return 0, false
	}
	if device.deviceConnection == deviceConnectionType_BT {
		if parent := deviceForID(device.parentDeviceID); parent != nil && !parent.isDongle && parent.deviceConnection == deviceConnectionType_USB {
			if isEngage75ClockBasePID(parent.productID) || hasClockSettingKey(remoteSettings) {
				return parent.deviceID, true
			}
		}
	}
	return 0, false
}

func serviceSupportsClock() bool {
	caps, err := currentTUIBackend().serviceCapabilities()
	if err != nil {
		return false
	}
	return slices.Contains(caps.Reads, "device.clock") && slices.Contains(caps.Changes, "device.sync_clock")
}

func loadIPCClockRow(device *jabra_DeviceInfo, remoteSettings []ipc.SettingInfo) (deviceSettingValue, bool) {
	targetID, ok := clockTargetIDForTUI(device, remoteSettings)
	if !ok || !serviceSupportsClock() {
		return deviceSettingValue{}, false
	}
	var info ipc.ClockInfo
	if err := tuiIPCCall("device.clock", map[string]uint16{"id": targetID}, &info); err != nil || strings.TrimSpace(info.Time) == "" {
		return deviceSettingValue{}, false
	}
	return clockSettingRow(info, true), true
}

func syncIPCClock(deviceID uint16) (ipc.ClockSyncResult, error) {
	var result ipc.ClockSyncResult
	if err := tuiIPCCall("device.sync_clock", map[string]uint16{"id": deviceID}, &result); err != nil {
		return ipc.ClockSyncResult{}, err
	}
	return result, nil
}

func responsePairingList(device *jabra_DeviceInfo) []pairedDevice {
	if device == nil || device.pairingList == nil {
		return nil
	}
	return device.pairingList.pairedDevices
}

type pendingSettingReadback struct {
	scope     settingScope
	key       string
	component string
	updated   ipc.SettingInfo
	fallback  string
}

var (
	pendingReadbackMu sync.Mutex
	pendingReadbacks  = map[settingScope]pendingSettingReadback{}
)

func scopeForRemoteSetting(remote *remoteSettingValue) settingScope {
	if remote == nil {
		return settingScopeHeadset
	}
	if remote.Device == "dongle" {
		return settingScopeDongle
	}
	if remote.Component == "controller" || remote.Device == "controller" {
		return settingScopeController
	}
	return settingScopeHeadset
}

func recordPendingSettingReadback(setting deviceSettingValue, updated ipc.SettingInfo, fallback string) {
	if setting.Remote == nil {
		return
	}
	scope := scopeForRemoteSetting(setting.Remote)
	pendingReadbackMu.Lock()
	pendingReadbacks[scope] = pendingSettingReadback{
		scope:     scope,
		key:       setting.Remote.Key,
		component: setting.Remote.Component,
		updated:   updated,
		fallback:  fallback,
	}
	pendingReadbackMu.Unlock()
}

func consumePendingSettingReadback(scope settingScope) (pendingSettingReadback, bool) {
	pendingReadbackMu.Lock()
	defer pendingReadbackMu.Unlock()
	entry, ok := pendingReadbacks[scope]
	if ok {
		delete(pendingReadbacks, scope)
	}
	return entry, ok
}

func clearPendingSettingReadback(scope settingScope) {
	pendingReadbackMu.Lock()
	delete(pendingReadbacks, scope)
	pendingReadbackMu.Unlock()
}

func setIPCSettingReadback(setting deviceSettingValue, value string) (ipc.SettingInfo, error) {
	if setting.Remote == nil {
		return ipc.SettingInfo{}, errors.New("setting is not an IPC setting")
	}
	if setting.Remote.Target == nil {
		return ipc.SettingInfo{}, errors.New("device binding is missing; reload settings before editing")
	}
	params := map[string]any{
		"device":   setting.Remote.Device,
		"key":      setting.Remote.Key,
		"value":    value,
		"target":   setting.Remote.Target,
		"previous": setting.Remote.Value,
	}
	var updated ipc.SettingInfo
	if err := tuiIPCCall("settings.set", params, &updated); err != nil {
		return ipc.SettingInfo{}, err
	}
	return updated, nil
}

func setIPCSetting(setting deviceSettingValue, value string) error {
	updated, err := setIPCSettingReadback(setting, value)
	if err != nil {
		return err
	}
	recordPendingSettingReadback(setting, updated, value)
	return nil
}

func loadIPCButtonsStatus() (buttons.Status, error) {
	var state buttons.Status
	if err := tuiIPCCall("buttons.status", nil, &state); err != nil {
		return buttons.Status{}, err
	}
	return state, nil
}

func configureIPCButtonsMode(mode string) (buttons.Status, error) {
	var state buttons.Status
	if err := tuiIPCCall("buttons.configure", map[string]string{"mode": mode}, &state); err != nil {
		return buttons.Status{}, err
	}
	return state, nil
}

func loadIPCBusylightStatus() (ipc.BusylightStatus, error) {
	var status ipc.BusylightStatus
	if err := tuiIPCCall("device.busylight", nil, &status); err != nil {
		return ipc.BusylightStatus{}, err
	}
	return status, nil
}

func setIPCBusylightMode(mode string) (ipc.BusylightStatus, error) {
	var status ipc.BusylightStatus
	if err := tuiIPCCall("device.busylight", map[string]string{"mode": mode}, &status); err != nil {
		return ipc.BusylightStatus{}, err
	}
	return status, nil
}

func loadIPCDiagnostics(deviceID uint16) ([]ipc.DiagnosticCheck, error) {
	var checks []ipc.DiagnosticCheck
	if err := tuiIPCCall("diagnostics.device", map[string]uint16{"id": deviceID}, &checks); err != nil {
		return nil, err
	}
	return checks, nil
}

func runIPCAction(method string, params any) error {
	var result map[string]bool
	return tuiIPCCall(method, params, &result)
}

func firmwareVersionForTUI(device *jabra_DeviceInfo) (string, error) {
	if currentTUIBackend() == nil {
		return readFirmwareVersion(device)
	}
	if device == nil || strings.TrimSpace(device.firmwareVersion) == "" {
		return "", errors.New("firmware version unavailable")
	}
	return device.firmwareVersion, nil
}
