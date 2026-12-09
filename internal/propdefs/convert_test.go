package propdefs

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func converter(t *testing.T, text string) ByteConverter {
	t.Helper()
	var c ByteConverter
	if err := json.Unmarshal([]byte(text), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func valueConverter(t *testing.T, text string) JSONConverter {
	t.Helper()
	var c JSONConverter
	if err := json.Unmarshal([]byte(text), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestByteDecode(t *testing.T) {
	tests := []struct {
		name string
		conv string
		data []byte
		want any
		rest int
	}{
		{"u8", `{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}`, []byte{0xfa, 0x01}, int64(250), 1},
		{"s8", `{"typeName":"number","isLittleEndian":true,"isSigned":true,"sizeByte":1}`, []byte{0xfa}, int64(-6), 0},
		{"u16le", `{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":2}`, []byte{0x34, 0x12}, int64(0x1234), 0},
		{"s16be", `{"typeName":"number","isLittleEndian":false,"isSigned":true,"sizeByte":2}`, []byte{0xff, 0xfe}, int64(-2), 0},
		{"u32be", `{"typeName":"number","isLittleEndian":false,"isSigned":false,"sizeByte":4}`, []byte{0x00, 0x01, 0x00, 0x00}, int64(65536), 0},
		{"string whole", `{"typeName":"string","encoding":"ascii","isLengthPrefixed":false,"isNullTerminated":false}`, []byte("abc"), "abc", 0},
		{"string padded", `{"typeName":"string","encoding":"ascii","isLengthPrefixed":false,"isNullTerminated":false}`, []byte("14208-41\x00"), "14208-41", 0},
		{"string prefixed", `{"typeName":"string","encoding":"ascii","isLengthPrefixed":true,"isNullTerminated":false}`, []byte{2, 'h', 'i', 'x'}, "hi", 1},
		{"string terminated", `{"typeName":"string","encoding":"ascii","isLengthPrefixed":false,"isNullTerminated":true}`, []byte{'h', 'i', 0, 'x'}, "hi", 1},
		{"object", `{"typeName":"jsonObject","fields":[{"fieldName":"_","convert":{"typeName":"skip","byteCount":1}},{"fieldName":"v","convert":{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}}]}`, []byte{9, 5}, map[string]any{"v": int64(5)}, 0},
		{"list prefixed", `{"typeName":"list","isLengthPrefixed":true,"convert":{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}}`, []byte{2, 7, 8, 9}, []any{int64(7), int64(8)}, 1},
		{"list fixed", `{"typeName":"list","isLengthPrefixed":false,"fixedLength":2,"convert":{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}}`, []byte{7, 8, 9}, []any{int64(7), int64(8)}, 1},
		{"list rest", `{"typeName":"list","isLengthPrefixed":false,"convert":{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":2}}`, []byte{1, 0, 2, 0}, []any{int64(1), int64(2)}, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, rest, err := converter(t, test.conv).decode(test.data)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) || len(rest) != test.rest {
				t.Fatalf("got %#v rest %d, want %#v rest %d", got, len(rest), test.want, test.rest)
			}
		})
	}
	for name, test := range map[string]struct {
		conv string
		data []byte
	}{
		"short number":     {`{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":2}`, []byte{1}},
		"bad prefix":       {`{"typeName":"string","encoding":"ascii","isLengthPrefixed":true,"isNullTerminated":false}`, []byte{5, 'a'}},
		"short fixed list": {`{"typeName":"list","isLengthPrefixed":false,"fixedLength":3,"convert":{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}}`, []byte{1}},
		"short skip":       {`{"typeName":"skip","byteCount":2}`, []byte{1}},
		"invalid utf8":     {`{"typeName":"string","encoding":"utf-8","isLengthPrefixed":false,"isNullTerminated":false}`, []byte{0xff}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := converter(t, test.conv).decode(test.data); !errors.Is(err, ErrValue) {
				t.Fatalf("got %v, want ErrValue", err)
			}
		})
	}
}

func TestByteEncode(t *testing.T) {
	tests := []struct {
		name  string
		conv  string
		value any
		want  []byte
	}{
		{"u8", `{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}`, int64(1), []byte{1}},
		{"s16le", `{"typeName":"number","isLittleEndian":true,"isSigned":true,"sizeByte":2}`, int64(-2), []byte{0xfe, 0xff}},
		{"u16be", `{"typeName":"number","isLittleEndian":false,"isSigned":false,"sizeByte":2}`, float64(0x1234), []byte{0x12, 0x34}},
		{"string prefixed", `{"typeName":"string","encoding":"utf-8","isLengthPrefixed":true,"isNullTerminated":false}`, "hi", []byte{2, 'h', 'i'}},
		{"object", `{"typeName":"jsonObject","fields":[{"fieldName":"a","convert":{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}},{"fieldName":"b","convert":{"typeName":"string","encoding":"utf-8","isLengthPrefixed":false,"isNullTerminated":true}}]}`, map[string]any{"a": int64(3), "b": "x"}, []byte{3, 'x', 0}},
		{"list", `{"typeName":"list","isLengthPrefixed":true,"convert":{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}}`, []any{int64(4), int64(5)}, []byte{2, 4, 5}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := converter(t, test.conv).encode(test.value)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %x, want %x", got, test.want)
			}
		})
	}
	if _, err := converter(t, `{"typeName":"number","isLittleEndian":true,"isSigned":false,"sizeByte":1}`).encode("x"); !errors.Is(err, ErrValue) {
		t.Fatalf("encode string as number = %v", err)
	}
	if _, err := converter(t, `{"typeName":"string","encoding":"ascii","isLengthPrefixed":true,"isNullTerminated":false}`).encode("caf\u00e9"); !errors.Is(err, ErrValue) {
		t.Fatalf("ascii encode non-ASCII = %v, want ErrValue", err)
	}
	if got, err := converter(t, `{"typeName":"string","encoding":"ascii","isLengthPrefixed":true,"isNullTerminated":false}`).encode("cafe"); err != nil || string(got) != "\x04cafe" {
		t.Fatalf("ascii encode valid = %x, %v", got, err)
	}
}

func TestValueConverters(t *testing.T) {
	tests := []struct {
		name  string
		conv  string
		value any
		want  any
	}{
		{"translate toValue", `{"typeName":"translate","direction":"toValue","values":{"off":1,"on":2}}`, int64(2), "on"},
		{"translate toValue float input", `{"typeName":"translate","direction":"toValue","values":{"off":1,"on":2}}`, float64(1), "off"},
		{"translate bool", `{"typeName":"translate","direction":"toValue","values":{"false":0,"true":1}}`, int64(1), true},
		{"translate toInt", `{"typeName":"translate","direction":"toInt","values":{"off":1,"on":2}}`, "on", int64(2)},
		{"translate toInt bool", `{"typeName":"translate","direction":"toInt","values":{"false":0,"true":1}}`, true, int64(1)},
		{"constant", `{"typeName":"constant","value":{"parameter":0}}`, nil, map[string]any{"parameter": int64(0)}},
		{"scale", `{"typeName":"scale","by":0.25}`, int64(30), 7.5},
		{"bitmask", `{"typeName":"bitmaskExtract","offset":1,"bitCount":2}`, int64(0b110), int64(3)},
		{"map list", `{"typeName":"map","convert":[{"typeName":"translate","direction":"toValue","values":{"a":0,"b":1}}]}`, []any{int64(1), int64(0)}, []any{"b", "a"}},
		{"map fields", `{"typeName":"map","convert":{"gain":[{"typeName":"scale","by":0.5}]}}`, map[string]any{"gain": int64(4), "other": int64(1)}, map[string]any{"gain": 2.0, "other": int64(1)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := valueConverter(t, test.conv).apply(test.value)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %#v, want %#v", got, test.want)
			}
		})
	}
	for name, test := range map[string]struct {
		conv  string
		value any
	}{
		"translate miss":       {`{"typeName":"translate","direction":"toValue","values":{"off":1}}`, int64(9)},
		"translate toInt miss": {`{"typeName":"translate","direction":"toInt","values":{"off":1}}`, "on"},
		"scale string":         {`{"typeName":"scale","by":2}`, "x"},
		"map over scalar":      {`{"typeName":"map","convert":[{"typeName":"scale","by":2}]}`, int64(1)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := valueConverter(t, test.conv).apply(test.value); !errors.Is(err, ErrValue) {
				t.Fatalf("got %v, want ErrValue", err)
			}
		})
	}
	constant := valueConverter(t, `{"typeName":"constant","value":[1]}`)
	first, _ := constant.apply(nil)
	first.([]any)[0] = int64(9)
	second, _ := constant.apply(nil)
	if second.([]any)[0] != int64(1) {
		t.Fatal("constant shares its value between uses")
	}
	if err := valueConverter(t, `{"typeName":"join","separator":"."}`).supported(); err != nil {
		t.Fatalf("join should be supported: %v", err)
	}
	if got, err := valueConverter(t, `{"typeName":"join","separator":"-","format":"{0:X2}"}`).apply([]any{int64(1), int64(0xa3)}); err != nil || got != "01-A3" {
		t.Fatalf("join {0:X2} = %#v, %v", got, err)
	}
	if got, err := valueConverter(t, `{"typeName":"join","separator":"."}`).apply([]any{int64(192), int64(168), int64(1), int64(2)}); err != nil || got != "192.168.1.2" {
		t.Fatalf("join decimal = %#v, %v", got, err)
	}
	if err := valueConverter(t, `{"typeName":"unknownConverter"}`).supported(); err == nil {
		t.Fatal("unknown converter reported as supported")
	}
}

func TestConverterDefensiveValidation(t *testing.T) {
	neg := -1
	badByteConverters := []struct {
		name string
		conv ByteConverter
	}{
		{"nil number", ByteConverter{Kind: "number"}},
		{"nil string", ByteConverter{Kind: "string"}},
		{"unknown string encoding", ByteConverter{Kind: "string", String: &StringConverter{Encoding: "utf-16"}}},
		{"nil list", ByteConverter{Kind: "list"}},
		{"negative fixedLength", ByteConverter{Kind: "list", List: &ListConverter{FixedLength: &neg, Convert: ByteConverter{Kind: "number", Number: &NumberConverter{SizeByte: 1}}}}},
		{"negative skip", ByteConverter{Kind: "skip", Skip: -1}},
	}
	for _, tc := range badByteConverters {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.conv.supported(); err == nil {
				t.Fatalf("%s unexpectedly supported", tc.name)
			}
			if _, _, err := tc.conv.decode([]byte{0x01, 0x02}); err == nil {
				t.Fatalf("%s decode unexpectedly succeeded", tc.name)
			}
			if _, err := tc.conv.encode(int64(1)); err == nil {
				t.Fatalf("%s encode unexpectedly succeeded", tc.name)
			}
		})
	}

	skip := ByteConverter{Kind: "skip", Skip: 1}
	if err := skip.supported(); err != nil {
		t.Fatalf("skip decode support = %v, want nil", err)
	}
	if err := skip.supportedForEncode(); err == nil {
		t.Fatal("skip encode support unexpectedly succeeded")
	}
	if _, err := skip.encode(nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("skip encode = %v, want ErrUnsupported", err)
	}

	badValueConverters := []struct {
		name string
		conv JSONConverter
	}{
		{"nil translate", JSONConverter{Kind: "translate"}},
		{"nil bitmask", JSONConverter{Kind: "bitmaskExtract"}},
		{"nil join", JSONConverter{Kind: "join"}},
		{"bad join format", JSONConverter{Kind: "join", Join: &JoinConverter{Format: "{0:D4}"}}},
		{"empty map", JSONConverter{Kind: "map"}},
	}
	for _, tc := range badValueConverters {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.conv.supported(); err == nil {
				t.Fatalf("%s unexpectedly supported", tc.name)
			}
			if _, err := tc.conv.apply(int64(1)); err == nil {
				t.Fatalf("%s apply unexpectedly succeeded", tc.name)
			}
		})
	}
	if _, err := (JSONConverter{Kind: "join", Join: &JoinConverter{Separator: ":", Format: "{0:X2}"}}).apply("not-a-list"); !errors.Is(err, ErrValue) {
		t.Fatalf("join non-list = %v, want ErrValue", err)
	}
	if _, err := (JSONConverter{Kind: "join", Join: &JoinConverter{Separator: ":", Format: "{0:X2}"}}).apply([]any{"bad"}); !errors.Is(err, ErrValue) {
		t.Fatalf("join {0:X2} non-int = %v, want ErrValue", err)
	}
	if _, err := (JSONConverter{Kind: "join", Join: &JoinConverter{Separator: ":", Format: "{0:x2}"}}).apply([]any{"bad"}); !errors.Is(err, ErrValue) {
		t.Fatalf("join {0:x2} non-int = %v, want ErrValue", err)
	}
	if _, err := (JSONConverter{Kind: "join", Join: &JoinConverter{Separator: ":", Format: "{0:D4}"}}).apply([]any{int64(1)}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("join unsupported format = %v, want ErrUnsupported", err)
	}

	// Whitespace around map convert JSON should unmarshal cleanly.
	wsList := valueConverter(t, `{"typeName":"map","convert":   [{"typeName":"scale","by":2}]}`)
	if got, err := wsList.apply([]any{int64(3)}); err != nil || !reflect.DeepEqual(got, []any{6.0}) {
		t.Fatalf("whitespace map list = %#v, %v", got, err)
	}
	wsFields := valueConverter(t, `{"typeName":"map","convert":   {"x":[{"typeName":"scale","by":2}]}}`)
	if got, err := wsFields.apply(map[string]any{"x": int64(3)}); err != nil || !reflect.DeepEqual(got, map[string]any{"x": 6.0}) {
		t.Fatalf("whitespace map fields = %#v, %v", got, err)
	}

	// Null or empty map convert must fail unmarshaling.
	for _, raw := range []string{`{"typeName":"map","convert":null}`, `{"typeName":"map"}`} {
		var c JSONConverter
		if err := json.Unmarshal([]byte(raw), &c); err == nil {
			t.Fatalf("unmarshal %s unexpectedly succeeded", raw)
		}
	}
}
