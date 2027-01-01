package eval

import (
	"path"
	"slices"
	"strconv"
	"strings"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/types"
)

// typeBuiltin is type() of Starlark, except that an instance of any provider
// is a "struct", as in Bazel. Its Go type keeps the name of the provider:
// go-starlark compares two values directly if they have the same type name, and
// starlarkstruct panics when the other value is not a *starlarkstruct.Struct.
func typeBuiltin(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) == 1 && len(kwargs) == 0 {
		if _, ok := args[0].(*types.ProviderInstance); ok {
			return starlark.String("struct"), nil
		}
	}
	return starlark.Call(thread, starlark.Universe[fn.Name()], args, kwargs)
}

// printBuiltin is print() of Starlark, except that a label is written as people
// write it, such as //a:b. Since Bazel 8, //a:a is written as //a.
func printBuiltin(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	args = slices.Clone(args)
	for i, arg := range args {
		if label, ok := arg.(*types.Label); ok {
			text := label.Display()
			if label.Pkg() != "" && path.Base(label.Pkg()) == label.Name() {
				text = strings.TrimSuffix(text, ":"+label.Name())
			}
			args[i] = starlark.String(text)
		}
	}
	return starlark.Call(thread, starlark.Universe[fn.Name()], args, kwargs)
}

// reprBuiltin is repr() of Starlark, except that a label gives Label("//a:b"), or
// Label("@@repo//a:b") if it is in another repository.
// A label inside a list or a dict still gives the text of str().
func reprBuiltin(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) == 1 && len(kwargs) == 0 {
		if label, ok := args[0].(*types.Label); ok {
			text := label.Display()
			if label.Repo() != "" {
				text = label.String()
			}
			return starlark.String("Label(" + strconv.Quote(text) + ")"), nil
		}
	}
	return starlark.Call(thread, starlark.Universe[fn.Name()], args, kwargs)
}
