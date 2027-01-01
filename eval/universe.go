package eval

import (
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
