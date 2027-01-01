//go:build js && wasm

package main

import (
	"syscall/js"
	"testing"

	"github.com/albertocavalcante/starlark-go-bazel/bzl"
	"github.com/albertocavalcante/starlark-go-bazel/loader"
)

// Everything in a result must be a type that js.ValueOf accepts. It panics
// for other types, which stops the whole program.
func TestBuildResultConvertsToJS(t *testing.T) {
	files := loader.NewMemoryFileSystem()
	files.AddFile("/repo/defs.bzl", []byte(`
def _impl(ctx):
    pass
cup = rule(implementation = _impl, attrs = {"sizes": attr.string_list(), "hot": attr.bool()})
`))
	interp := bzl.New(bzl.Options{WorkspaceRoot: "/repo", FileSystem: files})
	result, err := interp.Eval("BUILD", []byte(`
load("//:defs.bzl", "cup")
cup(name = "blue", sizes = ["small", "large"], hot = True)
`))
	if err != nil {
		t.Fatal(err)
	}

	target := js.ValueOf(successResultWithData(result)).Get("targets").Get("blue")
	if got := target.Get("rule").String(); got != "cup" {
		t.Errorf("rule = %q, want cup", got)
	}
	if got := target.Get("attrs").Get("sizes").Index(1).String(); got != "large" {
		t.Errorf("sizes[1] = %q, want large", got)
	}
	if !target.Get("attrs").Get("hot").Bool() {
		t.Error("hot = false, want true")
	}
}
