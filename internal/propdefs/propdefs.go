// Package propdefs loads Jabra's published property definitions and runs
// their read and safe write operations against a device.
//
// properties.json is the unmodified file from the npm package
// @gnaudio/jabra-properties-definition (Apache-2.0, GN Audio A/S). Version and
// SHA256 pin the embedded copy; a test fails when the file changes without
// them. To refresh: download the package, copy properties.json verbatim, update
// Version and SHA256, and update internal/assets/THIRD_PARTY_NOTICES.md.
//
// Eligible and WriteEligibleWithOptions enforce strict safety gates before
// anything is sent: reads allow only the safe classes in allowedQuery and
// explicit GNP addresses 1..4; writes allow only non-sensitive, non-denied
// scalar properties (boolean, enum, integer, string) targeting allowed write
// classes (0x13, 0x26, 0x29/0x05, 0x0d/0x0c, 0x0d/0x0f, 0x0d/0x4d) with
// matching read/write registers (plus the verified two-command camera room
// default save on addr 2, 0x13/0xa5) and optional safe read-modify-write.
// Destructive, reset, reboot, firmware, admin, pairing, and execute/event
// definitions are never run.
package propdefs

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
)

//go:embed properties.json
var definitionsJSON []byte

const (
	// Version is the npm package version of the embedded properties.json.
	Version = "14.8.0"
	// SHA256 is the checksum of the embedded properties.json.
	SHA256 = "7fb6b92ea757f1544cef9973be343a60727044fce4117f9f082f63a9de137529"
	// Source is where the embedded file comes from.
	Source = "https://www.npmjs.com/package/@gnaudio/jabra-properties-definition"
)

var (
	// ErrUnsupported means the definition uses an operation, converter, class
	// or address that this package does not run.
	ErrUnsupported = errors.New("property definition is not supported")
	// ErrDevice means the device did not answer a query.
	ErrDevice = errors.New("device query failed")
	// ErrValue means a reply or an intermediate value did not match the
	// definition.
	ErrValue = errors.New("property value is invalid")
)

// Property is one entry of properties.json.
type Property struct {
	Name            string
	ValueType       ValueType
	Read            []Operation
	Write           []Operation
	NeedsConfigMode bool
	// HasWrite, HasExecute and HasEvent record which action lists the
	// definition declares. Execute and Event are never run by this package.
	HasWrite, HasExecute, HasEvent bool
}

// ValueType is the JSON-schema-like type of a property value.
type ValueType struct {
	Type      string   `json:"type"`
	Enum      []any    `json:"enum"`
	Minimum   *float64 `json:"minimum"`
	Maximum   *float64 `json:"maximum"`
	MinLength *int     `json:"minLength"`
	MaxLength *int     `json:"maxLength"`
}

// maxGNPPayloadBytes is the largest payload that fits inside one 63-byte GNP
// HID report (1 report ID + 6 GNP header bytes + 56 payload bytes = 63).
const maxGNPPayloadBytes = 56

func (p Property) writeStringConverter() *StringConverter {
	for _, op := range p.Write {
		if op.Kind == "gnpWrite" && op.GNPWrite != nil && op.GNPWrite.Convert != nil &&
			op.GNPWrite.Convert.Kind == "string" && op.GNPWrite.Convert.String != nil {
			return op.GNPWrite.Convert.String
		}
	}
	return nil
}

// StringBounds returns the inclusive byte-length minimum and maximum for a
// KindString property, capped so the encoded payload fits in one 63-byte GNP
// report (56 payload bytes minus length prefix and/or NUL terminator overhead).
func (p Property) StringBounds() (minLen, maxLen int) {
	minLen = 0
	if p.ValueType.MinLength != nil && *p.ValueType.MinLength > 0 {
		minLen = *p.ValueType.MinLength
	}
	overhead := 1
	if sc := p.writeStringConverter(); sc != nil {
		overhead = 0
		if sc.LengthPrefixed {
			overhead++
		}
		if sc.NullTerminated {
			overhead++
		}
	}
	maxLen = maxGNPPayloadBytes - overhead
	if p.ValueType.MaxLength != nil {
		if *p.ValueType.MaxLength <= 0 {
			return minLen, 0
		}
		if *p.ValueType.MaxLength < maxLen {
			maxLen = *p.ValueType.MaxLength
		}
	}
	return minLen, maxLen
}

// IntBounds returns the inclusive integer minimum and maximum declared by a
// KindInteger property, when both are present and whole numbers with min <= max.
func (p Property) IntBounds() (min, max int64, ok bool) {
	if p.Kind() != KindInteger || p.ValueType.Minimum == nil || p.ValueType.Maximum == nil {
		return 0, 0, false
	}
	lo, ok1 := asInt(*p.ValueType.Minimum)
	hi, ok2 := asInt(*p.ValueType.Maximum)
	if !ok1 || !ok2 || lo > hi {
		return 0, 0, false
	}
	return lo, hi, true
}

func wireNumberBounds(size int, signed bool) (int64, int64, bool) {
	if size < 1 || size > 8 {
		return 0, 0, false
	}
	if signed {
		if size == 8 {
			return math.MinInt64, math.MaxInt64, true
		}
		bits := uint(size * 8)
		limit := int64(1) << (bits - 1)
		return -limit, limit - 1, true
	}
	if size == 8 {
		return 0, math.MaxInt64, true
	}
	bits := uint(size * 8)
	return 0, (int64(1) << bits) - 1, true
}

// WireIntBounds returns the inclusive integer bounds implied by a KindInteger
// property's primary gnpWrite wire number encoding when schema bounds are absent.
func (p Property) WireIntBounds() (int64, int64, bool) {
	if p.Kind() != KindInteger {
		return 0, 0, false
	}
	if lo, hi, ok := p.IntBounds(); ok {
		return lo, hi, true
	}
	target := resultVariable
	for _, op := range p.Write {
		switch op.Kind {
		case "assign":
			if op.Assign != nil && op.Assign.From == target && len(op.Assign.Convert) == 0 && op.Assign.To != "" {
				target = op.Assign.To
			}
		case "gnpWrite":
			if op.GNPWrite == nil || op.GNPWrite.Convert == nil {
				continue
			}
			varName := variableOr(op.GNPWrite.VariableName)
			conv := op.GNPWrite.Convert
			if conv.Kind == "number" && conv.Number != nil && varName == target {
				return wireNumberBounds(conv.Number.SizeByte, conv.Number.Signed)
			}
			if conv.Kind == "jsonObject" && strings.HasPrefix(target, varName+".") {
				fieldName := strings.TrimPrefix(target, varName+".")
				for _, field := range conv.Object {
					if field.FieldName == fieldName && field.Convert.Kind == "number" && field.Convert.Number != nil {
						return wireNumberBounds(field.Convert.Number.SizeByte, field.Convert.Number.Signed)
					}
				}
			}
		}
	}
	return 0, 0, false
}

// NeedsReadModifyWrite reports whether the property's write operations read
// the device register before sending gnpWrite.
func (p Property) NeedsReadModifyWrite() bool {
	for _, op := range p.Write {
		if op.Kind == "gnpRead" {
			return true
		}
	}
	return false
}

// TargetAddress returns the explicit GNP address override (1..4) declared by
// the property's read operations, or 0 when it uses the device default.
func (p Property) TargetAddress() byte {
	for _, op := range p.Read {
		if op.Kind == "gnpRead" && op.GNPRead != nil && op.GNPRead.Address != nil {
			if allowedAddress(op.GNPRead.Address) {
				return byte(*op.GNPRead.Address)
			}
		}
	}
	return 0
}

// Kind classifies the values this package exposes to callers.
type Kind int

const (
	// KindOther covers objects, arrays and numbers with decimals.
	KindOther Kind = iota
	KindBool
	KindEnum
	KindInteger
	KindString
)

// Kind reports the value kind of a property.
func (p Property) Kind() Kind {
	switch p.ValueType.Type {
	case "boolean":
		return KindBool
	case "integer":
		return KindInteger
	case "string":
		if len(p.ValueType.Enum) > 0 {
			return KindEnum
		}
		return KindString
	}
	return KindOther
}

// EnumValues returns the enum names of a KindEnum property in definition
// order.
func (p Property) EnumValues() []string {
	names := make([]string, 0, len(p.ValueType.Enum))
	for _, value := range p.ValueType.Enum {
		if name, ok := value.(string); ok {
			names = append(names, name)
		}
	}
	return names
}

type definitions struct {
	properties map[string]Property
	names      []string
}

var (
	loadOnce sync.Once
	loaded   definitions
	loadErr  error
)

func load() (definitions, error) {
	loadOnce.Do(func() {
		var raw map[string]struct {
			ValueType       ValueType         `json:"valueType"`
			Read            []Operation       `json:"read"`
			Write           []Operation       `json:"write"`
			Execute         []json.RawMessage `json:"execute"`
			Event           json.RawMessage   `json:"event"`
			NeedsConfigMode bool              `json:"needsConfigMode"`
		}
		if err := json.Unmarshal(definitionsJSON, &raw); err != nil {
			loadErr = fmt.Errorf("propdefs: parse properties.json: %w", err)
			return
		}
		loaded.properties = make(map[string]Property, len(raw))
		loaded.names = make([]string, 0, len(raw))
		for name, entry := range raw {
			loaded.properties[name] = Property{
				Name:            name,
				ValueType:       entry.ValueType,
				Read:            entry.Read,
				Write:           entry.Write,
				NeedsConfigMode: entry.NeedsConfigMode,
				HasWrite:        len(entry.Write) > 0,
				HasExecute:      len(entry.Execute) > 0,
				HasEvent:        len(entry.Event) > 0,
			}
			loaded.names = append(loaded.names, name)
		}
		sort.Strings(loaded.names)
	})
	return loaded, loadErr
}

// Lookup returns the definition of a property by its SDK name.
func Lookup(name string) (Property, bool) {
	defs, err := load()
	if err != nil {
		return Property{}, false
	}
	property, ok := defs.properties[name]
	return property, ok
}

// Names returns every property name in sorted order.
func Names() []string {
	defs, err := load()
	if err != nil {
		return nil
	}
	return append([]string(nil), defs.names...)
}

// Checksum returns the SHA-256 of the embedded file as lowercase hex.
func Checksum() string {
	sum := sha256.Sum256(definitionsJSON)
	return hex.EncodeToString(sum[:])
}

// GNP classes whose queries and writes are permitted. File transfer (0x03),
// firmware flashing (0x07, 0x0f), and unreviewed pairing/network/admin
// subcommands remain refused.
const (
	classDevInfo  = 0x02
	classPairing  = 0x0d
	classStatus   = 0x12
	classConfig   = 0x13
	classVideo    = 0x26
	classExtended = 0x29
)

// allowedAddress reports whether an optional GNP address override targets one
// of the known safe sub-component addresses (1=base, 2=camera/video chip,
// 3=controller, 4=docked/secondary headset).
func allowedAddress(addr *int) bool {
	return addr == nil || (*addr >= 1 && *addr <= 4)
}

func addressByte(addr *int) byte {
	if addr == nil {
		return 0
	}
	return byte(*addr)
}

// allowedQuery reports whether a read may send a query to class/op.
func allowedQuery(class, op byte) bool {
	switch class {
	case classDevInfo, classStatus, classConfig, classVideo:
		return true
	case classPairing:
		// Safe non-action settings in class 0x0d: soft buttons (0x0b),
		// automatic audio detection (0x0f), voice assistant lock (0x4d).
		// Config mode (0x11/0x12), factory reset (0x13), and pairing/search
		// actions remain excluded from generic reads.
		return op == 0x0b || op == 0x0f || op == 0x4d
	case classExtended:
		// Safe user settings in class 0x29: standby mode/interval/sync
		// (0x04..0x06), DisplayPort alt mode (0x07), MS Teams single stream (0x0b).
		return op == 0x04 || op == 0x05 || op == 0x06 || op == 0x07 || op == 0x0b
	}
	return false
}

// allowedWrite reports whether a dynamic write may send a command to class/op.
func allowedWrite(class, op byte) bool {
	switch class {
	case classConfig, classVideo:
		return true
	case classExtended:
		return op == 0x04 || op == 0x05 || op == 0x06 || op == 0x07 || op == 0x0b
	case classPairing:
		return op == 0x0c || op == 0x0f || op == 0x4d
	case classStatus:
		return op == 0x08
	case classDevInfo:
		return op == 0x17
	}
	return false
}

// Eligible reports whether Read can run the property completely with the
// rules of this package. It sends nothing.
func Eligible(p Property) error {
	if len(p.Read) == 0 {
		return fmt.Errorf("%w: %s has no read operations", ErrUnsupported, p.Name)
	}
	for _, op := range p.Read {
		switch op.Kind {
		case "gnpRead":
			r := op.GNPRead
			if r == nil {
				return fmt.Errorf("%w: %s has nil gnpRead", ErrUnsupported, p.Name)
			}
			if !allowedAddress(r.Address) {
				return fmt.Errorf("%w: %s reads through unsupported address %d", ErrUnsupported, p.Name, *r.Address)
			}
			if r.Command < 0 || r.Command > 0xff || r.Subcommand < 0 || r.Subcommand > 0xff {
				return fmt.Errorf("%w: %s has an invalid command", ErrUnsupported, p.Name)
			}
			if !allowedQuery(byte(r.Command), byte(r.Subcommand)) {
				return fmt.Errorf("%w: %s queries class 0x%02x/0x%02x", ErrUnsupported, p.Name, r.Command, r.Subcommand)
			}
			if r.Convert != nil {
				if err := r.Convert.supported(); err != nil {
					return fmt.Errorf("%w: %s: %v", ErrUnsupported, p.Name, err)
				}
			}
			if r.RequestConvert != nil {
				if err := r.RequestConvert.Convert.supportedForEncode(); err != nil {
					return fmt.Errorf("%w: %s request: %v", ErrUnsupported, p.Name, err)
				}
			}
		case "assign":
			if op.Assign == nil {
				return fmt.Errorf("%w: %s has nil assign", ErrUnsupported, p.Name)
			}
			for _, converter := range op.Assign.Convert {
				if err := converter.supported(); err != nil {
					return fmt.Errorf("%w: %s: %v", ErrUnsupported, p.Name, err)
				}
			}
		case "concat":
			if op.Concat == nil {
				return fmt.Errorf("%w: %s has nil concat", ErrUnsupported, p.Name)
			}
		case "equals", "notEquals":
			if op.Compare == nil {
				return fmt.Errorf("%w: %s has nil %s", ErrUnsupported, p.Name, op.Kind)
			}
		case "assignIf":
			if op.AssignIf == nil {
				return fmt.Errorf("%w: %s has nil assignIf", ErrUnsupported, p.Name)
			}
		case "bitmaskInsert":
			if op.BitmaskInsert == nil {
				return fmt.Errorf("%w: %s has nil bitmaskInsert", ErrUnsupported, p.Name)
			}
			if op.BitmaskInsert.BitCount < 1 || op.BitmaskInsert.BitCount > 63 || op.BitmaskInsert.Offset < 0 || op.BitmaskInsert.Offset+op.BitmaskInsert.BitCount > 64 {
				return fmt.Errorf("%w: %s bitmaskInsert out of range", ErrUnsupported, p.Name)
			}
		default:
			return fmt.Errorf("%w: %s uses %q", ErrUnsupported, p.Name, op.Kind)
		}
	}
	return nil
}

// WriteOptions supplies additional caller-verified constraints (such as
// discrete integer values from a model catalog or wire-width bounds) for
// WriteEligibleWithOptions, ValidateValue, PlanWrite, PlanWriteAll, and Write.
type WriteOptions struct {
	AllowedIntegers    []int64
	AllowWireIntBounds bool
}

// writeDeniedNameParts excludes destructive firmware-flashing, factory-reset,
// reboot, security/admin/PIN/cert, network/remote-management, voice-language
// flash triggers, transport-disabling USB/HID switches, and internal factory
// calibration properties from generic dynamic settings writes.
var writeDeniedNameParts = []string{
	"firmwareupdate",
	"factory",
	"reset",
	"reboot",
	"boot",
	"admin",
	"pin",
	"cert",
	"remotemanagement",
	"network",
	"ethernet",
	"wifi",
	"wlan",
	"language",
	"calibration",
	"personalization",
	"hiddevice",
	"usbdevicetype",
	"communicationprotocol",
}

func writeDeniedNamePart(name string) string {
	lower := strings.ToLower(name)
	for _, part := range writeDeniedNameParts {
		if strings.Contains(lower, part) {
			return part
		}
	}
	return ""
}

// WriteDenied reports whether a property name is excluded from dynamic writes
// by the safety denylist or Sensitive name rules.
func WriteDenied(name string) bool {
	return Sensitive(name) || writeDeniedNamePart(name) != ""
}

// WriteEligible reports whether p can be safely written through Write/WriteAll
// using only the bounds declared in properties.json. It sends nothing. Callers
// must check p.NeedsConfigMode and wrap configuration-mode properties in an
// explicit configuration-mode session (0x0d/0x11 .. 0x0d/0x12).
func WriteEligible(p Property) error {
	return WriteEligibleWithOptions(p, WriteOptions{})
}

// WriteEligibleWithOptions reports whether p can be safely written with the
// given caller-verified constraints. It sends nothing.
func WriteEligibleWithOptions(p Property, opts WriteOptions) error {
	if err := Eligible(p); err != nil {
		return err
	}
	if Sensitive(p.Name) {
		return fmt.Errorf("%w: %s is a sensitive property", ErrUnsupported, p.Name)
	}
	if part := writeDeniedNamePart(p.Name); part != "" {
		return fmt.Errorf("%w: %s is excluded from dynamic writes (%s)", ErrUnsupported, p.Name, part)
	}
	if len(p.Write) == 0 {
		return fmt.Errorf("%w: %s has no write operations", ErrUnsupported, p.Name)
	}
	switch p.Kind() {
	case KindBool:
	case KindEnum:
		values := p.EnumValues()
		if len(values) == 0 {
			return fmt.Errorf("%w: %s has no enum values", ErrUnsupported, p.Name)
		}
		for _, v := range values {
			lower := strings.ToLower(v)
			if strings.Contains(lower, "factory") || strings.Contains(lower, "reset") {
				return fmt.Errorf("%w: %s enum value %q is excluded from dynamic writes", ErrUnsupported, p.Name, v)
			}
		}
	case KindInteger:
		minVal, maxVal, hasBounds := p.IntBounds()
		if !hasBounds && len(opts.AllowedIntegers) == 0 && !opts.AllowWireIntBounds {
			return fmt.Errorf("%w: %s integer has no bounds", ErrUnsupported, p.Name)
		}
		if hasBounds {
			for _, allowed := range opts.AllowedIntegers {
				if allowed < minVal || allowed > maxVal {
					return fmt.Errorf("%w: %s allowed integer %d outside [%d,%d]", ErrUnsupported, p.Name, allowed, minVal, maxVal)
				}
			}
		}
	case KindString:
		minLen, maxLen := p.StringBounds()
		if maxLen <= 0 || minLen > maxLen {
			return fmt.Errorf("%w: %s string length bounds are invalid", ErrUnsupported, p.Name)
		}
	default:
		return fmt.Errorf("%w: %s value kind is not writable", ErrUnsupported, p.Name)
	}

	type gnpTarget struct {
		addr, class, op byte
	}
	var (
		writeTargets []gnpTarget
		rmwTargets   []gnpTarget
	)
	for _, op := range p.Write {
		switch op.Kind {
		case "gnpWrite":
			w := op.GNPWrite
			if w == nil {
				return fmt.Errorf("%w: %s has nil gnpWrite", ErrUnsupported, p.Name)
			}
			if !allowedAddress(w.Address) {
				return fmt.Errorf("%w: %s writes through unsupported address %d", ErrUnsupported, p.Name, *w.Address)
			}
			if w.Command < 0 || w.Command > 0xff || w.Subcommand < 0 || w.Subcommand > 0xff {
				return fmt.Errorf("%w: %s has an invalid write command", ErrUnsupported, p.Name)
			}
			if !allowedWrite(byte(w.Command), byte(w.Subcommand)) {
				return fmt.Errorf("%w: %s writes class 0x%02x/0x%02x", ErrUnsupported, p.Name, w.Command, w.Subcommand)
			}
			if w.Convert == nil {
				return fmt.Errorf("%w: %s gnpWrite has nil convert", ErrUnsupported, p.Name)
			}
			if err := w.Convert.supportedForEncode(); err != nil {
				return fmt.Errorf("%w: %s gnpWrite: %v", ErrUnsupported, p.Name, err)
			}
			writeTargets = append(writeTargets, gnpTarget{addressByte(w.Address), byte(w.Command), byte(w.Subcommand)})
		case "gnpRead":
			r := op.GNPRead
			if r == nil {
				return fmt.Errorf("%w: %s has nil gnpRead in write", ErrUnsupported, p.Name)
			}
			if !allowedAddress(r.Address) {
				return fmt.Errorf("%w: %s write reads through unsupported address %d", ErrUnsupported, p.Name, *r.Address)
			}
			if r.Command < 0 || r.Command > 0xff || r.Subcommand < 0 || r.Subcommand > 0xff {
				return fmt.Errorf("%w: %s has an invalid write read command", ErrUnsupported, p.Name)
			}
			if !allowedQuery(byte(r.Command), byte(r.Subcommand)) {
				return fmt.Errorf("%w: %s write reads class 0x%02x/0x%02x", ErrUnsupported, p.Name, r.Command, r.Subcommand)
			}
			if r.Convert != nil {
				if err := r.Convert.supported(); err != nil {
					return fmt.Errorf("%w: %s write read: %v", ErrUnsupported, p.Name, err)
				}
			}
			if r.RequestConvert != nil {
				if err := r.RequestConvert.Convert.supportedForEncode(); err != nil {
					return fmt.Errorf("%w: %s write read request: %v", ErrUnsupported, p.Name, err)
				}
			}
			rmwTargets = append(rmwTargets, gnpTarget{addressByte(r.Address), byte(r.Command), byte(r.Subcommand)})
		case "assign":
			if op.Assign == nil {
				return fmt.Errorf("%w: %s has nil assign in write", ErrUnsupported, p.Name)
			}
			for _, converter := range op.Assign.Convert {
				if err := converter.supported(); err != nil {
					return fmt.Errorf("%w: %s write: %v", ErrUnsupported, p.Name, err)
				}
				if converter.Kind == "scale" {
					return fmt.Errorf("%w: %s write uses scale converter", ErrUnsupported, p.Name)
				}
			}
		case "assignIf":
			if op.AssignIf == nil {
				return fmt.Errorf("%w: %s has nil assignIf in write", ErrUnsupported, p.Name)
			}
		case "bitmaskInsert":
			if op.BitmaskInsert == nil {
				return fmt.Errorf("%w: %s has nil bitmaskInsert in write", ErrUnsupported, p.Name)
			}
			if op.BitmaskInsert.BitCount < 1 || op.BitmaskInsert.BitCount > 63 || op.BitmaskInsert.Offset < 0 || op.BitmaskInsert.Offset+op.BitmaskInsert.BitCount > 64 {
				return fmt.Errorf("%w: %s bitmaskInsert out of range", ErrUnsupported, p.Name)
			}
		default:
			return fmt.Errorf("%w: %s write uses %q", ErrUnsupported, p.Name, op.Kind)
		}
	}
	if len(writeTargets) == 0 || len(writeTargets) > 2 {
		return fmt.Errorf("%w: %s executes %d gnpWrite operations", ErrUnsupported, p.Name, len(writeTargets))
	}
	primaryWrite := writeTargets[0]
	if len(writeTargets) == 2 {
		// Camera room-default properties send one class 0x26 write followed by
		// VIDEO__SAVE_CAMERA_DEFAULTS (addr 2, class 0x13, op 0xa5).
		commit := writeTargets[1]
		if primaryWrite.class != classVideo || commit != (gnpTarget{addr: 2, class: classConfig, op: 0xa5}) {
			return fmt.Errorf("%w: %s executes unsupported multi-write sequence", ErrUnsupported, p.Name)
		}
	}
	readCount := 0
	for _, op := range p.Read {
		if op.Kind != "gnpRead" || op.GNPRead == nil {
			continue
		}
		readCount++
		rt := gnpTarget{addressByte(op.GNPRead.Address), byte(op.GNPRead.Command), byte(op.GNPRead.Subcommand)}
		softButtonPair := rt.addr == primaryWrite.addr && rt.class == classPairing && rt.op == 0x0b && primaryWrite.class == classPairing && primaryWrite.op == 0x0c
		if rt != primaryWrite && !softButtonPair {
			return fmt.Errorf("%w: %s read and write target different registers", ErrUnsupported, p.Name)
		}
	}
	if readCount == 0 {
		return fmt.Errorf("%w: %s read sends no GNP query", ErrUnsupported, p.Name)
	}
	for _, rt := range rmwTargets {
		if rt != primaryWrite {
			return fmt.Errorf("%w: %s read-modify-write reads a different register", ErrUnsupported, p.Name)
		}
	}
	return nil
}

// sensitiveNameParts marks properties that identify a unit or its network,
// whatever their value type says.
var sensitiveNameParts = []string{"serial", "macaddress", "ipaddress", "ipv4address", "ipv6address", "mobiledevice", "ssid", "password", "panic", "timezone", "assettag"}

// Sensitive reports whether a property name identifies the unit or its
// surroundings rather than describing a setting.
func Sensitive(name string) bool {
	lower := strings.ToLower(name)
	for _, part := range sensitiveNameParts {
		if strings.Contains(lower, part) {
			return true
		}
	}
	return false
}
