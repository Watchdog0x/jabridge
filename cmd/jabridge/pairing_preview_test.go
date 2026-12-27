package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
)

func TestSupportedDonglePairingOpenedAndUnsupportedStayDisabled(t *testing.T) {
	for _, pid := range []uint16{0x2e50, 0x2e51, 0x2e56, 0x2e57} {
		policy := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid})
		if !supportsValidatedPairingReads(pid) || !policy.SearchConnect || !policy.RememberedWrites || !policy.ForgetWrites || !policy.BoundSearch || !usesDualModeSearch(&jabra_DeviceInfo{isDongle: true, productID: pid}) {
			t.Fatalf("Link 390 %04x full pairing policy missing: %+v", pid, policy)
		}
		if supportsValidatedFactoryReset(pid) {
			t.Fatalf("Link 390 %04x should not use legacy factory reset", pid)
		}
	}
	for _, pid := range []uint16{0x245d, 0x245e, 0x24ae, 0x24c7, 0x24c8, 0x24c9, 0x24ca, 0x24e9} {
		policy := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid})
		if !supportsValidatedPairingReads(pid) || !policy.SearchConnect || !policy.RememberedWrites || !policy.ForgetWrites || !supportsValidatedFactoryReset(pid) {
			t.Fatalf("Link 370/380 %04x full controls missing: %+v", pid, policy)
		}
	}
	for _, pid := range []uint16{0x1131, 0xa345, 0xffff} {
		if supportsValidatedPairingReads(pid) || pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}).SearchConnect || supportsExperimentalDongleWrites(pid) || supportsValidatedFactoryReset(pid) {
			t.Fatalf("unsupported dongle %04x gained access", pid)
		}
	}
}

func TestReadOnlyPairingShortcutsNeverDispatchMutations(t *testing.T) {
	for _, test := range []struct {
		name              string
		screen            int
		event             keyEvent
		connected, forget bool
		method            string
	}{
		{"search-enter", screenSearch, keyEnter, false, false, "bt.search.connect"},
		{"search-action", screenSearch, keyAction1, false, false, "bt.search.connect"},
		{"remembered-enter-disconnected", screenPairedDevices, keyEnter, false, false, "bt.connect"},
		{"remembered-action-disconnected", screenPairedDevices, keyAction1, false, false, "bt.connect"},
		{"remembered-enter-connected", screenPairedDevices, keyEnter, true, false, "bt.disconnect"},
		{"remembered-action-connected", screenPairedDevices, keyAction1, true, false, "bt.disconnect"},
		{"armed-forget", screenPairedDevices, keyAction2, false, true, "bt.forget"},
	} {
		for _, target := range []struct {
			pid           uint16
			searchConnect bool
		}{{0xa345, false}, {0x2e50, false}, {0x2e50, true}, {0x2e51, true}, {0x2e56, false}, {0x2e56, true}, {0x24c9, false}, {0x24c9, true}, {0x2e57, true}} {
			pid := target.pid
			t.Run(fmt.Sprintf("%s/%04x/%t", test.name, pid, target.searchConnect), func(t *testing.T) {
				withMenuState(t)
				withDeviceState(t, make(devices), -1, -1)
				oldList, oldState, oldContext, oldBackend := searchDeviceList, searchViewState, uiResultContext, currentTUIBackend()
				t.Cleanup(func() {
					searchDeviceList, searchViewState, uiResultContext = oldList, oldState, oldContext
					setTUIBackend(oldBackend)
				})
				width, height = 100, 30
				menuState = test.screen
				currentSelection = 0
				uiResultContext = context.Background()
				entry := pairedDevice{deviceName: "Test headset", isConnected: test.connected}
				addDevice(&jabra_DeviceInfo{productID: pid, isDongle: true, searchConnect: target.searchConnect, deviceName: "Jabra Link", pairingList: &pairingList{pairedDevices: []pairedDevice{entry}}})
				searchDeviceList = &pairingList{pairedDevices: []pairedDevice{entry}}
				searchViewState = ipc.SearchState{State: "complete", Session: strings.Repeat("a", 32)}
				if test.forget {
					forgetConfirmKey = "0:Test headset"
					forgetConfirmUntil = time.Now().Add(time.Minute)
				}
				backend, pipes := newTUIActionPipeBackend(t)
				setTUIBackend(backend)
				requests := make(chan string, 2)
				done := make(chan struct{})
				go func() {
					defer close(done)
					server, ok := pipes.Accept()
					if !ok {
						return
					}
					// The action client closes after consuming its reply; pipes.Close owns the server endpoint.
					var request ipc.Request
					if json.NewDecoder(server).Decode(&request) == nil {
						requests <- request.Method
						_ = json.NewEncoder(server).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]bool{"ok": true}})
					}
				}()
				t.Cleanup(func() { pipes.Close(); <-done })
				results := make(chan actionResult, 2)
				if test.event == keyEnter {
					handleEnterKey(results)
				} else {
					handleActionKey(test.event, results)
				}
				blocked := pid == 0xa345 || (test.screen == screenSearch && requiresAdvertisedSearchConnect(pid) && !target.searchConnect)
				if blocked {
					// Dispatch schedules a UI activity synchronously before its
					// goroutine. No activity therefore also rules out a late send.
					if uiBusy() || len(results) != 0 || len(requests) != 0 {
						t.Fatal("read only shortcut scheduled or sent a mutation")
					}
					return
				}
				// Positive control: the same selectable entry and armed forget
				// must reach the exact mutation route for a writable dongle.
				select {
				case method := <-requests:
					if method != test.method {
						t.Fatal("wrong positive control mutation", method, test.method)
					}
				case <-time.After(time.Second):
					t.Fatal("positive control did not dispatch")
				}
				select {
				case result := <-results:
					endUIActivity(result.activityID)
					if result.err != nil {
						t.Fatal(result.err)
					}
				case <-time.After(time.Second):
					t.Fatal("positive control did not complete")
				}
			})
		}
	}
}

func TestReadOnlyPairingMenusDoNotOfferConnectForget(t *testing.T) {
	for _, pid := range []uint16{0xa345, 0x1131} {
		withMenuState(t)
		withDeviceState(t, make(devices), -1, -1)
		addDevice(&jabra_DeviceInfo{productID: pid, isDongle: true, deviceName: "Jabra Link", pairingList: &pairingList{}})
		if !rememberedPreviewIsReadOnly() {
			t.Fatalf("wrong preview UI scope for %04x", pid)
		}
		target := newRenderTarget(t, 100, 30)
		menuPairedDevices()
		text := ""
		for row := 1; row <= 30; row++ {
			text += rowText(target, row) + "\n"
		}
		if !strings.Contains(text, "read only") || strings.Contains(text, "Enter Connect") || strings.Contains(text, "Forget") {
			t.Fatalf("read only list offered a write for %04x: %s", pid, text)
		}
	}
}
