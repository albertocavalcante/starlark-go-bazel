package eval

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/types"
)

const cupBzl = `
def _impl(ctx):
    pass

cup = rule(implementation = _impl)

def set_of_cups(name, count):
    for i in range(count):
        cup(name = name + str(i))
`

func evalBuild(t *testing.T, source string) (*BuildResult, error) {
	t.Helper()
	return evalBuildWith(t, cupBzl, source)
}

// evalBuildWith has the source of //cups:defs.bzl too.
func evalBuildWith(t *testing.T, defs, source string) (*BuildResult, error) {
	t.Helper()
	bzl, err := New(Options{}).EvalBzl("cups/defs.bzl", []byte(defs))
	if err != nil {
		t.Fatal(err)
	}
	evaluator := New(Options{
		LoadResolver: func(*starlark.Thread, string) (starlark.StringDict, error) {
			return bzl.Globals, nil
		},
	})
	return evaluator.EvalBuild("kitchen/BUILD.bazel", []byte(source))
}

func TestEvalBuildCollectsTargets(t *testing.T) {
	result, err := evalBuild(t, `
load("//cups:defs.bzl", "cup", "set_of_cups")

package(default_visibility = ["//visibility:public"])

cup(name = "blue")
set_of_cups(name = "red", count = 2)
[cup(name = n) for n in ["green"]]
`)
	if err != nil {
		t.Fatal(err)
	}

	got := slices.Sorted(maps.Keys(result.Targets))
	if want := []string{"blue", "green", "red0", "red1"}; !slices.Equal(got, want) {
		t.Errorf("targets = %q, want %q", got, want)
	}
	for name, target := range result.Targets {
		if target.Name() != name || target.RuleClassName() != "cup" {
			t.Errorf("target %q = %s %q", name, target.RuleClassName(), target.Name())
		}
	}
}

func TestEvalBuildRejectsDuplicateTargets(t *testing.T) {
	_, err := evalBuild(t, `
load("//cups:defs.bzl", "cup")

cup(name = "blue")
cup(name = "blue")
`)
	if err == nil || !strings.Contains(err.Error(), `duplicate target name "blue" in package "kitchen"`) {
		t.Errorf("error = %v, want a duplicate target error", err)
	}
}

func TestEvalBuildStoresPackageDefaults(t *testing.T) {
	var pkg *Package
	evaluator := New(Options{PredeclaredBuild: starlark.StringDict{
		"capture": starlark.NewBuiltin("capture", func(thread *starlark.Thread, _ *starlark.Builtin, _ starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
			pkg = GetPackage(thread)
			return starlark.None, nil
		}),
	}})
	_, err := evaluator.EvalBuild("BUILD", []byte(`
package(default_visibility = ["//visibility:public"], default_testonly = True)
capture()
`))
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Name != "" || !pkg.DefaultTestonly || !slices.Equal(pkg.DefaultVisibility, []string{"//visibility:public"}) {
		t.Errorf("package = %+v", pkg)
	}
}

func TestRuleCallReportsRegistrarError(t *testing.T) {
	thread := &starlark.Thread{}
	types.SetTargetRegistrar(thread, func(*types.RuleInstance) error { return starlark.NoSuchAttrError("refused") })
	bzl, err := New(Options{}).EvalBzl("cups/defs.bzl", []byte(cupBzl))
	if err != nil {
		t.Fatal(err)
	}
	_, err = starlark.Call(thread, bzl.Globals["cup"], nil, []starlark.Tuple{{starlark.String("name"), starlark.String("blue")}})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("error = %v, want the registrar's error", err)
	}
}

// A builtin may read the targets, or register one that a rule call made.
func TestBuiltinsCanUseTheTargets(t *testing.T) {
	var seen int
	evaluator := New(Options{PredeclaredBuild: starlark.StringDict{
		"register": starlark.NewBuiltin("register", func(thread *starlark.Thread, _ *starlark.Builtin, _ starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
			targets, _ := thread.Local(ThreadKeyTargets).(map[string]*types.RuleInstance)
			seen = len(targets)
			return starlark.None, RegisterTarget(thread, targets["blue"])
		}),
	}, LoadResolver: func(*starlark.Thread, string) (starlark.StringDict, error) {
		bzl, err := New(Options{}).EvalBzl("cups/defs.bzl", []byte(cupBzl))
		if err != nil {
			return nil, err
		}
		return bzl.Globals, nil
	}})
	result, err := evaluator.EvalBuild("BUILD", []byte(`
load("//cups:defs.bzl", "cup")
cup(name = "blue")
register()
`))
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 || len(result.Targets) != 1 {
		t.Errorf("the builtin saw %d targets and the result has %d, want 1 and 1", seen, len(result.Targets))
	}
}

// A None that is added to a select() must not leave a target with a broken value.
func TestSelectPlusNone(t *testing.T) {
	for _, tags := range []string{
		`select({"//conditions:default": ["a"]}) + None`,
		`None + select({"//conditions:default": ["a"]})`,
	} {
		result, err := evalBuild(t, `
load("//cups:defs.bzl", "cup")
cup(name = "blue", tags = `+tags+`)
`)
		if err != nil {
			t.Errorf("%s: %v", tags, err)
			continue
		}
		if err = result.Targets["blue"].Validate(); err != nil {
			t.Errorf("%s: %v", tags, err)
		}
	}
}

func TestTargetsDoNotShareAList(t *testing.T) {
	result, err := evalBuildWith(t, `
def _impl(ctx):
    pass

words = ["z"]
in_dict = {"k": ["z"]}
cup = rule(implementation = _impl, attrs = {
    "words": attr.string_list(default = words),
    "in_dict": attr.string_list_dict(default = in_dict),
})
words.append("y")
in_dict["k"].append("y")

def cups():
    given = ["a"]
    cup(name = "default")
    cup(name = "own", words = given, in_dict = {"k": given}, features = given)
    given.append("b")
`, `
load("//cups:defs.bzl", "cups")

cups()
`)
	if err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]map[string]string{
		"default": {"words": `["z"]`, "in_dict": `{"k": ["z"]}`, "features": `[]`},
		"own":     {"words": `["a"]`, "in_dict": `{"k": ["a"]}`, "features": `["a"]`},
	} {
		for name, text := range want {
			value, err := result.Targets[target].Attr(name)
			if err != nil {
				t.Fatal(err)
			}
			if value.String() != text {
				t.Errorf("%s.%s is %s, want %s", target, name, value, text)
			}
			if dict, ok := value.(*starlark.Dict); ok {
				value, _, _ = dict.Get(starlark.String("k"))
			}
			if err := value.(*starlark.List).Append(starlark.None); err == nil {
				t.Errorf("%s.%s can change", target, name)
			}
		}
	}
}
