package bzl_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/albertocavalcante/starlark-go-bazel/analysis"
	"github.com/albertocavalcante/starlark-go-bazel/bzl"
	"github.com/albertocavalcante/starlark-go-bazel/types"
)

// The Go accessors give whole labels: a default belongs to the package of the
// .bzl file, and a select() gives the labels of all its branches.
func TestTargetLabels(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"rules/BUILD": "",
		"rules/defs.bzl": `
def _impl(ctx):
    pass

cup = rule(implementation = _impl, attrs = {
    "deps": attr.label_list(),
    "srcs": attr.label_list(),
    "named": attr.label_keyed_string_dict(),
    "out": attr.output(),
    "outs": attr.output_list(),
    "tool": attr.label(default = ":tool"),
})
`,
		"app/BUILD": `
load("//rules:defs.bzl", "cup")

cup(
    name = "a",
    deps = [":b"] + select({"//x:y": ["c", "//d:e"], "//conditions:default": [":z"]}),
    srcs = ["a.txt"],
    named = {"f": "1"},
    out = "o.txt",
    outs = ["p.txt"],
    tags = select({"//conditions:default": ["hot"]}),
)
`,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := bzl.New(bzl.Options{WorkspaceRoot: root}).EvalFile("app/BUILD")
	if err != nil {
		t.Fatal(err)
	}
	target := result.Targets["a"]

	text := func(labels []*types.Label) []string {
		var all []string
		for _, label := range labels {
			all = append(all, label.Display())
		}
		return all
	}
	if got, want := text(target.GetDeps()), []string{"//app:b", "//app:z", "//app:c", "//d:e"}; !slices.Equal(got, want) {
		t.Errorf("GetDeps() = %v, want %v", got, want)
	}
	want := []string{"//app:b", "//app:z", "//app:c", "//d:e", "//app:f", "//app:a.txt", "//rules:tool"}
	if got := text(target.GetLabels()); !slices.Equal(got, want) {
		t.Errorf("GetLabels() = %v, want %v", got, want)
	}
	if got := target.GetTags(); !slices.Equal(got, []string{"hot"}) {
		t.Errorf("GetTags() = %v, want [hot]", got)
	}
	if err := target.Validate(); err != nil {
		t.Errorf("Validate() = %v", err)
	}

	attrs := analysis.IntrospectTarget(target).Attrs
	for name, want := range map[string]any{
		"named": map[string]any{"//app:f": "1"},
		"outs":  []any{"//app:p.txt"},
		"deps":  `["//app:b"] + select({"//conditions:default": ["//app:z"], "//x:y": ["//app:c", "//d:e"]})`,
	} {
		if got := attrs[name]; !reflect.DeepEqual(got, want) {
			t.Errorf("IntrospectTarget: %s = %v, want %v", name, got, want)
		}
	}
}
