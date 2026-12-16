package main

import (
	"strings"
	"testing"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
)

// fakeDongleSearchAPI records the pairing search calls the IPC layer makes.
// Embedding jabraAPIBridge supplies the rest of the ipc.API methods; the tests
// below only reach the search endpoints, so no hardware is touched.
type fakeDongleSearchAPI struct {
	jabraAPIBridge
	searchStarted bool
	searchStopped bool
	connected     int
	session       string
	connects      int
	state         ipc.SearchState
}

func (f *fakeDongleSearchAPI) SearchNewDevices() error {
	f.searchStarted = true
	return nil
}

func (f *fakeDongleSearchAPI) GetSearchState() ipc.SearchState { return f.state }

func (f *fakeDongleSearchAPI) StopSearch() error {
	f.searchStopped = true
	return nil
}

func (f *fakeDongleSearchAPI) ConnectSearchDevice(index int) error { return nil }

func (f *fakeDongleSearchAPI) ConnectSearchDeviceBound(index int, session string) error {
	f.connects++
	f.connected = index
	f.session = session
	return nil
}

func TestIPCBTPairingFlow(t *testing.T) {
	session := strings.Repeat("a", 32)
	api := &fakeDongleSearchAPI{state: ipc.SearchState{
		State:    "complete",
		Count:    1,
		Session:  session,
		DeviceID: 0,
		Devices:  []ipc.PairedDeviceInfo{{ID: 0, Name: "Jabra Evolve3 75"}},
	}}
	client := policyIPCClient(t, api)

	if err := runIPCBT(client, []string{"search"}); err != nil {
		t.Fatal(err)
	}
	if !api.searchStarted {
		t.Fatal("bt.search did not reach SearchNewDevices")
	}

	if err := runIPCBT(client, []string{"status"}); err != nil {
		t.Fatal(err)
	}

	if err := runIPCBT(client, []string{"connect", "0", session}); err != nil {
		t.Fatal(err)
	}
	if api.connects != 1 || api.connected != 0 || api.session != session {
		t.Fatalf("connect call = %d connects, index %d, session %q", api.connects, api.connected, api.session)
	}

	if err := runIPCBT(client, []string{"stop"}); err != nil {
		t.Fatal(err)
	}
	if !api.searchStopped {
		t.Fatal("bt.search.stop did not reach StopSearch")
	}
}

func TestIPCBTPairingRejectsInvalidParameters(t *testing.T) {
	api := &fakeDongleSearchAPI{}
	client := policyIPCClient(t, api)
	session := strings.Repeat("a", 32)

	cases := []struct {
		name string
		args []string
	}{
		{"no subcommand", nil},
		{"unknown subcommand", []string{"find"}},
		{"search with argument", []string{"search", "extra"}},
		{"status with argument", []string{"status", "extra"}},
		{"stop with argument", []string{"stop", "extra"}},
		{"connect without session", []string{"connect", "0"}},
		{"connect with extra argument", []string{"connect", "0", session, "extra"}},
		{"connect with non-numeric index", []string{"connect", "abc", session}},
		{"connect with index too large", []string{"connect", "64", session}},
		{"connect with short session", []string{"connect", "0", "short"}},
		{"connect with long session", []string{"connect", "0", session + "a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := runIPCBT(client, tc.args); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
	if api.connects != 0 {
		t.Fatalf("invalid parameters reached the pairing layer %d time(s)", api.connects)
	}
}
