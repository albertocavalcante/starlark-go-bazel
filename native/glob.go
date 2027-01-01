package native

import (
	"fmt"
	"strings"

	"go.starlark.net/starlark"
)

// glob implements native.glob(include, exclude, exclude_directories, allow_empty).
//
// Parameters:
//   - include: list of glob patterns to include (default: [])
//   - exclude: list of glob patterns to exclude (default: [])
//   - exclude_directories: if non-zero (default 1), exclude directories from results
//   - allow_empty: if False, fail when glob matches nothing (the default, as in Bazel 8)
//
// Returns a new, mutable, sorted list of every file in the current package
// that matches at least one pattern in include and does not match any pattern
// in exclude.
//
// Reference: bazel/src/main/java/com/google/devtools/build/lib/packages/StarlarkNativeModule.java#glob
// Reference: bazel/src/main/java/com/google/devtools/build/lib/starlarkbuildapi/StarlarkNativeModuleApi.java#glob
func glob(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	ctx := GetPackageContext(thread)
	if ctx == nil {
		return nil, fmt.Errorf("native.glob() can only be called during BUILD file evaluation")
	}

	var include, exclude starlark.Value
	var excludeDirs = starlark.MakeInt(1)         // default: exclude directories
	var allowEmpty starlark.Value = starlark.None // unbound in Bazel

	if err := starlark.UnpackArgs("glob", args, kwargs,
		"include?", &include,
		"exclude?", &exclude,
		"exclude_directories?", &excludeDirs,
		"allow_empty?", &allowEmpty,
	); err != nil {
		return nil, err
	}

	// Convert patterns to string slices
	includePatterns, err := listToStrings(include, "glob include")
	if err != nil {
		return nil, err
	}
	excludePatterns, err := listToStrings(exclude, "glob exclude")
	if err != nil {
		return nil, err
	}

	// Determine if we should include directories
	// exclude_directories=1 (default) means exclude directories (FILES only)
	// exclude_directories=0 means include directories (FILES_AND_DIRS)
	excludeDirsInt, ok := excludeDirs.Int64()
	if !ok {
		return nil, fmt.Errorf("exclude_directories must be an integer")
	}
	includeDirs := excludeDirsInt == 0

	// Bazel 8 changed the default to False.
	shouldAllowEmpty := false
	if allowEmpty != starlark.None {
		if b, ok := allowEmpty.(starlark.Bool); ok {
			shouldAllowEmpty = bool(b)
		} else {
			return nil, fmt.Errorf("expected boolean for argument `allow_empty`, got `%s`", allowEmpty.Type())
		}
	}

	matches, err := find(ctx, "glob", includePatterns, excludePatterns, shouldAllowEmpty, func(kind entryKind) bool {
		return kind == kindFile || kind == kindDirectory && includeDirs
	})
	if err != nil {
		return nil, err
	}

	// Convert to Starlark list
	values := make([]starlark.Value, len(matches))
	for i, m := range matches {
		// If the match starts with @, prefix with : to disambiguate from external repo
		// Reference: StarlarkNativeModule.java line 123-127
		if strings.HasPrefix(m, "@") {
			m = ":" + m
		}
		values[i] = starlark.String(m)
	}

	return starlark.NewList(values), nil
}

// subpackages implements native.subpackages(include, exclude, allow_empty).
//
// Parameters:
//   - include: list of glob patterns to include
//   - exclude: list of glob patterns to exclude (default: [])
//   - allow_empty: if False, fail when nothing matches (default: False)
//
// Returns a new mutable list of every direct subpackage of the current package.
//
// Reference: bazel/src/main/java/com/google/devtools/build/lib/packages/StarlarkNativeModule.java#subpackages
func subpackages(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	ctx := GetPackageContext(thread)
	if ctx == nil {
		return nil, fmt.Errorf("native.subpackages() can only be called during BUILD file evaluation")
	}

	var include, exclude starlark.Value
	var allowEmpty = false // default: False (unlike glob)

	if err := starlark.UnpackArgs("subpackages", args, kwargs,
		"include", &include,
		"exclude?", &exclude,
		"allow_empty?", &allowEmpty,
	); err != nil {
		return nil, err
	}

	includePatterns, err := listToStrings(include, "subpackages include")
	if err != nil {
		return nil, err
	}
	excludePatterns, err := listToStrings(exclude, "subpackages exclude")
	if err != nil {
		return nil, err
	}

	matches, err := find(ctx, "subpackages", includePatterns, excludePatterns, allowEmpty, func(kind entryKind) bool {
		return kind == kindSubpackage
	})
	if err != nil {
		return nil, err
	}

	values := make([]starlark.Value, len(matches))
	for i, m := range matches {
		values[i] = starlark.String(m)
	}

	return starlark.NewList(values), nil
}

// listToStrings converts a list or tuple of patterns. None and a missing value
// give no patterns.
func listToStrings(patterns starlark.Value, context string) ([]string, error) {
	if patterns == nil || patterns == starlark.None {
		return nil, nil
	}
	var sequence starlark.Indexable
	switch patterns := patterns.(type) {
	case *starlark.List:
		sequence = patterns
	case starlark.Tuple:
		sequence = patterns
	default:
		return nil, fmt.Errorf("%s: got %s, want a list of strings", context, patterns.Type())
	}
	result := make([]string, sequence.Len())
	for i := range result {
		s, ok := starlark.AsString(sequence.Index(i))
		if !ok {
			return nil, fmt.Errorf("%s: element %d is %s, want string", context, i, sequence.Index(i).Type())
		}
		result[i] = s
	}
	return result, nil
}
