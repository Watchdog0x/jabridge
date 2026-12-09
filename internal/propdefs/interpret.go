package propdefs

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Querier sends one GNP query and returns the reply payload without its
// header, as Jabridge's gnpQueryPayloadWithDataTimeout does.
type Querier interface {
	Query(class, op byte, request []byte) ([]byte, error)
}

// QuerierFunc adapts a function to Querier.
type QuerierFunc func(class, op byte, request []byte) ([]byte, error)

// Query implements Querier.
func (f QuerierFunc) Query(class, op byte, request []byte) ([]byte, error) {
	return f(class, op, request)
}

// AddressedQuerier extends Querier for definitions whose operations declare an
// explicit GNP address override (1..4). Address 0 selects the device default.
type AddressedQuerier interface {
	Querier
	QueryAddress(address, class, op byte, request []byte) ([]byte, error)
}

// AddressedQuerierFunc adapts a function to both Querier and AddressedQuerier.
type AddressedQuerierFunc func(address, class, op byte, request []byte) ([]byte, error)

// Query implements Querier using the default address (0).
func (f AddressedQuerierFunc) Query(class, op byte, request []byte) ([]byte, error) {
	return f(0, class, op, request)
}

// QueryAddress implements AddressedQuerier.
func (f AddressedQuerierFunc) QueryAddress(address, class, op byte, request []byte) ([]byte, error) {
	return f(address, class, op, request)
}

// Writer sends GNP queries (for read-modify-write definitions) and one GNP
// write command.
type Writer interface {
	AddressedQuerier
	WriteCommand(address, class, op byte, payload []byte) error
}

// Query is one GNP query a definition sends. Address 0 means the device's
// default GNP destination.
type Query struct {
	Address   byte
	Class, Op byte
	Request   []byte
}

// Command is one GNP write command produced by a definition. Address 0 means
// the device's default GNP destination.
type Command struct {
	Address   byte
	Class, Op byte
	Payload   []byte
}

const resultVariable = "return"

// Read runs the property's read operations through q and returns the value
// the definition assigns to "return". It checks Eligible first and sends
// nothing for an ineligible property.
func Read(q Querier, p Property) (any, error) {
	if err := Eligible(p); err != nil {
		return nil, err
	}
	env := map[string]any{}
	for index, op := range p.Read {
		if err := runOperation(q, env, op); err != nil {
			return nil, fmt.Errorf("%s step %d (%s): %w", p.Name, index+1, op.Kind, err)
		}
	}
	value, ok := env[resultVariable]
	if !ok {
		return nil, fmt.Errorf("%w: %s assigns no result", ErrValue, p.Name)
	}
	return value, nil
}

// ValidateValue checks that value matches p's Kind, enum/integer bounds, and
// any caller-supplied AllowedIntegers in opts, returning the normalized Go
// value (bool, string, or int64).
func ValidateValue(p Property, value any, opts WriteOptions) (any, error) {
	switch p.Kind() {
	case KindBool:
		b, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects boolean, got %T", ErrValue, p.Name, value)
		}
		return b, nil
	case KindEnum:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects enum string, got %T", ErrValue, p.Name, value)
		}
		for _, allowed := range p.EnumValues() {
			if allowed == s {
				return s, nil
			}
		}
		return nil, fmt.Errorf("%w: %s value %q is not in enum", ErrValue, p.Name, s)
	case KindInteger:
		n, ok := asInt(value)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects integer, got %T", ErrValue, p.Name, value)
		}
		if minVal, maxVal, hasBounds := p.IntBounds(); hasBounds {
			if n < minVal || n > maxVal {
				return nil, fmt.Errorf("%w: %s value %d outside [%d,%d]", ErrValue, p.Name, n, minVal, maxVal)
			}
		} else if len(opts.AllowedIntegers) == 0 && !opts.AllowWireIntBounds {
			return nil, fmt.Errorf("%w: %s integer has no bounds", ErrUnsupported, p.Name)
		} else if opts.AllowWireIntBounds {
			if lo, hi, ok := p.WireIntBounds(); ok && (n < lo || n > hi) {
				return nil, fmt.Errorf("%w: %s value %d outside [%d,%d]", ErrValue, p.Name, n, lo, hi)
			}
		}
		if len(opts.AllowedIntegers) > 0 {
			matched := false
			for _, allowed := range opts.AllowedIntegers {
				if allowed == n {
					matched = true
					break
				}
			}
			if !matched {
				return nil, fmt.Errorf("%w: %s value %d is not in allowed values", ErrValue, p.Name, n)
			}
		}
		return n, nil
	case KindString:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects string, got %T", ErrValue, p.Name, value)
		}
		if !utf8.ValidString(s) {
			return nil, fmt.Errorf("%w: %s string is not valid UTF-8", ErrValue, p.Name)
		}
		for _, r := range s {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("%w: %s string contains control character", ErrValue, p.Name)
			}
		}
		if sc := p.writeStringConverter(); sc != nil && sc.Encoding == "ascii" {
			for i := 0; i < len(s); i++ {
				if s[i] >= 0x80 {
					return nil, fmt.Errorf("%w: %s string contains non-ASCII byte", ErrValue, p.Name)
				}
			}
		}
		minLen, maxLen := p.StringBounds()
		if maxLen <= 0 || len(s) < minLen || len(s) > maxLen {
			return nil, fmt.Errorf("%w: %s length %d outside [%d,%d]", ErrValue, p.Name, len(s), minLen, maxLen)
		}
		return s, nil
	default:
		return nil, fmt.Errorf("%w: %s value kind is not writable", ErrUnsupported, p.Name)
	}
}

// PlanWriteAll checks WriteEligibleWithOptions and ValidateValue, executes p's
// write operations (using q only if p performs a read-modify-write gnpRead),
// and returns every GNP Command that WriteAll would send, without sending them.
func PlanWriteAll(q Querier, p Property, value any, opts WriteOptions) ([]Command, error) {
	if err := WriteEligibleWithOptions(p, opts); err != nil {
		return nil, err
	}
	normalized, err := ValidateValue(p, value, opts)
	if err != nil {
		return nil, err
	}
	env := map[string]any{resultVariable: normalized}
	var cmds []Command
	for index, op := range p.Write {
		if op.Kind == "gnpWrite" {
			w := op.GNPWrite
			encoded, err := w.Convert.encode(getPath(env, variableOr(w.VariableName)))
			if err != nil {
				return nil, fmt.Errorf("%s step %d (gnpWrite): %w", p.Name, index+1, err)
			}
			cmds = append(cmds, Command{
				Address: addressByte(w.Address),
				Class:   byte(w.Command),
				Op:      byte(w.Subcommand),
				Payload: encoded,
			})
			continue
		}
		if err := runOperation(q, env, op); err != nil {
			return nil, fmt.Errorf("%s step %d (%s): %w", p.Name, index+1, op.Kind, err)
		}
	}
	if len(cmds) == 0 {
		return nil, fmt.Errorf("%w: %s produced no write command", ErrUnsupported, p.Name)
	}
	return cmds, nil
}

// PlanWrite returns the single GNP Command for a single-write property.
// Multi-write properties (such as camera room defaults) must use PlanWriteAll.
func PlanWrite(q Querier, p Property, value any, opts WriteOptions) (Command, error) {
	cmds, err := PlanWriteAll(q, p, value, opts)
	if err != nil {
		return Command{}, err
	}
	if len(cmds) != 1 {
		return Command{}, fmt.Errorf("%w: %s requires %d write commands; use PlanWriteAll", ErrUnsupported, p.Name, len(cmds))
	}
	return cmds[0], nil
}

// WriteAll plans p's write command(s) (running any safe read-modify-write
// gnpRead through w) and sends them in order via w.WriteCommand.
func WriteAll(w Writer, p Property, value any, opts WriteOptions) ([]Command, error) {
	if w == nil {
		return nil, fmt.Errorf("%w: nil writer", ErrDevice)
	}
	cmds, err := PlanWriteAll(w, p, value, opts)
	if err != nil {
		return nil, err
	}
	for _, cmd := range cmds {
		if err := w.WriteCommand(cmd.Address, cmd.Class, cmd.Op, cmd.Payload); err != nil {
			return cmds, fmt.Errorf("%w: %w", ErrDevice, err)
		}
	}
	return cmds, nil
}

// Write plans and executes p's write command(s) via w.WriteCommand, returning
// the primary (first) Command.
func Write(w Writer, p Property, value any, opts WriteOptions) (Command, error) {
	cmds, err := WriteAll(w, p, value, opts)
	if len(cmds) == 0 {
		return Command{}, err
	}
	return cmds[0], err
}

var errProbe = errors.New("probe")

// FirstQuery returns the first query Read would send for the property, without
// sending it. ok is false when the property is ineligible or sends nothing.
func FirstQuery(p Property) (query Query, ok bool) {
	probe := AddressedQuerierFunc(func(address, class, op byte, request []byte) ([]byte, error) {
		query = Query{Address: address, Class: class, Op: op, Request: append([]byte(nil), request...)}
		ok = true
		return nil, errProbe
	})
	_, _ = Read(probe, p)
	return query, ok
}

func runOperation(q Querier, env map[string]any, op Operation) error {
	switch op.Kind {
	case "gnpRead":
		return runGNPRead(q, env, op.GNPRead)
	case "assign":
		value, err := applyAll(op.Assign.Convert, getPath(env, op.Assign.From))
		if err != nil {
			return err
		}
		return setPath(env, op.Assign.To, value)
	case "concat":
		first, ok1 := getPath(env, op.Concat.First).([]any)
		second, ok2 := getPath(env, op.Concat.Second).([]any)
		if !ok1 || !ok2 {
			return fmt.Errorf("%w: concat needs two lists", ErrValue)
		}
		joined := append(append(make([]any, 0, len(first)+len(second)), first...), second...)
		return setPath(env, outputOr(op.Concat.Output), joined)
	case "equals", "notEquals":
		equal := valuesEqual(getPath(env, op.Compare.Operand1), getPath(env, op.Compare.Operand2))
		if op.Kind == "notEquals" {
			equal = !equal
		}
		return setPath(env, outputOr(op.Compare.Output), equal)
	case "assignIf":
		condition, ok := getPath(env, op.AssignIf.Condition).(bool)
		if !ok {
			return fmt.Errorf("%w: assignIf condition is not a boolean", ErrValue)
		}
		source := op.AssignIf.Else
		if condition {
			source = op.AssignIf.Then
		}
		return setPath(env, outputOr(op.AssignIf.Output), cloneValue(getPath(env, source)))
	case "bitmaskInsert":
		target, ok1 := asInt(getPath(env, op.BitmaskInsert.Target))
		value, ok2 := asInt(getPath(env, op.BitmaskInsert.Value))
		if !ok1 || !ok2 {
			return fmt.Errorf("%w: bitmaskInsert needs numbers", ErrValue)
		}
		if op.BitmaskInsert.BitCount < 1 || op.BitmaskInsert.BitCount > 63 || op.BitmaskInsert.Offset < 0 || op.BitmaskInsert.Offset+op.BitmaskInsert.BitCount > 64 {
			return fmt.Errorf("%w: bitmaskInsert out of range", ErrValue)
		}
		mask := (int64(1)<<op.BitmaskInsert.BitCount - 1) << op.BitmaskInsert.Offset
		result := (target &^ mask) | ((value << op.BitmaskInsert.Offset) & mask)
		return setPath(env, op.BitmaskInsert.Into, result)
	}
	return fmt.Errorf("%w: operation %q", ErrUnsupported, op.Kind)
}

func runGNPRead(q Querier, env map[string]any, read *GNPRead) error {
	if q == nil {
		return fmt.Errorf("%w: nil querier", ErrDevice)
	}
	var request []byte
	if read.RequestConvert != nil {
		encoded, err := read.RequestConvert.Convert.encode(getPath(env, read.RequestConvert.InputName))
		if err != nil {
			return fmt.Errorf("request: %w", err)
		}
		request = encoded
	}
	var (
		payload []byte
		err     error
	)
	if read.Address != nil {
		aq, ok := q.(AddressedQuerier)
		if !ok {
			return fmt.Errorf("%w: address %d requires an address-aware querier", ErrUnsupported, *read.Address)
		}
		payload, err = aq.QueryAddress(byte(*read.Address), byte(read.Command), byte(read.Subcommand), request)
	} else {
		payload, err = q.Query(byte(read.Command), byte(read.Subcommand), request)
	}
	if err != nil {
		if errors.Is(err, errProbe) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrDevice, err)
	}
	var value any
	if read.Convert != nil {
		if value, _, err = read.Convert.decode(payload); err != nil {
			return fmt.Errorf("reply %x: %w", payload, err)
		}
	} else {
		items := make([]any, len(payload))
		for i, b := range payload {
			items[i] = int64(b)
		}
		value = items
	}
	env[variableOr(read.VariableName)] = value
	return nil
}

func outputOr(name string) string {
	if name == "" {
		return resultVariable
	}
	return name
}

func variableOr(name string) string {
	return outputOr(name)
}

type pathSegment struct {
	name  string
	index int // -1 when the segment has no index
}

func parsePath(path string) ([]pathSegment, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: empty path", ErrValue)
	}
	parts := strings.Split(path, ".")
	segments := make([]pathSegment, 0, len(parts))
	for _, part := range parts {
		segment := pathSegment{name: part, index: -1}
		if open := strings.IndexByte(part, '['); open >= 0 {
			if !strings.HasSuffix(part, "]") {
				return nil, fmt.Errorf("%w: malformed path %q", ErrValue, path)
			}
			index, err := strconv.Atoi(part[open+1 : len(part)-1])
			if err != nil || index < 0 {
				return nil, fmt.Errorf("%w: unsupported path %q", ErrUnsupported, path)
			}
			segment.name, segment.index = part[:open], index
		}
		if segment.name == "" {
			return nil, fmt.Errorf("%w: malformed path %q", ErrValue, path)
		}
		segments = append(segments, segment)
	}
	return segments, nil
}

// getPath reads a dotted path; a missing value or the source "nowhere" is nil.
func getPath(env map[string]any, path string) any {
	if path == "nowhere" {
		return nil
	}
	segments, err := parsePath(path)
	if err != nil {
		return nil
	}
	var current any = env
	for _, segment := range segments {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current, ok = object[segment.name]
		if !ok {
			return nil
		}
		if segment.index >= 0 {
			list, ok := current.([]any)
			if !ok || segment.index >= len(list) {
				return nil
			}
			current = list[segment.index]
		}
	}
	return current
}

// setPath writes a dotted path, creating intermediate objects. Writing into a
// list element is not supported.
func setPath(env map[string]any, path string, value any) error {
	segments, err := parsePath(path)
	if err != nil {
		return err
	}
	current := env
	for i, segment := range segments {
		if segment.index >= 0 {
			return fmt.Errorf("%w: assignment into list element %q", ErrUnsupported, path)
		}
		if i == len(segments)-1 {
			current[segment.name] = value
			return nil
		}
		next, exists := current[segment.name]
		if !exists {
			child := map[string]any{}
			current[segment.name] = child
			current = child
			continue
		}
		child, ok := next.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: %q is not an object", ErrValue, segment.name)
		}
		current = child
	}
	return nil
}

// AsBool reports a boolean result.
func AsBool(value any) (bool, bool) {
	b, ok := value.(bool)
	return b, ok
}

// AsInt reports a whole-number result.
func AsInt(value any) (int64, bool) {
	return asInt(value)
}

// AsString reports a string result.
func AsString(value any) (string, bool) {
	s, ok := value.(string)
	return s, ok
}

// ValuesEqual compares two decoded or validated property values.
func ValuesEqual(a, b any) bool {
	return valuesEqual(a, b)
}
