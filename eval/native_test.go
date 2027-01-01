package eval_test

import (
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/eval"
)

// An implementation function runs on a thread of the caller, without a package.
// Calls to native must not stop it.
func TestNativeOnTheCallersThread(t *testing.T) {
	result, err := eval.New(eval.Options{}).EvalBzl("defs.bzl", []byte(`
def call(): return [native.package_name(), native.cc_library(name = "a")]
`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := starlark.Call(&starlark.Thread{}, result.Globals["call"], nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "[None, None]" {
		t.Errorf("result = %v, want [None, None]", got)
	}
}

// Losing a target without a message would make a test of a macro pass.
func TestUnsupportedNativeRuleIsAnError(t *testing.T) {
	files := mapLoader{":defs.bzl": `def macro(): native.cc_library(name = "a")`}
	_, err := eval.New(eval.Options{FileLoader: files}).EvalBuild("BUILD", []byte("load(\":defs.bzl\", \"macro\")\nmacro()\n"))
	if err == nil || !strings.Contains(err.Error(), "native.cc_library() is not supported") {
		t.Errorf("error = %v, want one about native.cc_library()", err)
	}
}

// The views of existing_rule() share the values of the target, so they must not
// be a way to change it.
func TestExistingRuleCannotChangeTheTarget(t *testing.T) {
	files := mapLoader{":defs.bzl": `
def _impl(ctx): pass
cup = rule(implementation = _impl, attrs = {"options": attr.string_dict()})
def change(): native.existing_rule("a")["options"]["k"] = "changed"
`}
	_, err := eval.New(eval.Options{FileLoader: files}).EvalBuild("BUILD", []byte(`load(":defs.bzl", "cup", "change")
cup(name = "a", options = {"k": "v"})
change()
`))
	if err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Errorf("error = %v, want one about a frozen dict", err)
	}
}

// Registering a target must not follow a list that contains itself.
func TestTargetWithListThatContainsItself(t *testing.T) {
	files := mapLoader{":defs.bzl": `
def _impl(ctx): pass
cup = rule(implementation = _impl, attrs = {"sizes": attr.string_list()})
def macro():
    sizes = []
    sizes.append(sizes)
    cup(name = "a", sizes = sizes)
    native.existing_rule("a")
`}
	// It may become an error, as in Bazel, but it must return.
	_, _ = eval.New(eval.Options{FileLoader: files}).EvalBuild("BUILD", []byte("load(\":defs.bzl\", \"macro\")\nmacro()\n"))
}

// The path given to EvalBuild can be a label.
func TestNativeWithLabelAsPath(t *testing.T) {
	var printed []string
	evaluator := eval.New(eval.Options{PrintHandler: func(msg string) { printed = append(printed, msg) }})
	result, err := evaluator.EvalBuild("@cups//glass:BUILD", []byte(`print(repo_name(), package_name(), package_relative_label(":a"))`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "cups glass @cups//glass:a"; len(printed) != 1 || printed[0] != want {
		t.Errorf("printed %q, want %q", printed, want)
	}
	if result.Package != "glass" {
		t.Errorf("package = %q, want glass", result.Package)
	}
}
