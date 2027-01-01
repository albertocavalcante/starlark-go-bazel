package bzl

import (
	"fmt"
	"sync"
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/loader"
	"github.com/albertocavalcante/starlark-go-bazel/types"
)

const exportLib = `
def _impl(ctx):
    pass

cup_rule = rule(implementation = _impl, attrs = {"size": attr.string()})
cup_repo = repository_rule(implementation = _impl)
cup_aspect = aspect(implementation = _impl)
CupInfo = provider(fields = ["size"])

# An alias keeps the first name.
a_rule_alias = cup_rule
a_repo_alias = cup_repo
hidden = struct(repo = repository_rule(implementation = _impl))
label = Label("//:cup")
size_attr = attr.string()
ATTRS = {"size": size_attr}
tag = tag_class(attrs = {"size": attr.string()})
ext = module_extension(implementation = _impl, tag_classes = {"cup": tag})
`

func exportInterpreter() *Interpreter {
	files := loader.NewMemoryFileSystem()
	files.AddFile("/repo/lib.bzl", []byte(exportLib))
	return New(Options{WorkspaceRoot: "/repo", FileSystem: files})
}

func nameOf(t *testing.T, globals starlark.StringDict, global string) string {
	t.Helper()
	value, ok := globals[global].(interface{ Name() string })
	if !ok {
		t.Fatalf("%s is %v, which has no name", global, globals[global])
	}
	return value.Name()
}

func TestExportNamesUsesFirstAssignment(t *testing.T) {
	for range 20 { // The order of a Go map changes from run to run.
		res, err := New(Options{}).Eval("lib.bzl", []byte(exportLib))
		if err != nil {
			t.Fatal(err)
		}
		for global, want := range map[string]string{
			"cup_rule": "cup_rule", "a_rule_alias": "cup_rule",
			"cup_repo": "cup_repo", "a_repo_alias": "cup_repo",
			"cup_aspect": "cup_aspect", "CupInfo": "CupInfo", "ext": "ext",
		} {
			if got := nameOf(t, res.Globals, global); got != want {
				t.Fatalf("name of %s = %q, want %q", global, got, want)
			}
		}
	}
}

func TestLoadedValuesKeepTheirNames(t *testing.T) {
	res, err := exportInterpreter().Eval("defs.bzl", []byte(`
load("//:lib.bzl", "CupInfo", "cup_aspect", "cup_repo", "cup_rule")
my_rule = cup_rule
my_repo = cup_repo
my_aspect = cup_aspect
MyInfo = CupInfo
`))
	if err != nil {
		t.Fatal(err)
	}
	for global, want := range map[string]string{
		"my_rule": "cup_rule", "my_repo": "cup_repo", "my_aspect": "cup_aspect", "MyInfo": "CupInfo",
	} {
		if got := nameOf(t, res.Globals, global); got != want {
			t.Errorf("name of %s = %q, want %q", global, got, want)
		}
	}
}

func TestBuildFileCallsLoadedRule(t *testing.T) {
	_, err := exportInterpreter().Eval("BUILD.bazel", []byte(`
load("//:lib.bzl", "cup_rule")
cup_rule(name = "mug", size = "large")
`))
	if err != nil {
		t.Fatal(err)
	}
}

// One attr or tag_class object can have a different name in each place.
func TestSharedSchemasGetOneNamePerUse(t *testing.T) {
	res, err := exportInterpreter().Eval("defs.bzl", []byte(`
load("//:lib.bzl", "size_attr", "tag")
def _impl(ctx):
    pass
small = rule(implementation = _impl, attrs = {"first": size_attr})
large = rule(implementation = _impl, attrs = {"second": size_attr})
ext_a = module_extension(implementation = _impl, tag_classes = {"first": tag})
ext_b = module_extension(implementation = _impl, tag_classes = {"second": tag})
`))
	if err != nil {
		t.Fatal(err)
	}
	for global, want := range map[string]string{"small": "first", "large": "second"} {
		if got := res.Globals[global].(*types.RuleClass).Attrs()[want].Name; got != want {
			t.Errorf("attribute name in %s = %q, want %q", global, got, want)
		}
	}
	for global, want := range map[string]string{"ext_a": "first", "ext_b": "second"} {
		if got := res.Globals[global].(*types.ModuleExtensionClass).TagClasses()[want].Name(); got != want {
			t.Errorf("tag class name in %s = %q, want %q", global, got, want)
		}
	}
}

// Files that share a loaded file do not change its values. Run with -race.
func TestImportersDoNotRenameLoadedValues(t *testing.T) {
	interp := exportInterpreter()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			source := fmt.Sprintf(`
load("//:lib.bzl", "hidden", "cup_rule", "cup_aspect", "CupInfo", "label", "tag", "ext", "ATTRS")
repo_%d = hidden.repo
my_rule = rule(implementation = lambda ctx: None, attrs = ATTRS)
my_ext = module_extension(implementation = lambda ctx: None, tag_classes = {"mine": tag})
values = [cup_rule, cup_aspect, CupInfo, label, tag, ext]
`, i)
			res, err := interp.Eval(fmt.Sprintf("defs%d.bzl", i), []byte(source))
			if err != nil {
				t.Error(err)
				return
			}
			value := res.Globals[fmt.Sprintf("repo_%d", i)].(interface{ Name() string })
			if got := value.Name(); got != "" {
				t.Errorf("an importer named the value %q", got)
			}
		}()
	}
	wg.Wait()
}
