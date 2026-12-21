package modulefile

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

const (
	directiveUseRepo    = "use_repo"
	directiveModule     = "module"
	directiveInclude    = "include"
	parameterName       = "name"
	parameterModuleName = "module_name"
)

type argumentKind uint8

const (
	stringArgument argumentKind = iota
	booleanArgument
	intArgument
	stringsArgument
	repoNameArgument
)

type directiveSpec struct {
	parameters map[string]argumentKind
	required   []string
	extra      bool
}

// The selecting directives correspond to ModuleFileGlobals in Bazel 9.4.0.
// Deprecated compatibility levels remain accepted. Git and archive overrides
// forward extra keyword attributes to their repository rule.
var selectingDirectives = map[string]directiveSpec{
	directiveModule: {
		parameters: map[string]argumentKind{
			parameterName: stringArgument, "version": stringArgument, "repo_name": stringArgument,
			"compatibility_level": intArgument, "bazel_compatibility": stringsArgument,
		},
	},
	"bazel_dep": {
		parameters: map[string]argumentKind{
			parameterName: stringArgument, "version": stringArgument, "repo_name": repoNameArgument,
			"max_compatibility_level": intArgument, "dev_dependency": booleanArgument,
		},
		required: []string{parameterName},
	},
	"single_version_override": {
		parameters: map[string]argumentKind{
			parameterModuleName: stringArgument, "version": stringArgument, "registry": stringArgument,
			"patches": stringsArgument, "patch_cmds": stringsArgument, "patch_strip": intArgument,
		},
		required: []string{parameterModuleName},
	},
	"multiple_version_override": {
		parameters: map[string]argumentKind{
			parameterModuleName: stringArgument, "versions": stringsArgument, "registry": stringArgument,
		},
		required: []string{parameterModuleName, "versions"},
	},
	"local_path_override": {
		parameters: map[string]argumentKind{parameterModuleName: stringArgument, "path": stringArgument},
		required:   []string{parameterModuleName, "path"},
	},
	"git_override": {
		parameters: map[string]argumentKind{parameterModuleName: stringArgument, "patches": stringsArgument},
		required:   []string{parameterModuleName}, extra: true,
	},
	"archive_override": {
		parameters: map[string]argumentKind{parameterModuleName: stringArgument, "patches": stringsArgument},
		required:   []string{parameterModuleName}, extra: true,
	},
}

var keywordIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (spec directiveSpec) validate(name string, args starlark.Tuple, keywords starlark.StringDict) error {
	if len(args) != 0 {
		return fmt.Errorf("%s accepts keyword arguments only", name)
	}
	for _, required := range spec.required {
		if _, ok := keywords[required]; !ok {
			return fmt.Errorf("%s requires %s", name, required)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(keywords)) {
		value := keywords[key]
		kind, ok := spec.parameters[key]
		if !ok {
			if spec.extra && key != parameterName {
				if !keywordIdentifier.MatchString(key) {
					return &UnsupportedError{Reason: "override keyword cannot be represented as a literal identifier"}
				}
				if _, err := syntax.ParseExpr("keyword", "f("+key+"=None)", 0); err != nil {
					return &UnsupportedError{Reason: "override keyword cannot be represented as a literal identifier"}
				}
				continue
			}
			return fmt.Errorf("%s got unexpected keyword %q", name, key)
		}
		if !kind.matches(value) {
			return fmt.Errorf("%s received invalid value for %q (%s)", name, key, value.Type())
		}
	}
	return nil
}

func (kind argumentKind) matches(value starlark.Value) bool {
	switch kind {
	case stringArgument:
		_, ok := starlark.AsString(value)
		return ok
	case booleanArgument:
		_, ok := value.(starlark.Bool)
		return ok
	case intArgument:
		_, err := starlark.AsInt32(value)
		return err == nil
	case stringsArgument:
		return stringSequence(value) != nil
	case repoNameArgument:
		_, ok := starlark.AsString(value)
		return ok || value == starlark.None
	}
	return false
}

func stringSequence(value starlark.Value) []string {
	var sequence starlark.Sequence
	switch value := value.(type) {
	case *starlark.List:
		sequence = value
	case starlark.Tuple:
		sequence = value
	default:
		return nil
	}
	values := make([]string, 0, sequence.Len())
	iter := sequence.Iterate()
	defer iter.Done()
	var item starlark.Value
	for iter.Next(&item) {
		text, ok := starlark.AsString(item)
		if !ok {
			return nil
		}
		values = append(values, text)
	}
	return values
}

func keywordString(values starlark.StringDict, name string) string {
	text, _ := starlark.AsString(values[name])
	return text
}

func requireStringKeyword(values starlark.StringDict, name string) error {
	if _, ok := starlark.AsString(values[name]); !ok {
		return fmt.Errorf("requires string keyword %q", name)
	}
	return nil
}

func boolKeyword(values starlark.StringDict, name string) (bool, error) {
	value, exists := values[name]
	if !exists {
		return false, nil
	}
	boolean, ok := value.(starlark.Bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return bool(boolean), nil
}

func knownKeywords(values starlark.StringDict, names ...string) error {
	for _, key := range slices.Sorted(maps.Keys(values)) {
		found := false
		for _, name := range names {
			if key == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unexpected keyword %q", key)
		}
	}
	return nil
}

func checkStringArgs(args starlark.Tuple) error {
	for _, value := range args {
		if _, ok := starlark.AsString(value); !ok {
			return fmt.Errorf("expected string argument, got %s", value.Type())
		}
	}
	return nil
}

func (s *moduleState) include(e *interpreter, call *syntax.CallExpr, args starlark.Tuple, keywords starlark.StringDict) error {
	if e.topLevelCall != call {
		return fmt.Errorf("include() must be a top-level statement")
	}
	if len(args) != 1 || len(keywords) > 1 || len(call.Args) == 0 {
		return fmt.Errorf("include requires a literal label and optional dev_dependency")
	}
	if err := knownKeywords(keywords, "dev_dependency"); err != nil {
		return err
	}
	label, ok := starlark.AsString(args[0])
	if !ok || !literalString(call.Args[0]) || !validIncludeLabel(label) {
		return fmt.Errorf("include requires a literal module-relative //...:*.MODULE.bazel label")
	}
	for _, arg := range call.Args[1:] {
		keyword, ok := unparenExpr(arg).(*syntax.BinaryExpr)
		if !ok || keyword.Op != syntax.EQ {
			return fmt.Errorf("include dev_dependency must be a boolean literal")
		}
		value, ok := unparenExpr(keyword.Y).(*syntax.Ident)
		if !ok || (value.Name != "True" && value.Name != "False") {
			return fmt.Errorf("include dev_dependency must be a boolean literal")
		}
	}
	dev, err := boolKeyword(keywords, "dev_dependency")
	if err != nil {
		return err
	}
	if dev && (s.options.RegistryModule || s.options.IgnoreDev) {
		return nil
	}
	if s.options.RegistryModule {
		return fmt.Errorf("include() is only permitted in a root or non-registry module")
	}
	if s.options.ReadInclude == nil {
		return fmt.Errorf("include(%q) requires an include reader", label)
	}
	if chargeErr := e.charge(1); chargeErr != nil {
		return chargeErr
	}
	// Keep file recursion independent of expression nesting, and charge
	// every include's bytes to the same interpreter before parsing.
	const maxIncludeDepth = 16
	if s.includeDepth >= maxIncludeDepth {
		return &LimitError{Resource: "include nesting", Limit: maxIncludeDepth}
	}
	const maxIncludes = 256
	if s.includeCount >= maxIncludes {
		return &LimitError{Resource: "include count", Limit: maxIncludes}
	}
	s.includeCount++
	filename, content, err := s.options.ReadInclude(label)
	if err != nil {
		return fmt.Errorf("include %q: %w", label, err)
	}
	if filename == "" || s.active[filename] {
		return fmt.Errorf("include cycle or invalid source name: %q", filename)
	}
	s.active[filename] = true
	s.includeDepth++
	defer func() {
		s.includeDepth--
		delete(s.active, filename)
	}()
	return e.runFile(filename, content, s.globals())
}

func unparenExpr(expr syntax.Expr) syntax.Expr {
	for {
		paren, ok := expr.(*syntax.ParenExpr)
		if !ok {
			return expr
		}
		expr = paren.X
	}
}

func literalString(expr syntax.Expr) bool {
	literal, ok := unparenExpr(expr).(*syntax.Literal)
	return ok && literal.Token == syntax.STRING
}

func validIncludeLabel(label string) bool {
	if !strings.HasPrefix(label, "//") {
		return false
	}
	pkg, target, ok := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	if !ok {
		parts := strings.Split(pkg, "/")
		target = parts[len(parts)-1]
	}
	if target == "" || !strings.HasSuffix(target, ".MODULE.bazel") || strings.HasPrefix(target, ".") {
		return false
	}
	if strings.Contains(target, ":") {
		return false
	}
	for _, path := range []string{pkg, target} {
		if path == "" {
			continue
		}
		for _, part := range strings.Split(path, "/") {
			if part == "" || strings.Trim(part, ".") == "" || strings.ContainsAny(part, "\\:") || strings.ContainsFunc(part, unicode.IsControl) {
				return false
			}
		}
	}
	return true
}
