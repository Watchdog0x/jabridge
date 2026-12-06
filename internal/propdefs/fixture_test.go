package propdefs

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// A fixture records, for one device, the GNP exchanges Jabridge made for each
// property and the value Jabra's official SDK returned for the same property
// on the same device. testdata/*.json files are written by the capture test
// in cmd/jabridge on real hardware.
type fixtureFile struct {
	Device struct {
		Product  string `json:"product"`
		PID      string `json:"pid"`
		Variant  string `json:"variant"`
		Firmware string `json:"firmware"`
	} `json:"device"`
	SDK        map[string]string          `json:"sdk"`
	Properties map[string]fixtureProperty `json:"properties"`
}

type fixtureProperty struct {
	Exchanges     []fixtureExchange `json:"exchanges"`
	SDK           json.RawMessage   `json:"sdk"`
	SDKError      string            `json:"sdkError,omitempty"`
	JabridgeError string            `json:"jabridgeError,omitempty"`
}

type fixtureExchange struct {
	Class   byte   `json:"class"`
	Op      byte   `json:"op"`
	Request string `json:"request"`
	Reply   string `json:"reply"`
	Error   string `json:"error,omitempty"`
}

type replayQuerier struct {
	exchanges []fixtureExchange
	next      int
}

func (r *replayQuerier) Query(class, op byte, request []byte) ([]byte, error) {
	if r.next >= len(r.exchanges) {
		return nil, fmt.Errorf("no recorded exchange for %02x/%02x", class, op)
	}
	exchange := r.exchanges[r.next]
	r.next++
	if exchange.Class != class || exchange.Op != op || exchange.Request != hex.EncodeToString(request) {
		return nil, fmt.Errorf("recorded %02x/%02x/%s, asked %02x/%02x/%x", exchange.Class, exchange.Op, exchange.Request, class, op, request)
	}
	if exchange.Error != "" {
		return nil, fmt.Errorf("%s", exchange.Error)
	}
	reply, err := hex.DecodeString(exchange.Reply)
	if err != nil {
		return nil, err
	}
	return reply, nil
}

func TestReproducesOfficialSDKValues(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "*.json"))
	if len(files) == 0 {
		t.Skip("no device fixtures recorded")
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var fixture fixtureFile
			if err := json.Unmarshal(data, &fixture); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.ToLower(string(data)), "serial") {
				t.Fatal("fixture mentions a serial")
			}
			names := make([]string, 0, len(fixture.Properties))
			for name := range fixture.Properties {
				names = append(names, name)
			}
			sort.Strings(names)
			matched := 0
			for _, name := range names {
				recorded := fixture.Properties[name]
				property, ok := Lookup(name)
				if !ok {
					t.Errorf("%s: not in the embedded definitions", name)
					continue
				}
				if recorded.SDKError != "" || len(recorded.SDK) == 0 || len(recorded.Exchanges) == 0 {
					continue
				}
				value, err := Read(&replayQuerier{exchanges: recorded.Exchanges}, property)
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				var want, got any
				if err := json.Unmarshal(recorded.SDK, &want); err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: Jabridge read %s, the SDK read %s", name, encoded, recorded.SDK)
					continue
				}
				matched++
			}
			t.Logf("%s %s %s firmware %s: %d properties reproduce the SDK values", fixture.Device.Product, fixture.Device.PID, fixture.Device.Variant, fixture.Device.Firmware, matched)
			if matched == 0 {
				t.Fatal("fixture has no comparable property")
			}
		})
	}
}
