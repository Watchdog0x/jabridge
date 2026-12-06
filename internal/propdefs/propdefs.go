// Package propdefs loads Jabra's published property definitions and runs
// their read operations against a device.
//
// properties.json is the unmodified file from the npm package
// @gnaudio/jabra-properties-definition (Apache-2.0, GN Audio A/S). Version and
// SHA256 pin the embedded copy; a test fails when the file changes without
// them. To refresh: download the package, copy properties.json verbatim, update
// Version and SHA256, and update internal/assets/THIRD_PARTY_NOTICES.md.
//
// The package only reads. It runs a definition's read operations, never its
// write, execute or event lists. It never enters configuration mode, never
// follows an address override, and sends queries only to the GNP classes in
// allowedQuery. Eligible reports those limits before anything is sent, so a
// definition either runs completely or not at all.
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
	NeedsConfigMode bool
	// HasWrite, HasExecute and HasEvent record the lists this package never
	// runs. They exist so callers can see what a definition could do.
	HasWrite, HasExecute, HasEvent bool
}

// ValueType is the JSON-schema-like type of a property value.
type ValueType struct {
	Type string `json:"type"`
	Enum []any  `json:"enum"`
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
			Write           []json.RawMessage `json:"write"`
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
// reset, the file class 0x03 advances a cursor, and the firmware classes 0x07
// and 0x0f belong to the updater.
const (
	classDevInfo = 0x02
	classPairing = 0x0d
	classStatus  = 0x12
	classConfig  = 0x13
)

// allowedQuery reports whether a read may send a query to class/op.
func allowedQuery(class, op byte) bool {
	switch class {
	case classDevInfo, classStatus, classConfig:
		return true
	case classPairing:
		// Computer audio on dongles. Every other pairing-class subcommand
		// stays refused until it is reviewed on hardware.
		return op == 0x0f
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
			if r.Address != nil {
				return fmt.Errorf("%w: %s reads through an address override", ErrUnsupported, p.Name)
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
