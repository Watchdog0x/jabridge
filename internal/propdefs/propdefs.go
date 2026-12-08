// Package propdefs loads Jabra's published property definitions and runs
// their read and safe write operations against a device.
//
// properties.json is the unmodified file from the npm package
// @gnaudio/jabra-properties-definition (Apache-2.0, GN Audio A/S). Version and
// SHA256 pin the embedded copy; a test fails when the file changes without
// them. To refresh: download the package, copy properties.json verbatim, update
// Version and SHA256, and update internal/assets/THIRD_PARTY_NOTICES.md.
//
// Eligible and WriteEligible enforce strict safety gates before anything is
// sent: reads allow only the safe classes in allowedQuery and explicit GNP
// addresses 1..4; writes allow only non-config-mode, non-sensitive,
// non-denied scalar properties (boolean, enum, bounded integer) that emit a
// single atomic gnpWrite on class 0x13 (configuration) or 0x26 (runtime video
// controls) targeting the same register and address as their read. Execute,
// event, wait, firmware, reset, pairing, admin, and config-mode lists are
// never run.
package propdefs

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	Type    string   `json:"type"`
	Enum    []any    `json:"enum"`
	Minimum *float64 `json:"minimum"`
	Maximum *float64 `json:"maximum"`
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
	// KindOther covers free strings, objects, arrays and numbers with decimals.
	KindOther Kind = iota
	KindBool
	KindEnum
	KindInteger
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

// GNP classes whose queries are plain reads. Everything else is refused: the
// pairing class 0x0d holds configuration mode, search, pairing and factory
// reset, the file class 0x03 advances a cursor, the firmware classes 0x07 and
// 0x0f belong to the updater, and 0x29 holds network/admin state.
const (
	classDevInfo = 0x02
	classPairing = 0x0d
	classStatus  = 0x12
	classConfig  = 0x13
	classVideo   = 0x26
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
		// Computer audio on dongles. Every other pairing-class subcommand
		// stays refused until it is reviewed on hardware.
		return op == 0x0f
	}
	return false
}

// allowedWriteClass reports whether a dynamic write may send a command to class.
func allowedWriteClass(class byte) bool {
	return class == classConfig || class == classVideo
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
// discrete integer values from an exact firmware model catalog) for
// WriteEligibleWithOptions, ValidateValue, PlanWrite, and Write.
type WriteOptions struct {
	AllowedIntegers []int64
}

// writeDeniedNameParts excludes config-mode, security/admin, network/remote,
// pairing/radio, language/voice-pack, USB/DECT/hardware-mode, kiosk/lock, and
// internal calibration properties from dynamic writes.
var writeDeniedNameParts = []string{
	"configmode",
	"firmware",
	"factory",
	"reset",
	"reboot",
	"boot",
	"admin",
	"pin",
	"cert",
	"protect",
	"remotemanagement",
	"network",
	"ethernet",
	"wifi",
	"wlan",
	"pairing",
	"bluetoothlowenergy",
	"language",
	"usbdevicetype",
	"dectenvmode",
	"ehookprotocol",
	"terminationswitch",
	"communicationprotocol",
	"hiddevice",
	"shareddevicemode",
	"publicmode",
	"calibration",
	"personalization",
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

// WriteEligible reports whether p can be safely written through Write using
// only the bounds declared in properties.json. It sends nothing.
func WriteEligible(p Property) error {
	return WriteEligibleWithOptions(p, WriteOptions{})
}

// WriteEligibleWithOptions reports whether p can be safely written with the
// given caller-verified constraints. It sends nothing.
func WriteEligibleWithOptions(p Property, opts WriteOptions) error {
	if err := Eligible(p); err != nil {
		return err
	}
	if p.NeedsConfigMode {
		return fmt.Errorf("%w: %s requires configuration mode", ErrUnsupported, p.Name)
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
		if len(p.EnumValues()) == 0 {
			return fmt.Errorf("%w: %s has no enum values", ErrUnsupported, p.Name)
		}
	case KindInteger:
		minVal, maxVal, hasBounds := p.IntBounds()
		if !hasBounds && len(opts.AllowedIntegers) == 0 {
			return fmt.Errorf("%w: %s integer has no bounds", ErrUnsupported, p.Name)
		}
		if hasBounds {
			for _, allowed := range opts.AllowedIntegers {
				if allowed < minVal || allowed > maxVal {
					return fmt.Errorf("%w: %s allowed integer %d outside [%d,%d]", ErrUnsupported, p.Name, allowed, minVal, maxVal)
				}
			}
		}
	default:
		return fmt.Errorf("%w: %s value kind is not writable", ErrUnsupported, p.Name)
	}

	type gnpTarget struct {
		addr, class, op byte
	}
	var (
		writeCount  int
		writeTarget gnpTarget
		rmwTargets  []gnpTarget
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
			if !allowedWriteClass(byte(w.Command)) {
				return fmt.Errorf("%w: %s writes class 0x%02x/0x%02x", ErrUnsupported, p.Name, w.Command, w.Subcommand)
			}
			if w.Convert == nil {
				return fmt.Errorf("%w: %s gnpWrite has nil convert", ErrUnsupported, p.Name)
			}
			if err := w.Convert.supportedForEncode(); err != nil {
				return fmt.Errorf("%w: %s gnpWrite: %v", ErrUnsupported, p.Name, err)
			}
			writeCount++
			writeTarget = gnpTarget{addressByte(w.Address), byte(w.Command), byte(w.Subcommand)}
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
			if !allowedWriteClass(byte(r.Command)) {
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
	if writeCount != 1 {
		return fmt.Errorf("%w: %s executes %d gnpWrite operations", ErrUnsupported, p.Name, writeCount)
	}
	readCount := 0
	for _, op := range p.Read {
		if op.Kind != "gnpRead" || op.GNPRead == nil {
			continue
		}
		readCount++
		rt := gnpTarget{addressByte(op.GNPRead.Address), byte(op.GNPRead.Command), byte(op.GNPRead.Subcommand)}
		if rt != writeTarget {
			return fmt.Errorf("%w: %s read and write target different registers", ErrUnsupported, p.Name)
		}
	}
	if readCount == 0 {
		return fmt.Errorf("%w: %s read sends no GNP query", ErrUnsupported, p.Name)
	}
	for _, rt := range rmwTargets {
		if rt != writeTarget {
			return fmt.Errorf("%w: %s read-modify-write reads a different register", ErrUnsupported, p.Name)
		}
	}
	return nil
}

// sensitiveNameParts marks properties that identify a unit or its network,
// whatever their value type says.
var sensitiveNameParts = []string{"serial", "macaddress", "ipaddress", "ssid", "password", "panic", "timezone", "assettag"}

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
