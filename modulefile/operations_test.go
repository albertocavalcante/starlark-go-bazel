package modulefile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestBoundedModuleExpressions(t *testing.T) {
	tests := []string{
		// The rules_kotlin module derives a version prefix before declaring
		// repositories. Slicing and joining must preserve that expression.
		`".".join("2.1.20".split(".")[:2]) == "2.1"`,
		// Negative bounds and strides, membership, and short-circuiting.
		`"abcde"[::-2] == "eca" and [0,1,2,3][-3:-1] == [1,2] and 1 in (0,1) and "x" not in {"y":1}`,
		`[str(n) for n in range(2, 6, 2)] == ["2", "4"]`,
		`"{}-{name}".format("v", name="x") == "v-x" and "%s-%d" % ("v", 2) == "v-2"`,
		`"abcabc".replace("ab", "xy", 1) == "xycabc"`,
		`",".join(["a", "b"] * 2) == "a,b,a,b"`,
		`dict([("x", 1)], y=2).get("y") == 2 and ({"a":1} | {"b":2}) == {"a":1,"b":2}`,
		`sorted([3, 1, 2]) == [1,2,3] and max(range(5)) == 4 and min(2, 1) == 1`,
		`list(zip(["a","b"], range(2))) == [("a",0),("b",1)] and enumerate(["a"], 1) == [(1,"a")]`,
		`int("ff", 16) == 255 and ((1 << 8) | 2) == 258 and ~1 == -2`,
		`"Kotlin".lower() == "kotlin" and "".join("ab".elems()) == "ab"`,
	}
	for _, expr := range tests {
		t.Run(expr, func(t *testing.T) {
			source := "fail(\"unexpected expression result\") if not (" + expr + ") else None"
			if _, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBoundedCollectionMutation(t *testing.T) {
	source := `
xs = [1, 2]
xs.append(3)
xs.extend(xs)
xs.insert(0, 0)
xs.remove(2)
d = dict(x=1)
d.update(y=2)
d.setdefault("z", 3)
fail("list mutation") if xs != [0,1,3,1,2,3] else None
fail("dict mutation") if d != {"x":1,"y":2,"z":3} else None
`
	if _, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{}); err != nil {
		t.Fatal(err)
	}
}

func nestedOperationSource(open, close string) string {
	var source strings.Builder
	source.WriteString("x0 = (1,)\n")
	for i := 1; i < 30; i++ {
		fmt.Fprintf(&source, "x%d = %sx%d, x%d%s\n", i, open, i-1, i-1, close)
	}
	return source.String()
}

func TestBoundedOperationAmplification(t *testing.T) {
	tests := map[string]string{
		"string repetition":    `x = "a" * 1073741824`,
		"tuple repetition":     `x = (1,) * 1073741824`,
		"range":                `x = range(1000000000)`,
		"integer shift":        `x = 1 << 1000000000`,
		"integer multiply":     "x = 1 << 3000\ny = x * x",
		"exponential tuple":    nestedOperationSource("(", ")"),
		"exponential list":     nestedOperationSource("[", "]"),
		"string replace":       `x = ("a" * 10000).replace("a", "b" * 10000)`,
		"string join":          `x = ("a" * 10000).join([""] * 10000)`,
		"string format":        `x = ("{0}" * 10000).format("a" * 10000)`,
		"string interpolation": `x = ("%(x)s" * 10000) % {"x": "a" * 10000}`,
		"split count":          `x = ("a " * 10001).split(" ")`,
		"split preallocation":  `x = "a".rsplit(" ", 1000000000)`,
	}
	for name, source := range tests {
		t.Run(name, func(t *testing.T) {
			result, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{})
			var limit *LimitError
			if !errors.As(err, &limit) || result != nil {
				t.Fatalf("got result %v, error %v; want a limit error and no result", result, err)
			}
		})
	}
}

func TestBoundedUnsafeOperations(t *testing.T) {
	for _, source := range []string{
		"a = []\na.append(a)",
		"a = []\nb = [a]\na.extend(b)",
		"d = {}\nd.setdefault(\"self\", d)",
		"d = {}\nd.update(self=d)",
		"x = sorted([1,2], key=str)",
		"x = max([1,2], key=str)",
		`x = "a.b.c".rsplit(".", 1)`,
		`x = "a b".split()`,
		`x = hash("é")`,
		`x = "é".count("")`,
		`x = "é".replace("", "x")`,
		`x = "a\rb".splitlines()`,
	} {
		t.Run(source, func(t *testing.T) {
			result, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{})
			var unsupported *UnsupportedError
			if !errors.As(err, &unsupported) || result != nil {
				t.Fatalf("got result %v, error %v; want unsupported error and no result", result, err)
			}
		})
	}
}
