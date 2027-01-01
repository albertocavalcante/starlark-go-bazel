package eval_test

import (
	"fmt"
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/eval"
	"github.com/albertocavalcante/starlark-go-bazel/loader"
	"github.com/albertocavalcante/starlark-go-bazel/types"
)

type mapLoader map[string]string

func (m mapLoader) Load(path string) ([]byte, error) {
	source, ok := m[path]
	if !ok {
		return nil, fmt.Errorf("no file %q", path)
	}
	return []byte(source), nil
}

// A relative label belongs to the file that contains the call, with each of the
// ways to load a file.
func TestRelativeLabelsBelongToTheirFile(t *testing.T) {
	const cups = `def cup(name): return Label(name)`
	main := []byte(`load("@cups//glass:defs.bzl", "cup")
text = "%s %s" % (cup(":mug"), Label(":plate"))`)

	files := loader.NewMemoryFileSystem()
	files.AddFile("/cups/glass/defs.bzl", []byte(cups))
	for name, opts := range map[string]eval.Options{
		"FileLoader": {FileLoader: mapLoader{"@cups//glass:defs.bzl": cups}},
		"BzlLoader": {BzlLoader: loader.NewBzlFileLoader(files, "/main",
			loader.WithPredeclared(eval.BzlPredeclared(nil)),
			loader.WithRepoMapping(map[string]string{"cups": "/cups"}))},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := eval.New(opts).EvalBzl("table/defs.bzl", main)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := starlark.AsString(result.Globals["text"])
			if want := "@@cups//glass:mug @@//table:plate"; got != want {
				t.Errorf("labels = %q, want %q", got, want)
			}
		})
	}
}

// A file keeps its package and repository when another file loads it with a
// relative label, and the same relative label is another file in each package.
func TestLabelsInNestedLoads(t *testing.T) {
	files := mapLoader{
		"@cups//glass:defs.bzl": `load(":more.bzl", "label")
deep = label`,
		":more.bzl": `label = Label(":mug")`,
		"a/defs.bzl": `load(":more.bzl", "label")
a = label`,
		"b/defs.bzl": `load(":more.bzl", "label")
b = label`,
	}
	result, err := eval.New(eval.Options{FileLoader: files}).EvalBzl("table/defs.bzl", []byte(`
load("@cups//glass:defs.bzl", "deep")
load("a/defs.bzl", "a")
load("b/defs.bzl", "b")
labels = [deep, a, b]
`))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"@cups//glass:mug", "//a:mug", "//b:mug"} {
		label, err := types.ParseLabel(want)
		if err != nil {
			t.Fatal(err)
		}
		got := result.Globals["labels"].(*starlark.List).Index(i)
		if equal, err := starlark.Equal(got, label); err != nil || !equal {
			t.Errorf("label %d = %v, want %s", i, got, want)
		}
	}
}

// A plain path is one file, wherever it is loaded from. Otherwise its providers
// would differ.
func TestPlainPathIsLoadedOnce(t *testing.T) {
	files := mapLoader{
		"lib.bzl":    `Cup = provider()`,
		"a/defs.bzl": "load(\"lib.bzl\", \"Cup\")\na = Cup",
		"b/defs.bzl": "load(\"lib.bzl\", \"Cup\")\nb = Cup",
	}
	result, err := eval.New(eval.Options{FileLoader: files}).EvalBzl("defs.bzl", []byte(`
load("a/defs.bzl", "a")
load("b/defs.bzl", "b")
same = a == b
`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Globals["same"] != starlark.True {
		t.Error("the provider of one file differs between two files that load it")
	}
}

// A FileLoader may know a file by one spelling of its label only.
func TestFailedLoadDoesNotHideAnotherSpelling(t *testing.T) {
	evaluator := eval.New(eval.Options{FileLoader: mapLoader{"//a:x.bzl": `x = 1`}})
	if _, err := evaluator.EvalBzl("a/defs.bzl", []byte(`load(":x.bzl", "x")`)); err == nil {
		t.Fatal("the loader has no :x.bzl, but load() works")
	}
	if _, err := evaluator.EvalBzl("a/defs.bzl", []byte(`load("//a:x.bzl", "x")`)); err != nil {
		t.Error(err)
	}
}

// The path given to EvalBzl can be a label.
func TestEvalBzlWithLabelAsPath(t *testing.T) {
	for path, want := range map[string]string{
		"//a/b:defs.bzl":        "//a/b:x",
		"@cups//glass:defs.bzl": "@cups//glass:x",
		"/a/b/defs.bzl":         "//a/b:x",
		"defs.bzl":              "//:x",
	} {
		result, err := eval.New(eval.Options{}).EvalBzl(path, []byte(`x = Label(":x")`))
		if err != nil {
			t.Fatal(err)
		}
		label, err := types.ParseLabel(want)
		if err != nil {
			t.Fatal(err)
		}
		if equal, err := starlark.Equal(result.Globals["x"], label); err != nil || !equal {
			t.Errorf("%s: %v, want %s", path, result.Globals["x"], want)
		}
	}
}

func TestLabelRefusesInvalidNames(t *testing.T) {
	for _, call := range []string{`Label("a:b")`, `Label("//a:b:c")`, `Label(":a//b")`, `Label(":/a")`, `Label("//a:b").same_package_label("//x:y")`} {
		if result, err := eval.New(eval.Options{}).EvalBzl("defs.bzl", []byte("x = "+call)); err == nil {
			t.Errorf("%s = %v, want an error", call, result.Globals["x"])
		}
	}
}

// A caller that gives its own Label() keeps it.
func TestOwnLabelFunctionIsKept(t *testing.T) {
	own := starlark.NewBuiltin("Label", func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
		return starlark.String("own"), nil
	})
	result, err := eval.New(eval.Options{PredeclaredBzl: starlark.StringDict{"Label": own}}).EvalBzl("defs.bzl", []byte(`x = Label(":a")`))
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Globals["x"]; got != starlark.String("own") {
		t.Errorf("x = %v, want the result of the caller's Label()", got)
	}
}
