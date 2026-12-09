package propdefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"
)

// ByteConverter turns reply bytes into a value, or a value into query bytes.
// Kind is the typeName from the file.
type ByteConverter struct {
	Kind   string
	Number *NumberConverter
	String *StringConverter
	Object []ObjectField
	List   *ListConverter
	Skip   int
}

// NumberConverter is a fixed-size integer.
type NumberConverter struct {
	SizeByte     int
	LittleEndian bool
	Signed       bool
}

// StringConverter is a text field. Neither flag means the rest of the payload.
type StringConverter struct {
	Encoding       string
	LengthPrefixed bool
	NullTerminated bool
}

// ObjectField is one sequential member of a jsonObject.
type ObjectField struct {
	FieldName string        `json:"fieldName"`
	Convert   ByteConverter `json:"convert"`
}

// ListConverter repeats an item converter. Without a length prefix or a fixed
// length, it consumes the rest of the payload.
type ListConverter struct {
	Convert        ByteConverter
	LengthPrefixed bool
	FixedLength    *int
}

type rawByteConverter struct {
	TypeName         string         `json:"typeName"`
	IsLittleEndian   bool           `json:"isLittleEndian"`
	IsSigned         bool           `json:"isSigned"`
	SizeByte         int            `json:"sizeByte"`
	Encoding         string         `json:"encoding"`
	IsNullTerminated bool           `json:"isNullTerminated"`
	IsLengthPrefixed bool           `json:"isLengthPrefixed"`
	Fields           []ObjectField  `json:"fields"`
	Convert          *ByteConverter `json:"convert"`
	FixedLength      *int           `json:"fixedLength"`
	ByteCount        int            `json:"byteCount"`
}

// UnmarshalJSON decodes a byte converter by its typeName.
func (c *ByteConverter) UnmarshalJSON(data []byte) error {
	var raw rawByteConverter
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = ByteConverter{Kind: raw.TypeName}
	switch raw.TypeName {
	case "number":
		c.Number = &NumberConverter{SizeByte: raw.SizeByte, LittleEndian: raw.IsLittleEndian, Signed: raw.IsSigned}
	case "string":
		c.String = &StringConverter{Encoding: raw.Encoding, LengthPrefixed: raw.IsLengthPrefixed, NullTerminated: raw.IsNullTerminated}
	case "jsonObject":
		c.Object = raw.Fields
	case "list":
		if raw.Convert == nil {
			return errors.New("list converter without item converter")
		}
		c.List = &ListConverter{Convert: *raw.Convert, LengthPrefixed: raw.IsLengthPrefixed, FixedLength: raw.FixedLength}
	case "skip":
		c.Skip = raw.ByteCount
	}
	return nil
}

func (c ByteConverter) supported() error {
	switch c.Kind {
	case "number":
		if c.Number == nil {
			return errors.New("number converter missing configuration")
		}
		if c.Number.SizeByte < 1 || c.Number.SizeByte > 8 {
			return fmt.Errorf("number of %d bytes", c.Number.SizeByte)
		}
	case "string":
		if c.String == nil {
			return errors.New("string converter missing configuration")
		}
		if c.String.Encoding != "ascii" && c.String.Encoding != "utf-8" {
			return fmt.Errorf("string encoding %q", c.String.Encoding)
		}
	case "jsonObject":
		for _, field := range c.Object {
			if err := field.Convert.supported(); err != nil {
				return err
			}
		}
	case "list":
		if c.List == nil {
			return errors.New("list converter missing configuration")
		}
		if c.List.FixedLength != nil && *c.List.FixedLength < 0 {
			return fmt.Errorf("negative fixed list length %d", *c.List.FixedLength)
		}
		return c.List.Convert.supported()
	case "skip":
		if c.Skip < 1 {
			return errors.New("skip of no bytes")
		}
	default:
		return fmt.Errorf("byte converter %q", c.Kind)
	}
	return nil
}

func (c ByteConverter) supportedForEncode() error {
	if err := c.supported(); err != nil {
		return err
	}
	switch c.Kind {
	case "skip":
		return errors.New("skip converter cannot encode")
	case "jsonObject":
		for _, field := range c.Object {
			if err := field.Convert.supportedForEncode(); err != nil {
				return err
			}
		}
	case "list":
		return c.List.Convert.supportedForEncode()
	}
	return nil
}

// decode consumes bytes from data and returns the value and the remainder.
func (c ByteConverter) decode(data []byte) (any, []byte, error) {
	switch c.Kind {
	case "number":
		if c.Number == nil || c.Number.SizeByte < 1 || c.Number.SizeByte > 8 {
			return nil, nil, fmt.Errorf("%w: invalid number converter", ErrUnsupported)
		}
		size := c.Number.SizeByte
		if len(data) < size {
			return nil, nil, fmt.Errorf("%w: %d bytes left for a %d-byte number", ErrValue, len(data), size)
		}
		var raw uint64
		for i := 0; i < size; i++ {
			if c.Number.LittleEndian {
				raw |= uint64(data[i]) << (8 * i)
			} else {
				raw = raw<<8 | uint64(data[i])
			}
		}
		if c.Number.Signed && size < 8 && raw&(1<<(8*size-1)) != 0 {
			raw |= ^uint64(0) << (8 * size)
		}
		return int64(raw), data[size:], nil
	case "string":
		if c.String == nil {
			return nil, nil, fmt.Errorf("%w: string converter missing configuration", ErrUnsupported)
		}
		if c.String.Encoding != "ascii" && c.String.Encoding != "utf-8" {
			return nil, nil, fmt.Errorf("%w: string encoding %q", ErrUnsupported, c.String.Encoding)
		}
		// Without a length prefix the text ends at the first NUL, whether the
		// definition declares a terminator or not: devices pad fixed fields
		// with NUL bytes and the official SDK drops them.
		text, rest := data, []byte(nil)
		if c.String.LengthPrefixed {
			if len(data) == 0 || int(data[0]) > len(data)-1 {
				return nil, nil, fmt.Errorf("%w: invalid length-prefixed string", ErrValue)
			}
			text, rest = data[1:1+int(data[0])], data[1+int(data[0]):]
		} else if end := bytes.IndexByte(data, 0); end >= 0 {
			text, rest = data[:end], data[end+1:]
		}
		if !utf8.Valid(text) {
			return nil, nil, fmt.Errorf("%w: string is not valid UTF-8", ErrValue)
		}
		return string(text), rest, nil
	case "jsonObject":
		object := make(map[string]any, len(c.Object))
		rest := data
		for _, field := range c.Object {
			value, next, err := field.Convert.decode(rest)
			if err != nil {
				return nil, nil, fmt.Errorf("field %s: %w", field.FieldName, err)
			}
			if field.Convert.Kind != "skip" {
				object[field.FieldName] = value
			}
			rest = next
		}
		return object, rest, nil
	case "list":
		if c.List == nil {
			return nil, nil, fmt.Errorf("%w: list converter missing configuration", ErrUnsupported)
		}
		rest := data
		count := -1
		switch {
		case c.List.LengthPrefixed:
			if len(rest) == 0 {
				return nil, nil, fmt.Errorf("%w: missing list length", ErrValue)
			}
			count, rest = int(rest[0]), rest[1:]
		case c.List.FixedLength != nil:
			if *c.List.FixedLength < 0 {
				return nil, nil, fmt.Errorf("%w: negative fixed list length %d", ErrUnsupported, *c.List.FixedLength)
			}
			count = *c.List.FixedLength
		}
		items := make([]any, 0)
		for count != 0 && len(rest) > 0 {
			value, next, err := c.List.Convert.decode(rest)
			if err != nil {
				return nil, nil, fmt.Errorf("item %d: %w", len(items), err)
			}
			if len(next) >= len(rest) {
				return nil, nil, fmt.Errorf("%w: list item consumed nothing", ErrValue)
			}
			items = append(items, value)
			rest = next
			if count > 0 {
				count--
			}
		}
		if count > 0 {
			return nil, nil, fmt.Errorf("%w: list is short by %d items", ErrValue, count)
		}
		return items, rest, nil
	case "skip":
		if c.Skip < 1 {
			return nil, nil, fmt.Errorf("%w: invalid skip %d", ErrUnsupported, c.Skip)
		}
		if len(data) < c.Skip {
			return nil, nil, fmt.Errorf("%w: cannot skip %d of %d bytes", ErrValue, c.Skip, len(data))
		}
		return nil, data[c.Skip:], nil
	}
	return nil, nil, fmt.Errorf("%w: byte converter %q", ErrUnsupported, c.Kind)
}

// encode turns a value into query bytes.
func (c ByteConverter) encode(value any) ([]byte, error) {
	switch c.Kind {
	case "number":
		if c.Number == nil || c.Number.SizeByte < 1 || c.Number.SizeByte > 8 {
			return nil, fmt.Errorf("%w: invalid number converter", ErrUnsupported)
		}
		number, ok := asInt(value)
		if !ok {
			return nil, fmt.Errorf("%w: %v is not a number", ErrValue, value)
		}
		size := c.Number.SizeByte
		if !fitsNumber(number, size, c.Number.Signed) {
			return nil, fmt.Errorf("%w: %d does not fit in %d-byte number", ErrValue, number, size)
		}
		out := make([]byte, size)
		raw := uint64(number)
		for i := 0; i < size; i++ {
			if c.Number.LittleEndian {
				out[i] = byte(raw >> (8 * i))
			} else {
				out[size-1-i] = byte(raw >> (8 * i))
			}
		}
		return out, nil
	case "string":
		if c.String == nil {
			return nil, fmt.Errorf("%w: string converter missing configuration", ErrUnsupported)
		}
		if c.String.Encoding != "ascii" && c.String.Encoding != "utf-8" {
			return nil, fmt.Errorf("%w: string encoding %q", ErrUnsupported, c.String.Encoding)
		}
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %v is not a string", ErrValue, value)
		}
		if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return nil, fmt.Errorf("%w: string contains invalid UTF-8 or NUL byte", ErrValue)
		}
		if c.String.Encoding == "ascii" {
			for i := 0; i < len(text); i++ {
				if text[i] >= 0x80 {
					return nil, fmt.Errorf("%w: string contains non-ASCII byte", ErrValue)
				}
			}
		}
		out := []byte(text)
		if c.String.LengthPrefixed {
			if len(out) > 0xff {
				return nil, fmt.Errorf("%w: string too long", ErrValue)
			}
			out = append([]byte{byte(len(out))}, out...)
		}
		if c.String.NullTerminated {
			out = append(out, 0)
		}
		return out, nil
	case "jsonObject":
		object, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: %v is not an object", ErrValue, value)
		}
		var out []byte
		for _, field := range c.Object {
			member, exists := object[field.FieldName]
			if !exists {
				return nil, fmt.Errorf("%w: missing field %s", ErrValue, field.FieldName)
			}
			encoded, err := field.Convert.encode(member)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", field.FieldName, err)
			}
			out = append(out, encoded...)
		}
		return out, nil
	case "list":
		if c.List == nil {
			return nil, fmt.Errorf("%w: list converter missing configuration", ErrUnsupported)
		}
		items, ok := value.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: %v is not a list", ErrValue, value)
		}
		var out []byte
		if c.List.LengthPrefixed {
			if len(items) > 0xff {
				return nil, fmt.Errorf("%w: list too long", ErrValue)
			}
			out = append(out, byte(len(items)))
		}
		for _, item := range items {
			encoded, err := c.List.Convert.encode(item)
			if err != nil {
				return nil, err
			}
			out = append(out, encoded...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w: cannot encode with %q", ErrUnsupported, c.Kind)
}

// JSONConverter transforms a decoded value. Kind is the typeName from the file.
type JSONConverter struct {
	Kind      string
	Translate *Translate
	Constant  any
	Scale     float64
	Bitmask   *Bitmask
	Join      *JoinConverter
	MapList   []JSONConverter
	MapFields map[string][]JSONConverter
}

// JoinConverter joins list elements into a string with Separator and optional
// .NET-style Format ("" / "{0}" / "{0:X2}" / "{0:x2}").
type JoinConverter struct {
	Separator string
	Format    string
}

// Translate maps names to device numbers. Direction is toValue (number to
// name) or toInt (name to number). A map whose only keys are "true" and
// "false" yields booleans.
type Translate struct {
	Values    map[string]any
	Direction string
}

// Bitmask selects BitCount bits starting at Offset.
type Bitmask struct {
	Offset, BitCount int
}

type rawJSONConverter struct {
	TypeName  string          `json:"typeName"`
	Values    map[string]any  `json:"values"`
	Direction string          `json:"direction"`
	Value     json.RawMessage `json:"value"`
	By        float64         `json:"by"`
	Offset    int             `json:"offset"`
	BitCount  int             `json:"bitCount"`
	Separator string          `json:"separator"`
	Format    string          `json:"format"`
	Convert   json.RawMessage `json:"convert"`
}

// UnmarshalJSON decodes a JSON converter by its typeName.
func (c *JSONConverter) UnmarshalJSON(data []byte) error {
	var raw rawJSONConverter
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = JSONConverter{Kind: raw.TypeName}
	switch raw.TypeName {
	case "translate":
		values := make(map[string]any, len(raw.Values))
		for key, value := range raw.Values {
			values[key] = normalize(value)
		}
		c.Translate = &Translate{Values: values, Direction: raw.Direction}
	case "constant":
		var value any
		if len(raw.Value) > 0 {
			if err := json.Unmarshal(raw.Value, &value); err != nil {
				return fmt.Errorf("constant: %w", err)
			}
		}
		c.Constant = normalize(value)
	case "scale":
		c.Scale = raw.By
	case "bitmaskExtract":
		c.Bitmask = &Bitmask{Offset: raw.Offset, BitCount: raw.BitCount}
	case "join":
		c.Join = &JoinConverter{Separator: raw.Separator, Format: raw.Format}
	case "map":
		trimmed := bytes.TrimSpace(raw.Convert)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errors.New("map converter without converters")
		}
		if trimmed[0] == '[' {
			return json.Unmarshal(trimmed, &c.MapList)
		}
		return json.Unmarshal(trimmed, &c.MapFields)
	}
	return nil
}

func (c JSONConverter) supported() error {
	switch c.Kind {
	case "translate":
		if c.Translate == nil {
			return errors.New("translate converter missing configuration")
		}
		if c.Translate.Direction != "toValue" && c.Translate.Direction != "toInt" {
			return fmt.Errorf("translate direction %q", c.Translate.Direction)
		}
	case "constant", "scale":
	case "bitmaskExtract":
		if c.Bitmask == nil {
			return errors.New("bitmask converter missing configuration")
		}
		if c.Bitmask.BitCount < 1 || c.Bitmask.BitCount > 63 || c.Bitmask.Offset < 0 || c.Bitmask.Offset+c.Bitmask.BitCount > 64 {
			return errors.New("bitmask out of range")
		}
	case "join":
		if c.Join == nil {
			return errors.New("join converter missing configuration")
		}
		switch c.Join.Format {
		case "", "{0}", "{0:X2}", "{0:x2}":
		default:
			return fmt.Errorf("join format %q", c.Join.Format)
		}
	case "map":
		if c.MapList == nil && c.MapFields == nil {
			return errors.New("map converter without converters")
		}
		for _, converter := range c.MapList {
			if err := converter.supported(); err != nil {
				return err
			}
		}
		for _, converters := range c.MapFields {
			for _, converter := range converters {
				if err := converter.supported(); err != nil {
					return err
				}
			}
		}
	default:
		return fmt.Errorf("value converter %q", c.Kind)
	}
	return nil
}

// apply transforms one value.
func (c JSONConverter) apply(value any) (any, error) {
	switch c.Kind {
	case "constant":
		return cloneValue(c.Constant), nil
	case "translate":
		if c.Translate == nil {
			return nil, fmt.Errorf("%w: translate converter missing configuration", ErrUnsupported)
		}
		return c.Translate.apply(value)
	case "scale":
		number, ok := asFloat(value)
		if !ok {
			return nil, fmt.Errorf("%w: cannot scale %v", ErrValue, value)
		}
		return number * c.Scale, nil
	case "bitmaskExtract":
		if c.Bitmask == nil {
			return nil, fmt.Errorf("%w: bitmask converter missing configuration", ErrUnsupported)
		}
		number, ok := asInt(value)
		if !ok {
			return nil, fmt.Errorf("%w: cannot extract bits from %v", ErrValue, value)
		}
		mask := int64(1)<<c.Bitmask.BitCount - 1
		return (number >> c.Bitmask.Offset) & mask, nil
	case "join":
		if c.Join == nil {
			return nil, fmt.Errorf("%w: join converter missing configuration", ErrUnsupported)
		}
		items, ok := value.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: join expects list, got %T", ErrValue, value)
		}
		parts := make([]string, len(items))
		for i, item := range items {
			switch c.Join.Format {
			case "", "{0}":
				parts[i] = fmt.Sprint(item)
			case "{0:X2}":
				n, ok := asInt(item)
				if !ok {
					return nil, fmt.Errorf("%w: join {0:X2} expects integer, got %T", ErrValue, item)
				}
				parts[i] = fmt.Sprintf("%02X", uint64(n))
			case "{0:x2}":
				n, ok := asInt(item)
				if !ok {
					return nil, fmt.Errorf("%w: join {0:x2} expects integer, got %T", ErrValue, item)
				}
				parts[i] = fmt.Sprintf("%02x", uint64(n))
			default:
				return nil, fmt.Errorf("%w: join format %q", ErrUnsupported, c.Join.Format)
			}
		}
		return strings.Join(parts, c.Join.Separator), nil
	case "map":
		// The list form converts every element; the field form converts the
		// named members of an object, or of every object in a list.
		if items, ok := value.([]any); ok {
			out := make([]any, len(items))
			for i, item := range items {
				mapped, err := c.mapItem(item)
				if err != nil {
					return nil, fmt.Errorf("item %d: %w", i, err)
				}
				out[i] = mapped
			}
			return out, nil
		}
		if c.MapList == nil {
			return c.mapItem(value)
		}
		return nil, fmt.Errorf("%w: map over %v", ErrValue, value)
	}
	return nil, fmt.Errorf("%w: value converter %q", ErrUnsupported, c.Kind)
}

func (c JSONConverter) mapItem(value any) (any, error) {
	if c.MapList != nil {
		return applyAll(c.MapList, value)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: map over %v", ErrValue, value)
	}
	out := make(map[string]any, len(object))
	for key, member := range object {
		out[key] = member
	}
	for field, converters := range c.MapFields {
		member, exists := out[field]
		if !exists {
			continue
		}
		mapped, err := applyAll(converters, member)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", field, err)
		}
		out[field] = mapped
	}
	return out, nil
}

func applyAll(converters []JSONConverter, value any) (any, error) {
	var err error
	for _, converter := range converters {
		if value, err = converter.apply(value); err != nil {
			return nil, err
		}
	}
	return value, nil
}

func (t Translate) boolean() bool {
	_, hasTrue := t.Values["true"]
	_, hasFalse := t.Values["false"]
	return len(t.Values) == 2 && hasTrue && hasFalse
}

func (t Translate) apply(value any) (any, error) {
	if t.Direction == "toInt" {
		var key string
		switch v := value.(type) {
		case string:
			key = v
		case bool:
			key = fmt.Sprint(v)
		default:
			return nil, fmt.Errorf("%w: cannot translate %v to a number", ErrValue, value)
		}
		number, ok := t.Values[key]
		if !ok {
			return nil, fmt.Errorf("%w: %q is not a known name", ErrValue, key)
		}
		return number, nil
	}
	keys := make([]string, 0, len(t.Values))
	for key := range t.Values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if valuesEqual(t.Values[key], value) {
			if t.boolean() {
				return key == "true", nil
			}
			return key, nil
		}
	}
	return nil, fmt.Errorf("%w: %v is not a listed value", ErrValue, value)
}

// normalize turns JSON numbers that are whole into int64 so device numbers
// and definition numbers compare directly.
func normalize(value any) any {
	switch v := value.(type) {
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return int64(v)
		}
		return v
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = normalize(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = normalize(item)
		}
		return out
	}
	return value
}

func cloneValue(value any) any {
	switch v := value.(type) {
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = cloneValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = cloneValue(item)
		}
		return out
	}
	return value
}

func asInt(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return int64(v), true
		}
	}
	return 0, false
}

func asFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case int64:
		return float64(v), true
	case int:
		return float64(v), true
	case float64:
		return v, true
	}
	return 0, false
}

func fitsNumber(value int64, size int, signed bool) bool {
	if size < 1 || size > 8 {
		return false
	}
	if signed {
		if size == 8 {
			return true
		}
		limit := int64(1) << (8*size - 1)
		return value >= -limit && value < limit
	}
	if value < 0 {
		return false
	}
	if size == 8 {
		return true
	}
	return uint64(value) <= (uint64(1)<<(8*size))-1
}

// valuesEqual compares two values; numbers compare by value whatever their Go type.
func valuesEqual(a, b any) bool {
	if fa, ok := asFloat(a); ok {
		fb, ok := asFloat(b)
		return ok && fa == fb
	}
	switch va := a.(type) {
	case string:
		vb, ok := b.(string)
		return ok && va == vb
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb
	case nil:
		return b == nil
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !valuesEqual(va[i], vb[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for key, item := range va {
			if other, exists := vb[key]; !exists || !valuesEqual(item, other) {
				return false
			}
		}
		return true
	}
	return false
}
