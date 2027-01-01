// Package eval provides the Starlark evaluation engine for Bazel files.
//
// This package implements evaluation of BUILD and .bzl files following Bazel's semantics.
// It provides separate evaluation paths for:
// - BUILD files: Creates targets and collects declared rules
// - .bzl files: Exports globals (functions, providers, etc.) for loading
package eval

import (
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	"github.com/albertocavalcante/starlark-go-bazel/builtins"
	"github.com/albertocavalcante/starlark-go-bazel/internal/starfile"
	"github.com/albertocavalcante/starlark-go-bazel/loader"
	"github.com/albertocavalcante/starlark-go-bazel/native"
	"github.com/albertocavalcante/starlark-go-bazel/types"
)

// Evaluator evaluates Starlark files (BUILD and .bzl).
type Evaluator struct {
	bzlLoader        loader.BzlLoader
	fileLoader       loader.Loader
	predeclaredBzl   starlark.StringDict
	predeclaredBuild starlark.StringDict
	printHandler     func(msg string)
	loadResolver     func(*starlark.Thread, string) (starlark.StringDict, error)
	cache            map[string]*CachedModule
}

// CachedModule holds a cached module evaluation result.
type CachedModule struct {
	Globals starlark.StringDict
	Err     error
}

// Options configures the Evaluator.
type Options struct {
	BzlLoader        loader.BzlLoader
	FileLoader       loader.Loader
	PredeclaredBzl   starlark.StringDict
	PredeclaredBuild starlark.StringDict
	PrintHandler     func(msg string)

	// LoadResolver, when non-nil, REPLACES the default thread.Load
	// handler for both .bzl and BUILD evaluation. Consumers wiring
	// analysis-mode loaders (stub.LoaderFor + a tryReal hook into a
	// local mirror) supply this. When nil, the existing BzlLoader /
	// FileLoader chain handles loads.
	//
	// The resolver must return values that already have their names, as
	// EvalBzl does. A rule from a plain starlark.ExecFile has no name, and
	// calling it in a BUILD file fails.
	LoadResolver func(*starlark.Thread, string) (starlark.StringDict, error)
}

// New creates a new Evaluator.
func New(opts Options) *Evaluator {
	predeclaredBuild := makeBuildPredeclared()
	for k, v := range opts.PredeclaredBuild {
		predeclaredBuild[k] = v
	}

	return &Evaluator{
		bzlLoader:        opts.BzlLoader,
		fileLoader:       opts.FileLoader,
		predeclaredBzl:   BzlPredeclared(opts.PredeclaredBzl),
		predeclaredBuild: predeclaredBuild,
		printHandler:     opts.PrintHandler,
		loadResolver:     opts.LoadResolver,
		cache:            make(map[string]*CachedModule),
	}
}

// BzlResult contains the result of evaluating a .bzl file.
type BzlResult struct {
	Globals starlark.StringDict
}

// BuildResult contains the result of evaluating a BUILD file.
type BuildResult struct {
	Targets map[string]*types.RuleInstance
	Globals starlark.StringDict
	Package string
}

// EvalBzl evaluates a .bzl file and returns its exports.
func (e *Evaluator) EvalBzl(path string, source []byte) (*BzlResult, error) {
	repo, pkg := locate(path)

	thread := &starlark.Thread{
		Name:  path,
		Print: e.makePrintHandler(),
	}

	switch {
	case e.loadResolver != nil:
		thread.Load = e.loadResolver
	case e.bzlLoader != nil:
		thread.Load = loader.MakeLoadFunc(e.bzlLoader)
		loader.SetBzlLoader(thread, e.bzlLoader)
	default:
		thread.Load = e.makeLoadFunc()
	}
	loader.SetCurrentRepo(thread, repo)
	loader.SetCurrentPackage(thread, pkg)

	globals, err := starfile.ExecSource(syntax.LegacyFileOptions(), thread, path, source, types.WithLabelsIn(e.predeclaredBzl, repo, pkg))
	if err != nil {
		return nil, fmt.Errorf("evaluating %s: %w", path, err)
	}

	return &BzlResult{Globals: globals}, nil
}

// EvalBzlFromAST evaluates a .bzl file from a pre-parsed *syntax.File.
// Identical to EvalBzl in every respect except it skips the parse step,
// which is the dominant cost for callers that already had to parse the
// source for other reasons (load-symbol scanning before constructing a
// LoadResolver, AST walks for indexing, etc.).
//
// The passed file is mutated during resolve (per
// starlark.FileProgram's contract). Callers must not pass the same
// file twice or share it across goroutines.
func (e *Evaluator) EvalBzlFromAST(path string, parsed *syntax.File) (*BzlResult, error) {
	if parsed == nil {
		return nil, fmt.Errorf("evaluating %s: nil syntax.File", path)
	}

	repo, pkg := locate(path)

	thread := &starlark.Thread{
		Name:  path,
		Print: e.makePrintHandler(),
	}

	switch {
	case e.loadResolver != nil:
		thread.Load = e.loadResolver
	case e.bzlLoader != nil:
		thread.Load = loader.MakeLoadFunc(e.bzlLoader)
		loader.SetBzlLoader(thread, e.bzlLoader)
	default:
		thread.Load = e.makeLoadFunc()
	}
	loader.SetCurrentRepo(thread, repo)
	loader.SetCurrentPackage(thread, pkg)

	globals, err := starfile.Exec(thread, parsed, types.WithLabelsIn(e.predeclaredBzl, repo, pkg))
	if err != nil {
		return nil, fmt.Errorf("evaluating %s: %w", path, err)
	}
	return &BzlResult{Globals: globals}, nil
}

// EvalBuild evaluates a BUILD file and returns its targets.
func (e *Evaluator) EvalBuild(path string, source []byte) (*BuildResult, error) {
	repo, pkg := locate(path)

	thread := &starlark.Thread{
		Name:  path,
		Print: e.makePrintHandler(),
	}

	switch {
	case e.loadResolver != nil:
		thread.Load = e.loadResolver
	case e.bzlLoader != nil:
		thread.Load = loader.MakeLoadFunc(e.bzlLoader)
		loader.SetBzlLoader(thread, e.bzlLoader)
	default:
		thread.Load = e.makeLoadFunc()
	}
	loader.SetCurrentRepo(thread, repo)
	loader.SetCurrentPackage(thread, pkg)

	buildPkg := NewPackage("", path)
	buildPkg.Name = pkg
	SetPackage(thread, buildPkg)
	thread.SetLocal(ThreadKeyTargets, buildPkg.Targets)
	packageContext := &native.PackageContext{RepoName: repo, PackagePath: pkg}
	if files, ok := e.bzlLoader.(interface {
		PackageReader(repo, pkg string) func(dir string) ([]fs.DirEntry, error)
	}); ok {
		packageContext.ReadDir = files.PackageReader(repo, pkg)
	}
	native.SetPackageContext(thread, packageContext)
	types.SetTargetRegistrar(thread, func(target *types.RuleInstance) error {
		if err := target.ResolveLabels(repo, pkg); err != nil {
			return err
		}
		if err := RegisterTarget(thread, target); err != nil {
			return err
		}
		packageContext.AddRule(target.Name(), existingAttrs(target, repo, pkg))
		return nil
	})

	globals, err := execBuild(thread, path, source, e.predeclaredBuild)
	if err != nil {
		return nil, fmt.Errorf("evaluating %s: %w", path, err)
	}

	return &BuildResult{
		Targets: buildPkg.Targets,
		Globals: globals,
		Package: pkg,
	}, nil
}

// EvalBzlFile loads and evaluates a .bzl file from the filesystem.
func (e *Evaluator) EvalBzlFile(path string) (*BzlResult, error) {
	if e.fileLoader == nil {
		return nil, fmt.Errorf("no file loader configured")
	}
	source, err := e.fileLoader.Load(path)
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w", path, err)
	}
	return e.EvalBzl(path, source)
}

// EvalBuildFile loads and evaluates a BUILD file from the filesystem.
func (e *Evaluator) EvalBuildFile(path string) (*BuildResult, error) {
	if e.fileLoader == nil {
		return nil, fmt.Errorf("no file loader configured")
	}
	source, err := e.fileLoader.Load(path)
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w", path, err)
	}
	return e.EvalBuild(path, source)
}

func (e *Evaluator) makePrintHandler() func(*starlark.Thread, string) {
	return func(_ *starlark.Thread, msg string) {
		if e.printHandler != nil {
			e.printHandler(msg)
		}
	}
}

func (e *Evaluator) makeLoadFunc() func(thread *starlark.Thread, module string) (starlark.StringDict, error) {
	return func(thread *starlark.Thread, module string) (starlark.StringDict, error) {
		key := module
		repo, pkg := locate(module)
		if strings.HasPrefix(module, ":") || strings.HasPrefix(module, "//") {
			// These depend on the file that loads them: ":defs.bzl" is another
			// file in each package.
			if file, err := types.ParseLabelRelative(module, loader.GetCurrentRepo(thread), loader.GetCurrentPackage(thread)); err == nil {
				key, repo, pkg = file.String(), file.Repo(), file.Pkg()
			}
		}
		if cached, ok := e.cache[key]; ok {
			return cached.Globals, cached.Err
		}

		if e.fileLoader == nil {
			return nil, fmt.Errorf("no loader configured for module %q", module)
		}

		source, err := e.fileLoader.Load(module)
		if err != nil {
			// Not cached: another spelling of the same label may load.
			return nil, err
		}

		newThread := &starlark.Thread{
			Name:  module,
			Load:  e.makeLoadFunc(),
			Print: thread.Print,
		}
		loader.SetCurrentRepo(newThread, repo)
		loader.SetCurrentPackage(newThread, pkg)

		globals, err := starfile.ExecSource(syntax.LegacyFileOptions(), newThread, module, source, types.WithLabelsIn(e.predeclaredBzl, repo, pkg))
		e.cache[key] = &CachedModule{Globals: globals, Err: err}

		return globals, err
	}
}

// locate returns the repository and the package of a file. Its path is a
// file path or a label with a colon.
func locate(path string) (repo, pkg string) {
	if strings.Contains(path, ":") {
		if label, err := types.ParseLabel(path); err == nil {
			return label.Repo(), label.Pkg()
		}
	}
	pkg = strings.TrimPrefix(filepath.Dir(path), "/")
	if pkg == "." {
		pkg = ""
	}
	return "", pkg
}

// BzlPredeclared returns the names this package defines in every .bzl file, with
// overrides merged on top. Give the same names to a loader, because a file sees
// them whether it is evaluated directly or through load().
func BzlPredeclared(overrides starlark.StringDict) starlark.StringDict {
	predeclared := makeBzlPredeclared()
	maps.Copy(predeclared, overrides)
	return predeclared
}

func makeBzlPredeclared() starlark.StringDict {
	return starlark.StringDict{
		"Label":            types.DefaultLabel(),
		"provider":         starlark.NewBuiltin("provider", builtins.Provider),
		"struct":           starlark.NewBuiltin("struct", starlarkstruct.Make),
		"depset":           starlark.NewBuiltin("depset", types.DepsetBuiltin),
		"rule":             starlark.NewBuiltin("rule", types.RuleBuiltin),
		"aspect":           starlark.NewBuiltin("aspect", builtins.Aspect),
		"repository_rule":  starlark.NewBuiltin("repository_rule", builtins.RepositoryRule),
		"module_extension": starlark.NewBuiltin("module_extension", builtins.ModuleExtension),
		"tag_class":        starlark.NewBuiltin("tag_class", builtins.TagClass),
		"attr":             newAttrModule(),
		"native":           newNativeModule(),
		"json":             json.Module,
		"select":           starlark.NewBuiltin("select", builtins.Select),
		"type":             starlark.NewBuiltin("type", typeBuiltin),
		"print":            starlark.NewBuiltin("print", printBuiltin),
		"repr":             starlark.NewBuiltin("repr", reprBuiltin),
		"True":             starlark.True,
		"False":            starlark.False,
		"None":             starlark.None,
	}
}

func makeBuildPredeclared() starlark.StringDict {
	predeclared := starlark.StringDict{
		"struct":        starlark.NewBuiltin("struct", starlarkstruct.Make),
		"depset":        starlark.NewBuiltin("depset", types.DepsetBuiltin),
		"package":       starlark.NewBuiltin("package", PackageBuiltin),
		"licenses":      starlark.NewBuiltin("licenses", LicensesBuiltin),
		"exports_files": starlark.NewBuiltin("exports_files", ExportsFilesBuiltin),
		"json":          json.Module,
		"select":        starlark.NewBuiltin("select", builtins.Select),
		"type":          starlark.NewBuiltin("type", typeBuiltin),
		"print":         starlark.NewBuiltin("print", printBuiltin),
		"repr":          starlark.NewBuiltin("repr", reprBuiltin),
		"True":          starlark.True,
		"False":         starlark.False,
		"None":          starlark.None,
	}
	maps.Copy(predeclared, packageFunctions())
	return predeclared
}

type attrModule struct{ resolve types.LabelResolver }

var (
	_ starlark.HasAttrs = (*attrModule)(nil)
	_ types.LabelUser   = (*attrModule)(nil)
)

func newAttrModule() *attrModule {
	return &attrModule{resolve: types.LabelsIn("", "")}
}

// WithLabels implements types.LabelUser, for the default of a label.
func (m *attrModule) WithLabels(resolve types.LabelResolver) starlark.Value {
	return &attrModule{resolve: resolve}
}

func (m *attrModule) String() string        { return "<module attr>" }
func (m *attrModule) Type() string          { return kindModule }
func (m *attrModule) Freeze()               {}
func (m *attrModule) Truth() starlark.Bool  { return true }
func (m *attrModule) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: module") }

func (m *attrModule) Attr(name string) (starlark.Value, error) {
	switch name {
	case "string":
		return starlark.NewBuiltin("attr.string", m.attrFactory(types.AttrTypeString)), nil
	case "string_list":
		return starlark.NewBuiltin("attr.string_list", m.attrFactory(types.AttrTypeStringList)), nil
	case "string_dict":
		return starlark.NewBuiltin("attr.string_dict", m.attrFactory(types.AttrTypeStringDict)), nil
	case "string_list_dict":
		return starlark.NewBuiltin("attr.string_list_dict", m.attrFactory(types.AttrTypeStringListDict)), nil
	case "int":
		return starlark.NewBuiltin("attr.int", m.attrFactory(types.AttrTypeInt)), nil
	case "int_list":
		return starlark.NewBuiltin("attr.int_list", m.attrFactory(types.AttrTypeIntList)), nil
	case "bool":
		return starlark.NewBuiltin("attr.bool", m.attrFactory(types.AttrTypeBool)), nil
	case "label":
		return starlark.NewBuiltin("attr.label", m.attrFactory(types.AttrTypeLabel)), nil
	case "label_list":
		return starlark.NewBuiltin("attr.label_list", m.attrFactory(types.AttrTypeLabelList)), nil
	case "label_keyed_string_dict":
		return starlark.NewBuiltin("attr.label_keyed_string_dict", m.attrFactory(types.AttrTypeLabelKeyedStringDict)), nil
	case "output":
		return starlark.NewBuiltin("attr.output", m.attrFactory(types.AttrTypeOutput)), nil
	case "output_list":
		return starlark.NewBuiltin("attr.output_list", m.attrFactory(types.AttrTypeOutputList)), nil
	default:
		return nil, starlark.NoSuchAttrError(fmt.Sprintf("attr has no attribute %q", name))
	}
}

func (m *attrModule) AttrNames() []string {
	return []string{
		"bool", "int", "int_list", "label", "label_keyed_string_dict", "label_list",
		"output", "output_list", "string", "string_dict", "string_list", "string_list_dict",
	}
}

func (m *attrModule) attrFactory(attrType types.AttrType) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if len(args) > 0 {
			return nil, fmt.Errorf("%s: unexpected positional arguments", b.Name())
		}
		if err := checkAttrArguments(b.Name(), attrType, kwargs); err != nil {
			return nil, err
		}

		desc := &types.AttrDescriptor{
			Type:       attrType,
			AllowEmpty: true,
		}

		for _, kv := range kwargs {
			key := string(kv[0].(starlark.String))
			val := kv[1]

			switch key {
			case argMandatory:
				if b, ok := val.(starlark.Bool); ok {
					desc.Mandatory = bool(b)
				}
			case "default":
				// A function computes the default later.
				if _, isFunction := val.(starlark.Callable); val != starlark.None && !isFunction {
					converted, err := attrType.Convert(val)
					if _, isNumber := val.(starlark.Int); isNumber && attrType == types.AttrTypeBool {
						// Only the value of a target can be 0 or 1.
						err = fmt.Errorf("expected bool, got int")
					}
					if err == nil {
						converted, err = attrType.ResolveLabels(converted, m.resolve)
					}
					if err != nil {
						return nil, fmt.Errorf("%s: parameter 'default': %w", b.Name(), err)
					}
					val = converted
				}
				desc.Default = val
			case "doc":
				if s, ok := val.(starlark.String); ok {
					desc.Doc = string(s)
				}
			case argAllowEmpty:
				if b, ok := val.(starlark.Bool); ok {
					desc.AllowEmpty = bool(b)
				}
			case "values":
				list, ok := val.(starlark.Iterable)
				if !ok {
					return nil, fmt.Errorf("%s: parameter %q: expected list, got %s", b.Name(), key, val.Type())
				}
				desc.Values = slices.Collect(starlark.Elements(list))
			case "allow_files", "allow_single_file", "executable", "providers":
				// Handle these options
			}
		}

		return &attrDescriptorValue{desc: desc}, nil
	}
}

type attrDescriptorValue struct {
	desc *types.AttrDescriptor
}

var _ starlark.Value = (*attrDescriptorValue)(nil)

func (a *attrDescriptorValue) String() string       { return fmt.Sprintf("<attr.%s>", a.desc.Type) }
func (a *attrDescriptorValue) Type() string         { return "Attribute" }
func (a *attrDescriptorValue) Freeze()              {}
func (a *attrDescriptorValue) Truth() starlark.Bool { return true }
func (a *attrDescriptorValue) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: Attribute")
}
func (a *attrDescriptorValue) Descriptor() *types.AttrDescriptor { return a.desc }
