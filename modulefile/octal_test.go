package modulefile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func evaluateSource(source string) error {
	_, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{})
	return err
}

func TestOctalEscapes(t *testing.T) {
	for _, expr := range []string{
		`"\303\251" == "é"`,
		`'a\303\251b' == "aéb"`,
		`"""\303\251""" == "é"`,
		`"é\342\202\254" == "é€"`,
		`"\\303" == "\\" + "303"`,
		`r"\303" == "\\" + "303"`,
		`{"\303\251": 1}["é"] == 1`,
		`"\303\251000" == "é000"`,
		`"\101" == "A" and "\3" != "3"`,
	} {
		t.Run(expr, func(t *testing.T) {
			if err := evaluateSource(`fail("not equal") if not (` + expr + ") else None # \\303 \"\n"); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, expr := range []string{`"\400"`, `"\303"`, `"\251\303"`, "\"\\303\\251\U0010FE80\""} {
		t.Run(expr, func(t *testing.T) {
			if err := evaluateSource("x = " + expr); err == nil {
				t.Fatal("got no error")
			}
		})
	}
	if err := evaluateSource("x = \"\U0010FE80\""); err != nil {
		t.Errorf("a private-use character without an escape: %v", err)
	}
	var unsupported *UnsupportedError
	if err := evaluateSource(`x = "\303"`); !errors.As(err, &unsupported) {
		t.Errorf("half a character: %v, want an UnsupportedError", err)
	}
}

func TestOctalEscapesReachTheResult(t *testing.T) {
	got, err := Evaluate(context.Background(), "MODULE.bazel", []byte("module(name = \"m\")\ne = use_extension(\"//:e.bzl\", \"e\")\ne.tag(s = \"\\303\\251\")\n"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	want, err := Evaluate(context.Background(), "MODULE.bazel", []byte("module(name = \"m\")\ne = use_extension(\"//:e.bzl\", \"e\")\ne.tag(s = \"é\")\n"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if g, w := asJSON(t, got), asJSON(t, want); g != w {
		t.Fatalf("got  %s\nwant %s", g, w)
	}
}

func TestOctalEscapesKeepColumns(t *testing.T) {
	for _, value := range []string{`\303\251`, "abcdefgh"} {
		err := evaluateSource(`x = "` + value + `"; y = nope`)
		if err == nil || !strings.Contains(err.Error(), "MODULE.bazel:1:21: undefined: nope") {
			t.Errorf("%s: %v, want an error at column 21", value, err)
		}
	}
}

func TestOctalEscapesInIncludes(t *testing.T) {
	files := map[string]string{
		"//:é.MODULE.bazel": "x = \"\\303\\251\"\r\ny = x if x == \"é\" else fail(x)\r\n",
		"//:b.MODULE.bazel": "x = \"\U0010FE80\"\nfail(x) if x != \"\U0010FE80\" else None\n",
	}
	source := "include(\"//:\\303\\251.MODULE.bazel\")\ninclude(\"//:b.MODULE.bazel\")\nfail(\"after\") if \"\\303\\251\" != \"é\" else None\n"
	_, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{ReadInclude: func(label string) (string, []byte, error) {
		text, ok := files[label]
		if !ok {
			return "", nil, errors.New("no file " + label)
		}
		return label, []byte(text), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
