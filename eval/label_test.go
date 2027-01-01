package eval_test

import (
	"fmt"
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/eval"
	"github.com/albertocavalcante/starlark-go-bazel/loader"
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
			if want := "@cups//glass:mug //table:plate"; got != want {
				t.Errorf("labels = %q, want %q", got, want)
			}
		})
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
