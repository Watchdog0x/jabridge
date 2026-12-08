package propdefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

type fakeQuerier struct {
	replies map[string][]byte
	calls   []Query
	err     error
}

func queryKey(class, op byte, request []byte) string {
	return fmt.Sprintf("%02x/%02x/%x", class, op, request)
}

func (f *fakeQuerier) Query(class, op byte, request []byte) ([]byte, error) {
	f.calls = append(f.calls, Query{Class: class, Op: op, Request: append([]byte(nil), request...)})
	if f.err != nil {
		return nil, f.err
	}
	reply, ok := f.replies[queryKey(class, op, request)]
	if !ok {
		return nil, fmt.Errorf("unexpected query %s", queryKey(class, op, request))
	}
	return reply, nil
}

func reply(class, op byte, request []byte, payload ...byte) map[string][]byte {
	return map[string][]byte{queryKey(class, op, request): payload}
}

func mustLookup(t *testing.T, name string) Property {
	t.Helper()
	p, ok := Lookup(name)
	if !ok {
		t.Fatalf("%s missing", name)
	}
	return p
}

// jsonValue normalizes numbers through JSON so int64 and float64 compare
// the way the official SDK's JSON output does.
func jsonValue(t *testing.T, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadDecodesRealDefinitions(t *testing.T) {
	tests := []struct {
		name    string
		replies map[string][]byte
		want    string // JSON
		query   Query
	}{
		{"radioPower", reply(0x13, 0x0e, nil, 0x01), `"normal"`, Query{Class: 0x13, Op: 0x0e}},
		{"sidetoneLevelDsp", reply(0x13, 0x7c, nil, 0x00, 0xfa), `"minus6dB"`, Query{Class: 0x13, Op: 0x7c}},
		{"ancAmbienceMode", reply(0x13, 0xbe, []byte{1}, 0x02), `"hearThrough"`, Query{Class: 0x13, Op: 0xbe, Request: []byte{1}}},
		{"softphoneIntegrationEnabled", reply(0x13, 0x4c, nil, 0x01), `true`, Query{Class: 0x13, Op: 0x4c}},
		{"powerSaveEnabled", reply(0x13, 0x1b, nil, 0xff), `false`, Query{Class: 0x13, Op: 0x1b}},
		{"24HourFormat", reply(0x13, 0x65, nil, 0x00), `true`, Query{Class: 0x13, Op: 0x65}},
		{"boomArmRotateInCallAction", reply(0x13, 0x98, nil, 0x03), `"mute"`, Query{Class: 0x13, Op: 0x98}},
		{"automaticAudioDetection", reply(0x0d, 0x0f, nil, 0x01), `"enabled"`, Query{Class: 0x0d, Op: 0x0f}},
		{"currentLanguage", reply(0x13, 0x08, nil, 0x09, 0x04), `1033`, Query{Class: 0x13, Op: 0x08}},
		{"inactivityDelay", reply(0x13, 0x90, nil, 0x60), `96`, Query{Class: 0x13, Op: 0x90}},
		{"batteryLevel", reply(0x12, 0x02, nil, 0x00, 0x50), `80`, Query{Class: 0x12, Op: 0x02}},
		{"skuId", reply(0x13, 0x1d, nil, []byte("27599-999-999")...), `"27599-999-999"`, Query{Class: 0x13, Op: 0x1d}},
		{"variantType", reply(0x02, 0x02, nil, 0x02, 0x01, 0x6d), `{"typeGroupValue":1,"typeIdentifier":109,"configVariant":0,"typeGroupName":"headset"}`, Query{Class: 0x02, Op: 0x02}},
		{"ancSoundModeLoop", reply(0x13, 0xbf, nil, 0x02, 0x02, 0x01), `["anc","hearThrough"]`, Query{Class: 0x13, Op: 0xbf}},
		{"equalizerConfig", reply(0x13, 0x7d, []byte{0}, 0x01, 0x00, 0x00, 30, 0x00, 0xb4, 0x00, 0x00, 0x06, 0xc2), `{"masterGain":0,"bands":[{"maxGain":7.5,"centerFrequency":60,"gain":0,"_Q":0.42236328125}]}`, Query{Class: 0x13, Op: 0x7d, Request: []byte{0}}},
		{"runtimeZoomMode", reply(0x26, 0x0b, nil, 0x01), `"intelligentZoom"`, Query{Class: 0x26, Op: 0x0b}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			q := &fakeQuerier{replies: test.replies}
			got, err := Read(q, mustLookup(t, test.name))
			if err != nil {
				t.Fatal(err)
			}
			var want any
			if err := json.Unmarshal([]byte(test.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(jsonValue(t, got), want) {
				t.Fatalf("value = %v, want %s", jsonValue(t, got), test.want)
			}
			if len(q.calls) != 1 || !reflect.DeepEqual(q.calls[0], test.query) {
				t.Fatalf("queries = %+v, want %+v", q.calls, test.query)
			}
		})
	}
}

func TestReadErrors(t *testing.T) {
	t.Run("translate miss", func(t *testing.T) {
		_, err := Read(&fakeQuerier{replies: reply(0x13, 0x0e, nil, 0x09)}, mustLookup(t, "radioPower"))
		if !errors.Is(err, ErrValue) {
			t.Fatalf("got %v, want ErrValue", err)
		}
	})
	t.Run("short reply", func(t *testing.T) {
		_, err := Read(&fakeQuerier{replies: reply(0x13, 0x7c, nil, 0x00)}, mustLookup(t, "sidetoneLevelDsp"))
		if !errors.Is(err, ErrValue) {
			t.Fatalf("got %v, want ErrValue", err)
		}
	})
	t.Run("device error", func(t *testing.T) {
		sentinel := errors.New("GNP NAK")
		_, err := Read(&fakeQuerier{err: sentinel}, mustLookup(t, "radioPower"))
		if !errors.Is(err, ErrDevice) || !errors.Is(err, sentinel) {
			t.Fatalf("got %v, want wrapped ErrDevice and sentinel", err)
		}
	})
	t.Run("ineligible sends nothing", func(t *testing.T) {
		q := &fakeQuerier{}
		_, err := Read(q, mustLookup(t, "getRebootPermission"))
		if !errors.Is(err, ErrUnsupported) || len(q.calls) != 0 {
			t.Fatalf("got %v with %d queries", err, len(q.calls))
		}
	})
}

func TestFirstQuery(t *testing.T) {
	query, ok := FirstQuery(mustLookup(t, "ancAmbienceMode"))
	if !ok || !reflect.DeepEqual(query, Query{Class: 0x13, Op: 0xbe, Request: []byte{1}}) {
		t.Fatalf("got %+v %v", query, ok)
	}
	hdrQuery, ok := FirstQuery(mustLookup(t, "hdrEnabled"))
	if !ok || !reflect.DeepEqual(hdrQuery, Query{Address: 2, Class: 0x26, Op: 0x0a}) {
		t.Fatalf("hdrEnabled first query = %+v %v", hdrQuery, ok)
	}
	if _, ok := FirstQuery(mustLookup(t, "getRebootPermission")); ok {
		t.Fatal("ineligible property reported a query")
	}
}

func TestReadAddressedDefinitions(t *testing.T) {
	tests := []struct {
		name    string
		address byte
		class   byte
		op      byte
		request []byte
		reply   []byte
		want    any
	}{
		{"baseSmartRingerEnabled", 1, 0x13, 0xda, nil, []byte{1}, true},
		{"hdrEnabled", 2, 0x26, 0x0a, nil, []byte{1}, true},
		{"runtimeZoomMode2", 2, 0x26, 0x0b, nil, []byte{2}, "activeSpeaker"},
		{"whiteboardZoomEnabled", 2, 0x26, 0x18, nil, []byte{1}, true},
		{"cameraZoom", 2, 0x26, 0x19, nil, []byte{0x64, 0x00}, int64(100)},
		{"controllerRingerVolume", 3, 0x13, 0x03, []byte{0}, []byte{0, 2}, int64(2)},
		{"secondaryDeviceVoicePrompts", 4, 0x13, 0x3a, nil, []byte{1}, "voice"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := mustLookup(t, tc.name)
			// Non-addressed Querier must refuse without sending.
			called := false
			if _, err := Read(QuerierFunc(func(byte, byte, []byte) ([]byte, error) {
				called = true
				return tc.reply, nil
			}), p); !errors.Is(err, ErrUnsupported) || called {
				t.Fatalf("non-addressed querier = %v, called=%v, want ErrUnsupported and no call", err, called)
			}
			var gotAddr, gotClass, gotOp byte
			got, err := Read(AddressedQuerierFunc(func(addr, class, op byte, req []byte) ([]byte, error) {
				gotAddr, gotClass, gotOp = addr, class, op
				if !reflect.DeepEqual(req, tc.request) {
					return nil, fmt.Errorf("request %x != %x", req, tc.request)
				}
				return tc.reply, nil
			}), p)
			if err != nil {
				t.Fatal(err)
			}
			if gotAddr != tc.address || gotClass != tc.class || gotOp != tc.op || !ValuesEqual(got, tc.want) {
				t.Fatalf("got (%d %02x/%02x %#v), want (%d %02x/%02x %#v)", gotAddr, gotClass, gotOp, got, tc.address, tc.class, tc.op, tc.want)
			}
		})
	}
}

func TestPaths(t *testing.T) {
	env := map[string]any{}
	if err := setPath(env, "return", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := setPath(env, "return.nested.value", int64(7)); err != nil {
		t.Fatal(err)
	}
	if err := setPath(env, "list", []any{int64(1), int64(2)}); err != nil {
		t.Fatal(err)
	}
	if got := getPath(env, "return.nested.value"); got != int64(7) {
		t.Fatalf("nested = %v", got)
	}
	if got := getPath(env, "list[1]"); got != int64(2) {
		t.Fatalf("index = %v", got)
	}
	if got := getPath(env, "list[5]"); got != nil {
		t.Fatalf("out of range = %v", got)
	}
	if got := getPath(env, "nowhere"); got != nil {
		t.Fatalf("nowhere = %v", got)
	}
	if err := setPath(env, "list[0]", int64(3)); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("list write = %v", err)
	}
	if err := setPath(env, "return.nested.value.deeper", 1); !errors.Is(err, ErrValue) {
		t.Fatalf("write through scalar = %v", err)
	}
}

func FuzzRead(f *testing.F) {
	names := []string{"radioPower", "sidetoneLevelDsp", "ancAmbienceMode", "variantType", "ancSoundModeLoop", "equalizerConfig", "batteryLevel", "boomArmRotateInCallAction"}
	f.Add(0, []byte{0x01})
	f.Add(3, []byte{0x02, 0x01, 0x6d})
	f.Add(5, []byte{0x01, 0x00, 0x00, 30, 0x00, 0xb4})
	f.Fuzz(func(t *testing.T, index int, payload []byte) {
		p, ok := Lookup(names[((index%len(names))+len(names))%len(names)])
		if !ok {
			t.Skip()
		}
		_, _ = Read(QuerierFunc(func(byte, byte, []byte) ([]byte, error) { return payload, nil }), p)
	})
}
