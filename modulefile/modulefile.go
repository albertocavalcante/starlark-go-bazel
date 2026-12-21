// Package modulefile evaluates the expression-only subset of Bazel MODULE.bazel
// files with explicit resource limits. Module directives are recorded, never
// executed: source acquisition, repository rules and module extensions are
// outside the package.
package modulefile

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Position identifies a directive's original call in a module file.
type Position struct {
	File         string
	Line, Column int
}

// Argument is a snapshot of an evaluated argument. Literal is its Starlark
// representation, or a symbolic identifier for a module extension handle.
type Argument struct {
	Name    string
	Literal string
}

// Call records one invocation, in evaluation order. Receiver identifies the
// extension or repository-rule handle for a tag or repository-rule invocation.
type Call struct {
	Function  string
	Receiver  string
	Position  Position
	Arguments []Argument
	Ignored   bool
}

// Result contains the evaluated declarations. It does not contain mutable
// interpreter values or any callable Starlark code.
type Result struct {
	Calls []Call
}

// Options controls declaration semantics and resource limits. ReadInclude is
// the only file-reading capability. It receives a validated module-relative
// label and returns the original source name and bytes; callers are responsible
// for confining reads to their module directory.
type Options struct {
	BazelVersion   string
	RegistryModule bool
	IgnoreDev      bool
	ReadInclude    func(label string) (filename string, content []byte, err error)
	Limits         Limits
}

// Evaluate evaluates one module and enabled includes. It returns no partial
// result on error. The default version is Bazel 9.4.0.
func Evaluate(ctx context.Context, filename string, content []byte, options Options) (*Result, error) {
	release, err := parseRelease(options.BazelVersion)
	if err != nil {
		return nil, err
	}
	state := moduleState{
		options:   options,
		release:   release,
		repos:     make(map[string]bool),
		overrides: make(map[string]bool),
		active:    map[string]bool{filename: true},
	}
	engine := newInterpreter(ctx, options.Limits, state.dispatch)
	engine.allowKwargs = release.atLeast(8, 5)
	engine.allowIncludeDev = release.atLeast(9, 3)
	if err := engine.runFile(filename, content, state.globals()); err != nil {
		return nil, err
	}
	if options.RegistryModule && !state.moduleSeen {
		return nil, fmt.Errorf("%s: registry module must declare module()", filename)
	}
	return &Result{Calls: state.calls}, nil
}

// EvaluateModule adapts Evaluate to a dependency-resolver callback. It emits
// only literal module-selection directives after successful evaluation, using
// each original call's source position. Repository and extension side effects
// are never executed. The resolver decides which dev dependencies and
// overrides participate in discovery.
func EvaluateModule(ctx context.Context, filename string, content []byte, bazelVersion string, registryModule, ignoreDev bool,
	readInclude func(label string) (string, []byte, error),
	emit func(filename string, line, column int, literalDirective string) error,
) error {
	ctx = contextOrBackground(ctx)
	if emit == nil {
		return fmt.Errorf("module evaluator: nil directive emitter")
	}
	result, err := Evaluate(ctx, filename, content, Options{
		BazelVersion: bazelVersion, RegistryModule: registryModule, IgnoreDev: ignoreDev, ReadInclude: readInclude,
	})
	if err != nil {
		return err
	}
	for _, call := range result.Calls {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, ok := selectingDirectives[call.Function]; !ok || call.Receiver != "" {
			continue
		}
		if err := emit(call.Position.File, call.Position.Line, call.Position.Column, call.literal()); err != nil {
			return err
		}
	}
	return nil
}

// The invocation validates keyword names before recording selectors.
func (c Call) literal() string {
	var out strings.Builder
	out.WriteString(c.Function)
	out.WriteByte('(')
	for i, arg := range c.Arguments {
		if i > 0 {
			out.WriteString(", ")
		}
		if arg.Name != "" {
			out.WriteString(arg.Name)
			out.WriteString(" = ")
		}
		out.WriteString(arg.Literal)
	}
	out.WriteByte(')')
	return out.String()
}

type bazelRelease struct {
	major, minor int
}

func parseRelease(raw string) (bazelRelease, error) {
	if raw == "" {
		return bazelRelease{major: 9, minor: 4}, nil
	}
	base, _, _ := strings.Cut(raw, "-")
	base, _, _ = strings.Cut(base, "+")
	parts := strings.Split(base, ".")
	if len(parts) != 3 {
		return bazelRelease{}, fmt.Errorf("unsupported Bazel version %q", raw)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 7 || major > 9 {
		return bazelRelease{}, fmt.Errorf("unsupported Bazel version %q; evaluator targets Bazel 7–9", raw)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return bazelRelease{}, fmt.Errorf("unsupported Bazel version %q", raw)
	}
	if patch, err := strconv.Atoi(parts[2]); err != nil || patch < 0 {
		return bazelRelease{}, fmt.Errorf("unsupported Bazel version %q", raw)
	}
	return bazelRelease{major: major, minor: minor}, nil
}

func (v bazelRelease) atLeast(major, minor int) bool {
	return v.major > major || v.major == major && v.minor >= minor
}

type moduleState struct {
	options       Options
	release       bazelRelease
	calls         []Call
	moduleSeen    bool
	nonModuleSeen bool
	repos         map[string]bool
	overrides     map[string]bool
	active        map[string]bool
	includeDepth  int
	includeCount  int
	handles       int
}

func (s *moduleState) globals() starlark.StringDict {
	out := make(starlark.StringDict)
	for _, name := range []string{
		directiveModule, "bazel_dep", "single_version_override", "multiple_version_override",
		"archive_override", "git_override", "local_path_override",
		"register_toolchains", "register_execution_platforms",
		"use_extension", directiveUseRepo, "use_repo_rule", directiveInclude, "inject_repo", "override_repo", "flag_alias",
	} {
		if s.available(name) {
			out[name] = &directiveHandle{name: name}
		}
	}
	return out
}

func (s *moduleState) available(name string) bool {
	switch name {
	case directiveInclude:
		return s.release.atLeast(7, 2)
	case "inject_repo", "override_repo":
		return s.release.atLeast(7, 4)
	case "flag_alias":
		return s.release.atLeast(8, 5)
	default:
		return true
	}
}

// directiveHandle and proxy are internal immutable values. Neither is a
// general-purpose host Callable; the interpreter dispatches them explicitly.
type directiveHandle struct {
	name     string
	receiver *proxy
}

func (h *directiveHandle) String() string      { return "<" + h.name + ">" }
func (*directiveHandle) Type() string          { return "module_directive" }
func (*directiveHandle) Freeze()               {}
func (*directiveHandle) Truth() starlark.Bool  { return starlark.True }
func (*directiveHandle) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable module directive") }
func (*directiveHandle) modulefileOpaque()     {}

type proxy struct {
	id      string
	rule    bool
	ignored bool
}

func (p *proxy) String() string      { return p.id }
func (*proxy) Type() string          { return "module_proxy" }
func (*proxy) Freeze()               {}
func (*proxy) Truth() starlark.Bool  { return starlark.True }
func (*proxy) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable module proxy") }
func (*proxy) modulefileOpaque()     {}
func (p *proxy) Attr(name string) (starlark.Value, error) {
	if p.rule {
		return nil, fmt.Errorf("repository rule proxy has no attributes")
	}
	return &directiveHandle{name: name, receiver: p}, nil
}
func (*proxy) AttrNames() []string { return nil }

func (s *moduleState) dispatch(e *interpreter, syntaxCall *syntax.CallExpr, fn starlark.Value, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, bool, error) {
	var handle *directiveHandle
	switch value := fn.(type) {
	case *directiveHandle:
		handle = value
	case *proxy:
		if !value.rule {
			return nil, true, fmt.Errorf("module extension proxy cannot be called directly")
		}
		handle = &directiveHandle{name: "repo_rule", receiver: value}
	default:
		return nil, false, nil
	}
	value, err := s.invoke(e, syntaxCall, handle, args, kwargs)
	return value, true, err
}

func (s *moduleState) invoke(e *interpreter, syntaxCall *syntax.CallExpr, handle *directiveHandle, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	pos, _ := syntaxCall.Span()
	call := Call{Function: handle.name, Position: Position{pos.Filename(), int(pos.Line), int(pos.Col)}}
	keywords := make(starlark.StringDict, len(kwargs))
	for _, pair := range kwargs {
		name, ok := starlark.AsString(pair[0])
		if !ok {
			return nil, fmt.Errorf("directive keyword is not a string")
		}
		if _, exists := keywords[name]; exists {
			return nil, fmt.Errorf("duplicate keyword %q", name)
		}
		keywords[name] = pair[1]
	}
	if handle.receiver != nil {
		call.Receiver = handle.receiver.id
		call.Ignored = handle.receiver.ignored
		if len(args) != 0 {
			return nil, fmt.Errorf("%s accepts keyword arguments only", handle.name)
		}
		if handle.receiver.rule {
			if err := requireStringKeyword(keywords, parameterName); err != nil {
				return nil, err
			}
			dev, err := boolKeyword(keywords, "dev_dependency")
			if err != nil {
				return nil, err
			}
			call.Ignored = call.Ignored || dev && s.options.IgnoreDev
			if !call.Ignored {
				if err := s.reserveRepo(keywordString(keywords, parameterName)); err != nil {
					return nil, err
				}
			}
		}
		return starlark.None, s.record(e, call, args, kwargs)
	}
	if handle.name == directiveModule {
		if s.moduleSeen || s.nonModuleSeen {
			return nil, fmt.Errorf("module() must be first and called at most once")
		}
		s.moduleSeen = true
	} else {
		s.nonModuleSeen = true
	}

	if spec, ok := selectingDirectives[handle.name]; ok {
		if err := spec.validate(handle.name, args, keywords); err != nil {
			return nil, err
		}
		if err := s.validateSelectingCall(handle.name, keywords); err != nil {
			return nil, err
		}
		dev, err := boolKeyword(keywords, "dev_dependency")
		if err != nil {
			return nil, err
		}
		call.Ignored = dev && s.options.IgnoreDev || s.options.RegistryModule && strings.HasSuffix(handle.name, "_override")
		return starlark.None, s.record(e, call, args, kwargs)
	}
	switch handle.name {
	case directiveInclude:
		return starlark.None, s.include(e, syntaxCall, args, keywords)
	case "use_extension", "use_repo_rule":
		return s.createProxy(e, call, args, kwargs, keywords)
	case directiveUseRepo, "inject_repo", "override_repo":
		if err := s.recordRepoUsage(&call, args, keywords); err != nil {
			return nil, err
		}
	case "register_toolchains", "register_execution_platforms":
		if err := checkStringArgs(args); err != nil {
			return nil, err
		}
		if err := knownKeywords(keywords, "dev_dependency"); err != nil {
			return nil, err
		}
		dev, err := boolKeyword(keywords, "dev_dependency")
		if err != nil {
			return nil, err
		}
		call.Ignored = dev && s.options.IgnoreDev
	case "flag_alias":
		if len(args) != 0 {
			return nil, fmt.Errorf("flag_alias accepts keyword arguments only")
		}
		if err := knownKeywords(keywords, parameterName, "starlark_flag"); err != nil {
			return nil, err
		}
		for _, name := range []string{parameterName, "starlark_flag"} {
			if err := requireStringKeyword(keywords, name); err != nil {
				return nil, err
			}
		}
	default:
		return nil, fmt.Errorf("unsupported directive %s", handle.name)
	}
	return starlark.None, s.record(e, call, args, kwargs)
}

func (s *moduleState) createProxy(e *interpreter, call Call, args starlark.Tuple, kwargs []starlark.Tuple, keywords starlark.StringDict) (starlark.Value, error) {
	rule := call.Function == "use_repo_rule"
	if len(args) != 2 {
		return nil, fmt.Errorf("%s requires two positional string arguments", call.Function)
	}
	if err := checkStringArgs(args); err != nil {
		return nil, err
	}
	if rule {
		if err := knownKeywords(keywords); err != nil {
			return nil, err
		}
	} else if err := knownKeywords(keywords, "dev_dependency", "isolate"); err != nil {
		return nil, err
	}
	dev, err := boolKeyword(keywords, "dev_dependency")
	if err != nil {
		return nil, err
	}
	if _, err := boolKeyword(keywords, "isolate"); err != nil {
		return nil, err
	}
	s.handles++
	p := &proxy{id: fmt.Sprintf("<proxy:%d>", s.handles), rule: rule, ignored: dev && s.options.IgnoreDev}
	call.Receiver, call.Ignored = p.id, p.ignored
	if err := s.record(e, call, args, kwargs); err != nil {
		return nil, err
	}
	return p, nil
}

func (s *moduleState) recordRepoUsage(call *Call, args starlark.Tuple, keywords starlark.StringDict) error {
	if len(args) == 0 {
		return fmt.Errorf("%s requires an extension proxy", call.Function)
	}
	p, ok := args[0].(*proxy)
	if !ok || p.rule {
		return fmt.Errorf("%s requires a module extension proxy", call.Function)
	}
	call.Receiver = p.id
	call.Ignored = p.ignored || (call.Function != directiveUseRepo && (s.options.RegistryModule || s.options.IgnoreDev))
	if err := checkStringArgs(args[1:]); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(keywords)) {
		if _, ok := starlark.AsString(keywords[key]); !ok {
			return fmt.Errorf("%s repository aliases must be strings", call.Function)
		}
	}
	if call.Function == directiveUseRepo && !call.Ignored {
		for _, arg := range args[1:] {
			if err := s.reserveRepo(string(arg.(starlark.String))); err != nil {
				return err
			}
		}
		for _, name := range slices.Sorted(maps.Keys(keywords)) {
			if err := s.reserveRepo(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Snapshot arguments at the directive call, before any later mutation.
func (s *moduleState) record(e *interpreter, call Call, args starlark.Tuple, kwargs []starlark.Tuple) error {
	if err := e.checkItems(len(s.calls) + 1); err != nil {
		return err
	}
	if err := e.chargeMemory(128 + 64*(len(args)+len(kwargs))); err != nil {
		return err
	}
	for i, value := range args {
		if p, ok := value.(*proxy); ok && i == 0 && (call.Function == directiveUseRepo || call.Function == "inject_repo" || call.Function == "override_repo") {
			call.Arguments = append(call.Arguments, Argument{Literal: p.id})
			continue
		}
		literal, err := snapshotLiteral(e, value)
		if err != nil {
			return err
		}
		call.Arguments = append(call.Arguments, Argument{Literal: literal})
	}
	for _, pair := range kwargs {
		literal, err := snapshotLiteral(e, pair[1])
		if err != nil {
			return err
		}
		name, _ := starlark.AsString(pair[0])
		if err := e.charge(len(name) + 1); err != nil {
			return err
		}
		call.Arguments = append(call.Arguments, Argument{Name: name, Literal: literal})
	}
	if err := e.charge(1); err != nil {
		return err
	}
	s.calls = append(s.calls, call)
	return nil
}

func snapshotLiteral(e *interpreter, value starlark.Value) (string, error) {
	// Check the expanded structure and reserve for escaped output before
	// invoking Starlark's representation code.
	if err := e.chargeValue(value); err != nil {
		return "", err
	}
	size, err := e.renderedSize(value)
	if err != nil {
		return "", err
	}
	if err := e.reserveString(size); err != nil {
		return "", err
	}
	return value.String(), nil
}

var moduleNamePattern = regexp.MustCompile(`^[a-z]([a-z0-9._-]*[a-z0-9])?$`)
var repoNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
var moduleVersionPattern = regexp.MustCompile(`^[a-zA-Z0-9]+(\.[a-zA-Z0-9]+)*(-[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]+)*)?(\+[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]+)*)?$`)
var compatibilityPattern = regexp.MustCompile(`^(>=|<=|>|<|-)\d+\.\d+\.\d+$`)

func (s *moduleState) reserveRepo(name string) error {
	if name == "" {
		return nil
	}
	if !repoNamePattern.MatchString(name) || (!s.release.atLeast(8, 3) && name[0] >= '0' && name[0] <= '9') {
		return fmt.Errorf("invalid apparent repository name %q", name)
	}
	if s.repos[name] {
		return fmt.Errorf("repository name %q was already declared", name)
	}
	s.repos[name] = true
	return nil
}

func (s *moduleState) validateSelectingCall(name string, keywords starlark.StringDict) error {
	moduleName := keywordString(keywords, parameterName)
	if strings.HasSuffix(name, "_override") {
		moduleName = keywordString(keywords, parameterModuleName)
	}
	if (name != directiveModule || s.options.RegistryModule || moduleName != "") && !moduleNamePattern.MatchString(moduleName) {
		return fmt.Errorf("invalid module name %q", moduleName)
	}
	if version := keywordString(keywords, "version"); version != "" && !moduleVersionPattern.MatchString(version) {
		return fmt.Errorf("invalid module version %q", version)
	}
	if values, ok := keywords["versions"]; ok {
		for _, value := range stringSequence(values) {
			if value == "" || !moduleVersionPattern.MatchString(value) {
				return fmt.Errorf("invalid override version %q", value)
			}
		}
	}
	if values, ok := keywords["bazel_compatibility"]; ok {
		for _, value := range stringSequence(values) {
			if !compatibilityPattern.MatchString(value) {
				return fmt.Errorf("invalid bazel_compatibility constraint %q", value)
			}
		}
	}
	switch name {
	case directiveModule, "bazel_dep":
		if name == "bazel_dep" && s.options.IgnoreDev && keywords["dev_dependency"] == starlark.True {
			return nil
		}
		if keywords["repo_name"] == starlark.None {
			if s.release.major == 7 && s.release.minor < 6 || s.release.major == 8 && s.release.minor < 2 {
				return fmt.Errorf("repo_name = None requires nodep support in Bazel 7.6 or 8.2 and later")
			}
			return nil
		}
		repoName := keywordString(keywords, "repo_name")
		if repoName == "" {
			repoName = moduleName
		}
		return s.reserveRepo(repoName)
	default:
		if s.options.RegistryModule {
			return nil
		}
		if s.overrides[moduleName] {
			return fmt.Errorf("duplicate override for module %q", moduleName)
		}
		s.overrides[moduleName] = true
	}
	return nil
}
