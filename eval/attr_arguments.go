package eval

import (
	"fmt"
	"slices"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/types"
)

const (
	argMandatory  = "mandatory"
	argAllowEmpty = "allow_empty"
)

var (
	outputArguments = []string{"doc", argMandatory}
	commonArguments = slices.Concat(outputArguments, []string{"configurable", "default"})
	valueArguments  = slices.Concat(commonArguments, []string{"values"})
	listArguments   = slices.Concat(commonArguments, []string{argAllowEmpty})
	labelArguments  = slices.Concat(commonArguments, []string{
		"allow_files", "allow_rules", "aspects", "cfg", "flags", "for_dependency_resolution", "providers", "skip_validations",
	})
)

// attrArguments has the arguments of each function in Bazel 9.4. Some older
// releases do not have configurable, for_dependency_resolution, materializer
// and skip_validations.
//
// Reference: StarlarkAttrModuleApi.java
var attrArguments = map[types.AttrType][]string{
	types.AttrTypeBool:                 commonArguments,
	types.AttrTypeInt:                  valueArguments,
	types.AttrTypeString:               valueArguments,
	types.AttrTypeIntList:              listArguments,
	types.AttrTypeStringList:           listArguments,
	types.AttrTypeStringDict:           listArguments,
	types.AttrTypeStringListDict:       listArguments,
	types.AttrTypeLabel:                slices.Concat(labelArguments, []string{"allow_single_file", "executable", "materializer"}),
	types.AttrTypeLabelList:            slices.Concat(labelArguments, []string{argAllowEmpty, "materializer"}),
	types.AttrTypeLabelKeyedStringDict: slices.Concat(labelArguments, []string{argAllowEmpty}),
	types.AttrTypeOutput:               outputArguments,
	types.AttrTypeOutputList:           slices.Concat(outputArguments, []string{argAllowEmpty}),
}

// checkAttrArguments fails for an argument that the function does not have, and
// for a flag that is not True or False.
func checkAttrArguments(function string, attrType types.AttrType, kwargs []starlark.Tuple) error {
	for _, kv := range kwargs {
		name := string(kv[0].(starlark.String))
		if !slices.Contains(attrArguments[attrType], name) {
			return fmt.Errorf("%s: unexpected keyword argument %q", function, name)
		}
		if _, isBool := kv[1].(starlark.Bool); !isBool && (name == argMandatory || name == argAllowEmpty) {
			return fmt.Errorf("%s: parameter %q: expected bool, got %s", function, name, kv[1].Type())
		}
	}
	return nil
}
