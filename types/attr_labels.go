package types

import (
	"fmt"
	"slices"

	"go.starlark.net/starlark"
)

// LabelResolver turns the text of a label into a label.
type LabelResolver func(text string) (*Label, error)

// LabelsIn returns a resolver for a file of a package. A label without a package
// means a target of that package.
func LabelsIn(repo, pkg string) LabelResolver {
	return func(text string) (*Label, error) { return parseLabelIn(text, repo, pkg) }
}

// ResolveLabels replaces the text of each label in a value of this type by the
// label. Other types have no labels, and their values stay the same. The value
// must have the right type, see Convert.
func (t AttrType) ResolveLabels(value starlark.Value, resolve LabelResolver) (starlark.Value, error) {
	switch t {
	case AttrTypeLabel, AttrTypeOutput:
		return resolveLabel(value, resolve)
	case AttrTypeLabelList, AttrTypeOutputList:
		iterable, ok := value.(starlark.Iterable)
		if !ok {
			return value, nil
		}
		labels := slices.Collect(starlark.Elements(iterable))
		for i, item := range labels {
			label, err := resolveLabel(item, resolve)
			if err != nil {
				return nil, err
			}
			labels[i] = label
		}
		return frozen(starlark.NewList(labels)), nil
	case AttrTypeLabelKeyedStringDict:
		dict, ok := value.(*starlark.Dict)
		if !ok {
			return value, nil
		}
		resolved := starlark.NewDict(dict.Len())
		for key, item := range dict.Entries() {
			label, err := resolveLabel(key, resolve)
			if err != nil {
				return nil, err
			}
			if _, found, _ := resolved.Get(label); found {
				return nil, fmt.Errorf("the label %s is there twice", labelText(label))
			}
			if err := resolved.SetKey(label, item); err != nil {
				return nil, err
			}
		}
		return frozen(resolved), nil
	}
	return value, nil
}

func resolveLabel(value starlark.Value, resolve LabelResolver) (starlark.Value, error) {
	if text, ok := value.(starlark.String); ok {
		return resolve(string(text))
	}
	return value, nil
}

// checkNoDuplicateLabel fails if a list of labels has the same label twice.
func checkNoDuplicateLabel(attrType AttrType, value starlark.Value) error {
	list, ok := value.(*starlark.List)
	if attrType != AttrTypeLabelList || !ok {
		return nil
	}
	seen := make(map[string]bool, list.Len())
	for item := range list.Elements() {
		if seen[item.String()] {
			return fmt.Errorf("the label %s is there twice", labelText(item))
		}
		seen[item.String()] = true
	}
	return nil
}

func labelText(value starlark.Value) string {
	if label, ok := value.(*Label); ok {
		return label.Display()
	}
	return value.String()
}

// ResolveLabels replaces the text of each label in the attributes by the label,
// for a target of the given package. It fails for an invalid label, and for a
// list that has the same label twice.
func (ri *RuleInstance) ResolveLabels(repo, pkg string) error {
	resolve := LabelsIn(repo, pkg)
	for name, attr := range ri.ruleClass.attrs {
		value, ok := ri.attrValues[name]
		if !ok || value == starlark.None {
			continue
		}
		convert := func(value starlark.Value) (starlark.Value, error) {
			resolved, err := attr.Type.ResolveLabels(value, resolve)
			if err != nil {
				return nil, err
			}
			if name == "visibility" {
				return resolved, nil // Bazel allows duplicates here.
			}
			return resolved, checkNoDuplicateLabel(attr.Type, resolved)
		}
		var err error
		if configurable, isConfigurable := value.(Configurable); isConfigurable {
			value, err = configurable.ConvertValues(convert)
		} else {
			value, err = convert(value)
		}
		if err != nil {
			return fmt.Errorf("attribute %q: %w", name, err)
		}
		ri.attrValues[name] = value
	}
	ri.resolved = true
	return nil
}

// possibleValues returns the value, or each value that a select() can give.
func possibleValues(value starlark.Value) []starlark.Value {
	if configurable, ok := value.(Configurable); ok {
		return configurable.PossibleValues()
	}
	return []starlark.Value{value}
}

// elements returns the elements of a list or the keys of a dict, or the value.
func elements(value starlark.Value) []starlark.Value {
	if iterable, ok := value.(starlark.Iterable); ok {
		return slices.Collect(starlark.Elements(iterable))
	}
	return []starlark.Value{value}
}

// labelsIn returns the labels of an attribute, each of them once. It has the
// labels of every branch of a select().
func labelsIn(value starlark.Value) []*Label {
	var labels []*Label
	seen := map[string]bool{}
	for _, possible := range possibleValues(value) {
		for _, item := range elements(possible) {
			label, ok := item.(*Label)
			if text, isText := item.(starlark.String); isText {
				// The target was not made by a BUILD file.
				var err error
				label, err = ParseLabel(string(text))
				ok = err == nil
			}
			if ok && !seen[label.String()] {
				seen[label.String()] = true
				labels = append(labels, label)
			}
		}
	}
	return labels
}
