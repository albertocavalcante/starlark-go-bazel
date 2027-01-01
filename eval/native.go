package eval

import (
	"fmt"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/native"
	"github.com/albertocavalcante/starlark-go-bazel/types"
)

// nativeModule is the "native" value of .bzl files. Its package functions work
// while a BUILD file is evaluated. Calling anything else there is an error, so
// that a macro cannot lose a target without a message.
//
// Every name exists, because .bzl files mention native rules that this package
// does not have, often in functions that never run.
type nativeModule struct {
	functions starlark.StringDict
}

var _ starlark.HasAttrs = (*nativeModule)(nil)

func newNativeModule() *nativeModule {
	functions := packageFunctions()
	functions["exports_files"] = starlark.NewBuiltin("exports_files", ExportsFilesBuiltin)
	functions["licenses"] = starlark.NewBuiltin("licenses", LicensesBuiltin)
	return &nativeModule{functions: functions}
}

// packageFunctions returns the functions that a BUILD file has by itself, and a
// .bzl file as native.NAME.
func packageFunctions() starlark.StringDict {
	return native.ModuleMembers()
}

func (*nativeModule) String() string        { return "<native>" }
func (*nativeModule) Type() string          { return "native" }
func (*nativeModule) Freeze()               {}
func (*nativeModule) Truth() starlark.Bool  { return starlark.True }
func (*nativeModule) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable: native") }

func (m *nativeModule) AttrNames() []string { return m.functions.Keys() }

func (m *nativeModule) Attr(name string) (starlark.Value, error) {
	return starlark.NewBuiltin("native."+name, func(thread *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if native.GetPackageContext(thread) == nil {
			// On a thread of the caller, such as the one of a module
			// extension, everything gives None.
			if !types.HasTargetRegistrar(thread) {
				return starlark.None, nil
			}
			return nil, fmt.Errorf("native.%s() can only be called while a BUILD file is evaluated", name)
		}
		if function, ok := m.functions[name]; ok {
			return starlark.Call(thread, function, args, kwargs)
		}
		return nil, fmt.Errorf("native.%s() is not supported", name)
	}), nil
}

// existingAttrs returns the attributes of a target as existing_rule() gives
// them: without private ones and ones without a value, with tuples for lists,
// and with a label as a string.
func existingAttrs(target *types.RuleInstance, repo, pkg string) map[string]starlark.Value {
	attrs := map[string]starlark.Value{"kind": starlark.String(target.RuleClassName())}
	for name, descriptor := range target.RuleClass().Attrs() {
		value, ok := target.GetAttrValue(name)
		if !ok || value == starlark.None {
			value = emptyValue(descriptor.Type, ok)
		}
		if value == nil {
			continue
		}
		convert := func(v starlark.Value) starlark.Value { return v }
		switch descriptor.Type {
		case types.AttrTypeLabel, types.AttrTypeLabelList, types.AttrTypeLabelKeyedStringDict,
			types.AttrTypeOutput, types.AttrTypeOutputList:
			convert = func(v starlark.Value) starlark.Value { return existingLabel(v, repo, pkg) }
		}
		if configurable, isConfigurable := value.(types.Configurable); isConfigurable {
			// The function gives no error, so there is none here.
			attrs[name], _ = configurable.ConvertValues(func(v starlark.Value) (starlark.Value, error) {
				return existingValue(v, convert, maxAttrDepth), nil
			})
			continue
		}
		attrs[name] = existingValue(value, convert, maxAttrDepth)
	}
	return attrs
}

// emptyValue is the value of an attribute that is not set or is None. It is nil
// if existing_rule() leaves the attribute out.
func emptyValue(attrType types.AttrType, isNone bool) starlark.Value {
	switch attrType {
	case types.AttrTypeString, types.AttrTypeInt, types.AttrTypeBool:
		if isNone {
			return nil
		}
		return map[types.AttrType]starlark.Value{
			types.AttrTypeString: starlark.String(""),
			types.AttrTypeInt:    starlark.MakeInt(0),
			types.AttrTypeBool:   starlark.False,
		}[attrType]
	case types.AttrTypeLabelList, types.AttrTypeStringList, types.AttrTypeOutputList, types.AttrTypeIntList:
		return starlark.Tuple{}
	case types.AttrTypeStringDict, types.AttrTypeStringListDict, types.AttrTypeLabelKeyedStringDict:
		return starlark.NewDict(0)
	}
	return nil
}

// maxAttrDepth is the depth of the deepest attribute, a dict of lists.
const maxAttrDepth = 2

// existingValue leaves values alone that are deeper than depth. No attribute has
// them, but a list can contain itself.
func existingValue(value starlark.Value, convert func(starlark.Value) starlark.Value, depth int) starlark.Value {
	if depth < 0 {
		return value
	}
	switch value := value.(type) {
	case *starlark.List:
		tuple := make(starlark.Tuple, 0, value.Len())
		for item := range value.Elements() {
			tuple = append(tuple, existingValue(item, convert, depth-1))
		}
		return tuple
	case starlark.Tuple:
		tuple := make(starlark.Tuple, 0, len(value))
		for _, item := range value {
			tuple = append(tuple, existingValue(item, convert, depth-1))
		}
		return tuple
	case *starlark.Dict:
		dict := starlark.NewDict(value.Len())
		for _, item := range value.Items() {
			// The keys are text or labels, so this cannot fail.
			_ = dict.SetKey(convert(item[0]), existingValue(item[1], convert, depth-1))
		}
		dict.Freeze()
		return dict
	}
	return convert(value)
}

// existingLabel writes a label as ":name" if it is in the package. Other values
// stay the same.
func existingLabel(value starlark.Value, repo, pkg string) starlark.Value {
	label, ok := value.(*types.Label)
	if !ok {
		return value
	}
	switch {
	case label.Repo() == repo && label.Pkg() == pkg:
		return starlark.String(":" + label.Name())
	case label.Repo() != "":
		return starlark.String(label.String())
	}
	return starlark.String(label.Display())
}
