package modulefile

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

func TestLexicalScopeAndComprehension(t *testing.T) {
	const source = `
x = [1, 2]
(a, b) = x
ys = [x * 2 for x in x]
zs = [z for n in ys for z in [n] if z > 2]
d = {str(n): n for n in x}
fail("destructuring") if (a, b) != (1, 2) else None
fail("lexical scope") if x != [1, 2] or ys != [2, 4] or zs != [4] else None
fail("dict comprehension") if d != {"1": 1, "2": 2} else None
module(**{"na" + "me": "root"})
`
	result := evaluate(t, "MODULE.bazel", source, Options{})
	if got := result.Calls[0].literal(); got != `module(name = "root")` {
		t.Fatalf("unexpected module declaration %s", got)
	}
}

func TestStaticValidationBeforeEvaluation(t *testing.T) {
	for _, source := range []string{
		`missing if False else None`,
		"x = y\ny = 1",
		"x = 1\nx = 2",
		`module(name = "x", name = "y") if False else None`,
		`module(**{}, name = "x") if False else None`,
		`module(name = "x", "y") if False else None`,
		`module(**{}, **{}) if False else None`,
		`module(*[]) if False else None`,
		`module(**dict(name = "x")) if False else None`,
		`module(**{1: "x"})`,
		`include if False else None`,
		`include("//:extra.MODULE.bazel") if False else None`,
		`x = include`,
		"True = False\ninclude(\"//:extra.MODULE.bazel\", dev_dependency = True)",
		`[x for include in [] for x in []]`,
	} {
		t.Run(source, func(t *testing.T) {
			result, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{})
			if err == nil || result != nil {
				t.Fatalf("got %v, %v; want error and nil result", result, err)
			}
		})
	}
	// Invalid syntax later in the same file must prevent any include IO.
	_, err := Evaluate(context.Background(), "MODULE.bazel", []byte("include(\"//:child.MODULE.bazel\")\ninclude if False else None"), Options{
		ReadInclude: func(string) (string, []byte, error) {
			t.Fatal("include reader called before static validation")
			return "", nil, nil
		},
	})
	if err == nil {
		t.Fatal("expected static validation error")
	}
}

func TestBazelStringEscapes(t *testing.T) {
	evaluate(t, "MODULE.bazel", `
fail("octal") if "\101" != "A" else None
fail("raw") if r"\x41" != "\\x41" else None
`, Options{})
	for _, source := range []string{`"\x41"`, `"\u0041"`, `"\U00000041"`, `b"foo"`} {
		_, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{})
		var unsupported *UnsupportedError
		if !errors.As(err, &unsupported) {
			t.Fatalf("%s: got %v; want unsupported error", source, err)
		}
	}
}

func TestPreflightLimits(t *testing.T) {
	tests := []struct {
		name, source, resource string
		limits                 Limits
	}{
		{"bytes", strings.Repeat("#", 100), "input bytes", Limits{MaxBytes: 64}},
		{"nesting", strings.Repeat("(", 201) + "1" + strings.Repeat(")", 201), "syntax nesting", Limits{}},
		{"unary chain", strings.Repeat("not ", 1001) + "True", "operators per statement", Limits{}},
		{"number", strings.Repeat("9", 5000), "integer literal", Limits{}},
		{"CR comment", "# comments\r" + strings.Repeat("-", 1001) + "1", "operators per statement", Limits{}},
		{"CR continuation", strings.Repeat("not \\\r\n", 1001) + "True", "operators per statement", Limits{}},
		{"statements", strings.Repeat("1\n", 21), collectionItemsResource, Limits{MaxItems: 20}},
		{"long name", strings.Repeat("x", 257) + " = 1", "identifier bytes", Limits{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			engine := newInterpreter(context.Background(), tc.limits, nil)
			err := engine.preflight([]byte(tc.source))
			var limit *LimitError
			if !errors.As(err, &limit) || limit.Resource != tc.resource {
				t.Fatalf("got %v; want %s limit", err, tc.resource)
			}
		})
	}
	// Delimiters, operators, and forbidden words inside strings/comments are
	// not source syntax. Raw escaped quotes must also remain inside strings.
	source := "r\"\\\"" + strings.Repeat("(", 500) + "\"\n" +
		"'''" + strings.Repeat("not def # []", 500) + "'''\n# " + strings.Repeat("[", 500)
	if err := newInterpreter(context.Background(), Limits{}, nil).preflight([]byte(source)); err != nil {
		t.Fatalf("unexpected preflight error: %v", err)
	}
}

func TestSharedEvaluationBudgets(t *testing.T) {
	engine := newInterpreter(context.Background(), Limits{MaxBytes: 5}, nil)
	if err := engine.runFile("first", []byte("x=1"), nil); err != nil {
		t.Fatal(err)
	}
	var limit *LimitError
	if err := engine.runFile("second", []byte("x=2"), nil); !errors.As(err, &limit) || limit.Resource != "input bytes" {
		t.Fatalf("got %v; want shared input byte limit", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Evaluate(ctx, "MODULE.bazel", nil, Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v; want cancellation", err)
	}
	// The recursive walk must reject cyclic collections and expanded tuple
	// DAGs before sinking work into hashing, printing, or deep copying.
	list := starlark.NewList(nil)
	if err := list.Append(list); err != nil {
		t.Fatal(err)
	}
	var unsupported *UnsupportedError
	if err := newInterpreter(context.Background(), Limits{}, nil).chargeValue(list); !errors.As(err, &unsupported) {
		t.Fatalf("got %v; want cycle error", err)
	}
	var value starlark.Value = starlark.MakeInt(1)
	for range 30 {
		value = starlark.Tuple{value, value}
	}
	if err := newInterpreter(context.Background(), Limits{MaxWork: 1000}, nil).chargeValue(value); !errors.As(err, &limit) {
		t.Fatalf("got %v; want expanded value limit", err)
	}
}

func TestIncludeDevDependencyVersion(t *testing.T) {
	const source = `include("//:dev.MODULE.bazel", dev_dependency = True)`
	options := Options{
		BazelVersion: "9.2.0",
		IgnoreDev:    true,
		ReadInclude: func(string) (string, []byte, error) {
			t.Fatal("ignored include reader should not run")
			return "", nil, nil
		},
	}
	_, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), options)
	var unsupported *UnsupportedError
	if !errors.As(err, &unsupported) {
		t.Fatalf("Bazel 9.2: got %v; want unsupported error", err)
	}
	options.BazelVersion = "9.3.0"
	if _, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), options); err != nil {
		t.Fatalf("Bazel 9.3: %v", err)
	}
}
