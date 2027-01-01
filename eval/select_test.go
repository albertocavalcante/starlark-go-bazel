package eval_test

import (
	"strings"
	"testing"

	"github.com/albertocavalcante/starlark-go-bazel/eval"
)

// A rule checks every value that a select() can give.
func TestRuleChecksTheValuesOfSelect(t *testing.T) {
	for name, tc := range map[string]struct{ value, want string }{
		"right type":  {`select({"//a:b": ["x"], "//conditions:default": None}) + ["y"]`, ""},
		"wrong value": {`select({"//a:b": "x"})`, "expected list, got string"},
		"wrong part":  {`["y"] + select({"//a:b": "x"})`, "cannot combine incompatible types"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := eval.New(eval.Options{FileLoader: mapLoader{":defs.bzl": `
def _impl(ctx): pass
cup = rule(implementation = _impl, attrs = {"sizes": attr.string_list()})
`}}).EvalBuild("BUILD", []byte("load(\":defs.bzl\", \"cup\")\ncup(name = \"a\", sizes = "+tc.value+")\n"))
			if tc.want == "" && err != nil {
				t.Errorf("error = %v, want none", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
