package builtins

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/albertocavalcante/starlark-go-bazel/types"
)

// SelectorValue represents a single select() call's value.
// It holds a dict mapping configuration conditions to values.
//
// Reference: bazel/src/main/java/com/google/devtools/build/lib/packages/SelectorValue.java
type SelectorValue struct {
	conditions   map[string]starlark.Value // Condition label -> value
	order        []string                  // The conditions in their order
	noMatchError string                    // Custom error message for no match
	frozen       bool
}

var (
	_ starlark.Value     = (*SelectorValue)(nil)
	_ starlark.HasBinary = (*SelectorValue)(nil)
)

// String returns the Starlark representation.
func (s *SelectorValue) String() string {
	var sb strings.Builder
	sb.WriteString("select({")

	for i, k := range s.order {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, "%q: ", k)
		sb.WriteString(s.conditions[k].String())
	}
	sb.WriteString("})")
	return sb.String()
}

// Type returns "selector".
func (s *SelectorValue) Type() string { return "selector" }

// Freeze marks the selector as frozen.
func (s *SelectorValue) Freeze() {
	if s.frozen {
		return
	}
	s.frozen = true
	for _, v := range s.conditions {
		v.Freeze()
	}
}

// Truth returns true.
func (s *SelectorValue) Truth() starlark.Bool { return true }

// Hash returns an error (selectors are not hashable).
func (s *SelectorValue) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: selector")
}

// valueType returns the type of the first value, like Bazel, which accepts
// values of other types after it.
func (s *SelectorValue) valueType() string {
	if len(s.order) == 0 {
		return emptyType
	}
	return combinedType(s.conditions[s.order[0]])
}

// emptyType is the type of a zero value. Only Go code can make one.
const emptyType = "list"

// Conditions returns a copy of the conditions and their values.
func (s *SelectorValue) Conditions() map[string]starlark.Value { return maps.Clone(s.conditions) }

// NoMatchError returns the custom error message.
func (s *SelectorValue) NoMatchError() string { return s.noMatchError }

// Binary implements HasBinary, allowing select() + list and select() | dict.
func (s *SelectorValue) Binary(op syntax.Token, y starlark.Value, side starlark.Side) (starlark.Value, error) {
	// Create a SelectorList from this selector, then delegate to it
	list := &SelectorList{
		elements: []starlark.Value{s},
	}
	return list.Binary(op, y, side)
}

// SelectorList represents a concatenation of selects and native values.
// Example: [":default"] + select({...}) + select({...})
//
// Reference: bazel/src/main/java/com/google/devtools/build/lib/packages/SelectorList.java
type SelectorList struct {
	elements []starlark.Value // Mix of native values and SelectorValues
	frozen   bool
}

var (
	_ starlark.Value     = (*SelectorList)(nil)
	_ starlark.HasBinary = (*SelectorList)(nil)
	_ types.Configurable = (*SelectorList)(nil)
)

// String returns the Starlark representation.
func (sl *SelectorList) String() string {
	if len(sl.elements) == 0 {
		return "[]"
	}
	if len(sl.elements) == 1 {
		return sl.elements[0].String()
	}

	var parts []string
	for _, elem := range sl.elements {
		parts = append(parts, elem.String())
	}
	return strings.Join(parts, " "+sl.operator().String()+" ")
}

// Type returns "select".
func (sl *SelectorList) Type() string { return "select" }

// Freeze marks the selector list as frozen.
func (sl *SelectorList) Freeze() {
	if sl.frozen {
		return
	}
	sl.frozen = true
	for _, v := range sl.elements {
		v.Freeze()
	}
}

// Truth returns true.
func (sl *SelectorList) Truth() starlark.Bool { return true }

// Hash returns an error (selector lists are not hashable).
func (sl *SelectorList) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: select")
}

// Elements returns the list of elements.
func (sl *SelectorList) Elements() []starlark.Value { return sl.elements }

// PossibleValues returns the values of every condition, in their order, and the
// values added to them. It implements types.Configurable.
func (sl *SelectorList) PossibleValues() []starlark.Value {
	var values []starlark.Value
	for _, element := range sl.elements {
		if selector, ok := element.(*SelectorValue); ok {
			for _, condition := range selector.order {
				values = append(values, selector.conditions[condition])
			}
		} else {
			values = append(values, element)
		}
	}
	return values
}

// IsSum tells whether more than one part is added up. It implements
// types.Configurable.
func (sl *SelectorList) IsSum() bool { return len(sl.elements) > 1 }

// ConvertValues returns a copy in which each possible value is converted. It
// implements types.Configurable.
func (sl *SelectorList) ConvertValues(convert func(starlark.Value) (starlark.Value, error)) (starlark.Value, error) {
	convertUnlessNone := func(value starlark.Value) (starlark.Value, error) {
		if value == starlark.None {
			return value, nil
		}
		return convert(value)
	}
	converted := &SelectorList{elements: make([]starlark.Value, len(sl.elements))}
	for i, element := range sl.elements {
		selector, ok := element.(*SelectorValue)
		if !ok {
			value, err := convertUnlessNone(element)
			if err != nil {
				return nil, err
			}
			converted.elements[i] = value
			continue
		}
		conditions := make(map[string]starlark.Value, len(selector.conditions))
		for condition, old := range selector.conditions {
			value, err := convertUnlessNone(old)
			if err != nil {
				return nil, fmt.Errorf("in select(), condition %q: %w", condition, err)
			}
			conditions[condition] = value
		}
		converted.elements[i] = &SelectorValue{conditions: conditions, order: selector.order, noMatchError: selector.noMatchError}
	}
	return converted, nil
}

// combinedType returns the type of a value for adding it to others. A tuple is
// the same as a list.
func combinedType(value starlark.Value) string {
	switch value := value.(type) {
	case *SelectorList:
		if len(value.elements) == 0 {
			return emptyType
		}
		return combinedType(value.elements[0])
	case *SelectorValue:
		return value.valueType()
	case starlark.Tuple:
		return "list"
	}
	return value.Type()
}

// operator returns the operator that joins the parts: | for dicts, and + for
// all others.
func (sl *SelectorList) operator() syntax.Token {
	if combinedType(sl) == "dict" {
		return syntax.PIPE
	}
	return syntax.PLUS
}

// Binary implements HasBinary: + joins values, and | joins dicts.
func (sl *SelectorList) Binary(op syntax.Token, y starlark.Value, side starlark.Side) (starlark.Value, error) {
	if op != syntax.PLUS && op != syntax.PIPE {
		return nil, nil // Let starlark handle the error
	}
	var left, right starlark.Value = sl, y
	if side == starlark.Right {
		left, right = y, sl
	}
	if combinedType(left) != combinedType(right) {
		return nil, fmt.Errorf("cannot combine incompatible types (%s, %s)", describeType(left), describeType(right))
	}
	if op != sl.operator() {
		return nil, nil
	}
	return &SelectorList{elements: slices.Concat(parts(left), parts(right))}, nil
}

// describeType names the type of a value in an error.
func describeType(value starlark.Value) string {
	switch value.(type) {
	case *SelectorList, *SelectorValue:
		return "select of " + combinedType(value)
	}
	return value.Type()
}

// parts returns the parts of a sum, or the value itself.
func parts(value starlark.Value) []starlark.Value {
	if sum, ok := value.(*SelectorList); ok {
		return sum.elements
	}
	return []starlark.Value{value}
}

// Select is the Starlark select() builtin function.
//
// Signature:
//
//	select(x, no_match_error = "")
//
// The select() function creates a configurable attribute value.
// The dict maps configuration conditions (labels) to values.
// At analysis time, Bazel evaluates which condition matches and
// uses the corresponding value.
//
// Special keys:
//   - "//conditions:default" - matches when no other condition matches
//
// Reference: bazel/src/main/java/com/google/devtools/build/lib/packages/SelectorList.java
func Select(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		x            *starlark.Dict
		noMatchError string
	)

	if err := starlark.UnpackArgs("select", args, kwargs,
		"x", &x,
		"no_match_error?", &noMatchError,
	); err != nil {
		return nil, err
	}

	if x.Len() == 0 {
		return nil, fmt.Errorf("select({}) with an empty dictionary can never resolve because it includes no conditions to match")
	}

	// Convert the dict to our internal representation
	conditions := make(map[string]starlark.Value)
	var order []string
	for _, item := range x.Items() {
		key := item[0]
		val := item[1]

		var keyStr string
		switch k := key.(type) {
		case starlark.String:
			keyStr = string(k)
		case *types.Label:
			keyStr = k.Display()
		default:
			keyStr = key.String()
		}

		if _, exists := conditions[keyStr]; !exists {
			order = append(order, keyStr)
		}
		conditions[keyStr] = val
	}

	selector := &SelectorValue{
		conditions:   conditions,
		order:        order,
		noMatchError: noMatchError,
	}

	// Return a SelectorList wrapping the single selector
	return &SelectorList{elements: []starlark.Value{selector}}, nil
}
