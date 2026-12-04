package propdefs

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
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

// Query is one GNP query a definition sends.
type Query struct {
	Class, Op byte
	Request   []byte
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

var errProbe = errors.New("probe")

// FirstQuery returns the first query Read would send for the property, without
// sending it. ok is false when the property is ineligible or sends nothing.
func FirstQuery(p Property) (query Query, ok bool) {
	probe := QuerierFunc(func(class, op byte, request []byte) ([]byte, error) {
		query = Query{Class: class, Op: op, Request: append([]byte(nil), request...)}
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
	var request []byte
	if read.RequestConvert != nil {
		encoded, err := read.RequestConvert.Convert.encode(getPath(env, read.RequestConvert.InputName))
		if err != nil {
			return fmt.Errorf("request: %w", err)
		}
		request = encoded
	}
	payload, err := q.Query(byte(read.Command), byte(read.Subcommand), request)
	if err != nil {
		if errors.Is(err, errProbe) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrDevice, err)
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
