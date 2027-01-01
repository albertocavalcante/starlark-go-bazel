package eval

import (
	"errors"
	"testing"

	"go.starlark.net/syntax"
)

func TestBuildSyntaxErrorsHaveAPosition(t *testing.T) {
	_, err := New(Options{}).EvalBuild("BUILD", []byte("print(\n    [f(*[1]) for f in []],\n)\n"))
	var syntaxError syntax.Error
	if !errors.As(err, &syntaxError) {
		t.Fatalf("error = %v, want a syntax.Error", err)
	}
	if got, want := syntaxError.Pos.String(), "BUILD:2:8"; got != want {
		t.Errorf("position = %s, want %s", got, want)
	}
}
