package types

import (
	"fmt"
	"slices"

	"go.starlark.net/starlark"
)

// Convert returns the value as an attribute of this type holds it: a bool for 0
// and 1, and a list for another value with elements, such as the keys of a dict.
// It fails if the value, or a value inside it, does not have the right type.
func (t AttrType) Convert(value starlark.Value) (starlark.Value, error) {
	switch t {
	case AttrTypeStringList:
		return convertList(AttrTypeString, value)
	case AttrTypeIntList:
		return convertList(AttrTypeInt, value)
	case AttrTypeLabelList:
		return convertList(AttrTypeLabel, value)
	case AttrTypeOutputList:
		return convertList(AttrTypeOutput, value)
	case AttrTypeStringDict:
		return convertDict(AttrTypeString, AttrTypeString, value)
	case AttrTypeStringListDict:
		return convertDict(AttrTypeString, AttrTypeStringList, value)
	case AttrTypeLabelKeyedStringDict:
		return convertDict(AttrTypeLabel, AttrTypeString, value)
	case AttrTypeBool:
		return convertBool(value)
	}
	return value, t.checkSingle(value)
}

// checkSingle checks a value that is neither a list nor a dict.
func (t AttrType) checkSingle(value starlark.Value) error {
	want, ok := string(t), false
	switch t {
	case AttrTypeString:
		_, ok = value.(starlark.String)
	case AttrTypeInt:
		var number starlark.Int
		if number, ok = value.(starlark.Int); ok {
			if _, err := starlark.AsInt32(number); err != nil {
				return fmt.Errorf("the number %s does not fit in 32 bits", number)
			}
		}
	case AttrTypeLabel:
		want = "label (string or Label)"
		switch value.(type) {
		case starlark.String, *Label:
			ok = true
		}
	case AttrTypeOutput:
		want = "string (output name)"
		switch value.(type) {
		case starlark.String, *Label:
			ok = true
		}
	default:
		return nil // A type that another package defines.
	}
	if !ok {
		return fmt.Errorf("expected %s, got %s", want, value.Type())
	}
	return nil
}

func convertBool(value starlark.Value) (starlark.Value, error) {
	switch value := value.(type) {
	case starlark.Bool:
		return value, nil
	case starlark.Int:
		if number, isSmall := value.Int64(); isSmall && (number == 0 || number == 1) {
			return starlark.Bool(number == 1), nil
		}
		return nil, fmt.Errorf("expected bool, 0 or 1, got %s", value)
	}
	return nil, fmt.Errorf("expected bool, got %s", value.Type())
}

func convertList(element AttrType, value starlark.Value) (starlark.Value, error) {
	iterable, ok := value.(starlark.Iterable)
	if !ok {
		return nil, fmt.Errorf("expected list, got %s", value.Type())
	}
	items := slices.Collect(starlark.Elements(iterable))
	for i, item := range items {
		if err := element.checkSingle(item); err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
	}
	switch value.(type) {
	case *starlark.List, starlark.Tuple:
		return value, nil
	}
	return starlark.NewList(items), nil
}

// convertDict keeps the dict itself if its values need no change.
func convertDict(key, element AttrType, value starlark.Value) (starlark.Value, error) {
	dict, ok := value.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("expected dict, got %s", value.Type())
	}
	converted := starlark.NewDict(dict.Len())
	changed := false
	for k, v := range dict.Entries() {
		if err := key.checkSingle(k); err != nil {
			return nil, fmt.Errorf("key %s: %w", k, err)
		}
		newValue, err := element.Convert(v)
		if err != nil {
			return nil, fmt.Errorf("value of key %s: %w", k, err)
		}
		if err := converted.SetKey(k, newValue); err != nil {
			return nil, err
		}
		changed = changed || newValue.Type() != v.Type()
	}
	if changed {
		return converted, nil
	}
	return dict, nil
}
