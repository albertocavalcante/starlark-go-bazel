package bzl

import (
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/loader"
)

// A loaded file sees the same built-in names as the file that loads it.
func TestLoadedFileHasBuiltins(t *testing.T) {
	files := loader.NewMemoryFileSystem()
	files.AddFile("/repo/lib/info.bzl", []byte(`
CupInfo = provider(fields = ["size"])
cup = struct(attrs = {"size": attr.string()}, label = Label("//lib:cup"))
`))
	files.AddFile("/repo/lib/all.bzl", []byte(`
load(":info.bzl", _CupInfo = "CupInfo", _cup = "cup")
CupInfo = _CupInfo
cup = _cup
deps = depset(["a"])
`))

	interp := New(Options{WorkspaceRoot: "/repo", FileSystem: files})
	res, err := interp.Eval("defs.bzl", []byte(`
load("//lib:all.bzl", "CupInfo", "cup")
size = CupInfo(size = "small").size
name = cup.label.name
`))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"size": "small", "name": "cup"} {
		if got := res.Globals[name]; got != starlark.String(want) {
			t.Errorf("%s = %v, want %q", name, got, want)
		}
	}
}

// Names from Options.PredeclaredBzl reach loaded files too.
func TestLoadedFileHasPredeclaredOverrides(t *testing.T) {
	files := loader.NewMemoryFileSystem()
	files.AddFile("/repo/lib.bzl", []byte(`size = cup_size`))

	interp := New(Options{
		WorkspaceRoot:  "/repo",
		FileSystem:     files,
		PredeclaredBzl: starlark.StringDict{"cup_size": starlark.String("large")},
	})
	res, err := interp.Eval("defs.bzl", []byte(`
load("//:lib.bzl", "size")
got = size
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Globals["got"]; got != starlark.String("large") {
		t.Errorf("got = %v, want large", got)
	}
}
