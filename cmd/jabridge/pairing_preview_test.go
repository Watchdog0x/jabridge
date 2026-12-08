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

func TestUnconfirmedLink390PairingStaysDisabled(t *testing.T) {
	policy := pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: 0x2e56})
	if !supportsValidatedPairingReads(0x2e56) || !policy.SearchConnect || !policy.BoundSearch || !usesDualModeSearch(&jabra_DeviceInfo{isDongle: true, productID: 0x2e56}) {
		t.Fatalf("Link 390 2e56 fresh pairing or dual-mode search lost: %+v", policy)
	}
	if policy.RememberedWrites || supportsExperimentalDongleWrites(0x2e56) || supportsValidatedFactoryReset(0x2e56) {
		t.Fatal("Link 390 2e56 fresh pairing enabled remembered/reset writes")
	}
	for _, pid := range []uint16{0x2e50, 0x2e51} {
		if supportsValidatedPairingReads(pid) || pairingPolicyFor(&jabra_DeviceInfo{isDongle: true, productID: pid}).SearchConnect || supportsExperimentalDongleWrites(pid) || supportsValidatedFactoryReset(pid) {
			t.Fatal("unrelated Link390 variant gained access")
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
		}{{0x2e56, false}, {0x2e56, true}, {0x24c9, false}, {0x24c9, true}, {0x2e57, true}} {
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
				if (pid == 0x2e56 || pid == 0x24c9) && (test.screen != screenSearch || !target.searchConnect) {
					// Dispatch schedules a UI activity synchronously before its
					// goroutine. No activity therefore also rules out a late send.
					if uiBusy() || len(results) != 0 || len(requests) != 0 {
						t.Fatal("read-only shortcut scheduled or sent a mutation")
					}
					return
				}
				// Positive control: the same selectable entry and armed forget
				// must reach the exact mutation route for a writable dongle.
				select {
				case method := <-requests:
					if method != test.method {
						t.Fatal("wrong positive-control mutation", method, test.method)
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
	withMenuState(t)
	withDeviceState(t, make(devices), -1, -1)
	addDevice(&jabra_DeviceInfo{productID: 0x2e56, isDongle: true, deviceName: "Jabra Link 390", pairingList: &pairingList{}})
	if !rememberedPreviewIsReadOnly() {
		t.Fatal("wrong preview UI scope")
	}
	target := newRenderTarget(t, 100, 30)
	menuPairedDevices()
	text := ""
	for row := 1; row <= 30; row++ {
		text += rowText(target, row) + "\n"
	}
	if !strings.Contains(text, "read only") || strings.Contains(text, "Enter Connect") || strings.Contains(text, "Forget") {
		t.Fatal("read-only list offered a write", text)
	}
}
