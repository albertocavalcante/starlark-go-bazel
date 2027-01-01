package eval_test

import (
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/eval"
)

// With an empty list of fields, neither init nor the raw constructor can add
// one.
func TestProviderWithoutFieldsRefusesThemInEveryConstructor(t *testing.T) {
	const providers = `
def _init(): return {"a": 1}
Cup, _new_cup = provider(fields = [], init = _init)
`
	for name, call := range map[string]string{"init": `Cup()`, "raw constructor": `_new_cup(a = 1)`} {
		t.Run(name, func(t *testing.T) {
			_, err := eval.New(eval.Options{}).EvalBzl("defs.bzl", []byte(providers+"x = "+call+"\n"))
			if err == nil || !strings.Contains(err.Error(), `"a"`) {
				t.Errorf("error = %v, want one about the field \"a\"", err)
			}
		})
	}
}

// Equal instances need equal hashes, whatever the order of their fields. The
// order of a Go map changes, so try several times.
func TestEqualInstancesHaveEqualHashes(t *testing.T) {
	result, err := eval.New(eval.Options{}).EvalBzl("defs.bzl", []byte(`
Cup = provider()
x = Cup(a = 1, b = 2, c = 3, d = "4")
y = Cup(d = "4", c = 3, b = 2, a = 1)
swapped = Cup(a = 2, b = 1, c = 3, d = "4")
`))
	if err != nil {
		t.Fatal(err)
	}
	hash := func(name string) uint32 {
		t.Helper()
		h, hashErr := result.Globals[name].Hash()
		if hashErr != nil {
			t.Fatal(hashErr)
		}
		return h
	}
	if equal, equalErr := starlark.Equal(result.Globals["x"], result.Globals["y"]); equalErr != nil || !equal {
		t.Fatalf("x == y: %v, %v", equal, equalErr)
	}
	want := hash("x")
	for range 50 {
		if got := hash("y"); got != want {
			t.Fatalf("hash = %d, want %d", got, want)
		}
	}
	if hash("swapped") == want {
		t.Error("instances with swapped values have the same hash")
	}
}
