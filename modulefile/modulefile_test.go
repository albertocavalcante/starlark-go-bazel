package modulefile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func evaluate(t testing.TB, filename, source string, options Options) *Result {
	t.Helper()
	result, err := Evaluate(context.Background(), filename, []byte(source), options)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPinnedRegistryModules(t *testing.T) {
	tests := []struct {
		name, version string
		deps          int
	}{
		{"rules_kotlin", "2.3.0", 11},
		{"boost.pin_version", "1.88.0", 151},
		{"boost.pin_version", "1.88.0.bcr.1", 156},
		{"boost.pin_version", "1.89.0", 156},
	}
	for _, tc := range tests {
		t.Run(tc.name+"@"+tc.version, func(t *testing.T) {
			filename := "testdata/" + tc.name + "-" + tc.version + ".MODULE.bazel"
			content, err := os.ReadFile(filename)
			if err != nil {
				t.Fatal(err)
			}
			result := evaluate(t, filename, string(content), Options{RegistryModule: true})
			var deps []string
			for _, call := range result.Calls {
				if call.Position.File != filename || call.Position.Line < 1 || call.Position.Column < 1 {
					t.Fatalf("invalid source position: %+v", call.Position)
				}
				if call.Function == "bazel_dep" {
					deps = append(deps, call.literal())
				}
			}
			if len(deps) != tc.deps {
				t.Fatalf("got %d dependencies, want %d", len(deps), tc.deps)
			}
			if tc.name == "rules_kotlin" {
				want := `bazel_dep(name = "protobuf", version = "33.4", repo_name = "com_google_protobuf")`
				if !slices.Contains(deps, want) {
					t.Fatalf("missing computed protobuf version: %v", deps)
				}
				return
			}
			// Compare every generated dependency to the original ordered
			// literal input list, including the repeated accumulators
			// declaration in 1.88.0.bcr.1.
			var want []string
			for _, line := range strings.Split(string(content), "\n") {
				if strings.HasPrefix(line, "bazel_dep(name = \"boost.accumulators\"") {
					want = append(want, line)
				}
				if strings.HasPrefix(line, "    \"boost.") {
					name := strings.TrimSuffix(strings.TrimSpace(line), ",")
					want = append(want, fmt.Sprintf("bazel_dep(name = %s, version = %q, repo_name = None)", name, tc.version))
				}
			}
			if !slices.Equal(deps, want) {
				t.Fatalf("computed nodep declarations differ from pinned input")
			}
		})
	}
}

func TestDirectiveSnapshotsAndIncludes(t *testing.T) {
	const root = `module(name = "root")
parts = ["1", "2"]
bazel_dep(name = "dep", version = ".".join(parts))
ext = use_extension("//:extension.bzl", "setup")
ext.config(values = parts)
parts.append("3")
include("//features:extra.MODULE.bazel")
include("//features:dev.MODULE.bazel", dev_dependency = True)
`
	var reads []string
	result := evaluate(t, "MODULE.bazel", root, Options{
		IgnoreDev: true,
		ReadInclude: func(label string) (string, []byte, error) {
			reads = append(reads, label)
			return "features/extra.MODULE.bazel", []byte(`bazel_dep(name = "extra", version = "2.0")`), nil
		},
	})
	if !slices.Equal(reads, []string{"//features:extra.MODULE.bazel"}) {
		t.Fatalf("unexpected reads %v", reads)
	}
	if len(result.Calls) != 5 {
		t.Fatalf("unexpected declarations: %+v", result.Calls)
	}
	if got := result.Calls[3]; got.Function != "config" || got.Receiver == "" || got.Arguments[0].Literal != `["1", "2"]` {
		t.Fatalf("snapshot lost evaluated values: %+v", got)
	}
	if got := result.Calls[4].Position; got != (Position{"features/extra.MODULE.bazel", 1, 1}) {
		t.Fatalf("incorrect include provenance: %+v", got)
	}
}

func TestIncludePreconditions(t *testing.T) {
	for _, source := range []string{
		`include("//:../secrets.MODULE.bazel")`,
		`include("@other//:extra.MODULE.bazel")`,
		`include("//:extra.MODULE.bazel" + "")`,
		`x = include("//:extra.MODULE.bazel")`,
		`[include("//:extra.MODULE.bazel") for x in [1]]`,
		`include("//:extra.MODULE.bazel", dev_dependency = not False)`,
	} {
		t.Run(source, func(t *testing.T) {
			read := false
			result, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{
				ReadInclude: func(string) (string, []byte, error) {
					read = true
					return "other", nil, nil
				},
			})
			if read || result != nil || err == nil {
				t.Fatalf("include should fail before read: read=%v result=%v err=%v", read, result, err)
			}
		})
	}
}

func TestEvaluateModuleAtomicEmission(t *testing.T) {
	emit := func(string, int, int, string) error {
		t.Fatal("emitted from a failed evaluation")
		return nil
	}
	err := EvaluateModule(context.Background(), "MODULE.bazel",
		[]byte("module(name = \"root\")\nbazel_dep(name = \"dep\", version = \"1\")\nx = \"x\" * 1000000000"),
		"9.4.0", false, false, nil, emit)
	var limit *LimitError
	if !errors.As(err, &limit) {
		t.Fatalf("expected a limit error, got %v", err)
	}
}

func TestVersionGates(t *testing.T) {
	for _, tc := range []struct {
		version, source string
		ok              bool
	}{
		{"7.0.0", `module(**{"name": "root"})`, false},
		{"8.4.0", `module(**{"name": "root"})`, false},
		{"8.5.0", `module(**{"name": "root"})`, true},
		{"9.4.0", `module(**{"name": "root"})`, true},
		{"7.0.0", `flag_alias(name = "x", starlark_flag = "//:flag")`, false},
		{"9.4.0", `flag_alias(name = "x", starlark_flag = "//:flag")`, true},
		{"7.5.0", `bazel_dep(name = "x", version = "1", repo_name = None)`, false},
		{"7.6.0", `bazel_dep(name = "x", version = "1", repo_name = None)`, true},
		{"8.1.0", `bazel_dep(name = "x", version = "1", repo_name = None)`, false},
		{"8.2.0", `bazel_dep(name = "x", version = "1", repo_name = None)`, true},
		{"7.3.0", `ext = use_extension("//:x.bzl", "x"); inject_repo(ext, "repo")`, false},
		{"7.4.0", `ext = use_extension("//:x.bzl", "x"); inject_repo(ext, "repo")`, true},
	} {
		t.Run(tc.version+"/"+tc.source, func(t *testing.T) {
			_, err := Evaluate(context.Background(), "MODULE.bazel", []byte(tc.source), Options{BazelVersion: tc.version})
			if (err == nil) != tc.ok {
				t.Fatalf("got error %v, want success %v", err, tc.ok)
			}
		})
	}
}

func BenchmarkPinnedRegistryModule(b *testing.B) {
	for _, name := range []string{"rules_kotlin-2.3.0", "boost.pin_version-1.89.0"} {
		b.Run(name, func(b *testing.B) {
			filename := "testdata/" + name + ".MODULE.bazel"
			content, err := os.ReadFile(filename)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(content)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Evaluate(context.Background(), filename, content, Options{RegistryModule: true}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestAdapterNeverEmitsExtensionTags(t *testing.T) {
	const source = `module(name = "root")
ext = use_extension("//:ext.bzl", "setup")
ext.bazel_dep(name = "phantom", version = "1.0")
ext.module(name = "phantom")
ext.local_path_override(module_name = "phantom", path = "/tmp")
bazel_dep(name = "real", version = "2.0")
`
	var emitted []string
	err := EvaluateModule(context.Background(), "MODULE.bazel", []byte(source), "9.4.0", false, false, nil,
		func(_ string, _, _ int, literal string) error {
			emitted = append(emitted, literal)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`module(name = "root")`, `bazel_dep(name = "real", version = "2.0")`}
	if !slices.Equal(emitted, want) {
		t.Fatalf("unexpected directives: %v", emitted)
	}
}

func TestAdapterRejectsUnsafeOverrideKeywords(t *testing.T) {
	const source = `archive_override(module_name = "dep", **{"x=1); bazel_dep(name='phantom', version='1'); ignored(": 1})`
	err := EvaluateModule(context.Background(), "MODULE.bazel", []byte(source), "9.4.0", false, false, nil,
		func(string, int, int, string) error {
			t.Fatal("emitted an unrepresentable keyword")
			return nil
		})
	if err == nil {
		t.Fatal("expected invalid keyword error")
	}
}

func FuzzEvaluate(f *testing.F) {
	for _, source := range []string{
		`module(name = "root")`,
		`[bazel_dep(name = n, version = "1") for n in ["a", "b"]]`,
		`bazel_dep(name = "x", version = ".".join("1.2.3".split(".")[:2]))`,
		`x = "a" * 1000000000`,
		`a = []; a.append(a)`,
		`{(1,): 1}[(1,)]`,
		`include("//:extra.MODULE.bazel")`,
		`x = {"\303\251": r"\303"} # \303`,
	} {
		f.Add([]byte(source))
	}
	f.Fuzz(func(t *testing.T, source []byte) {
		result, err := Evaluate(context.Background(), "MODULE.bazel", source, Options{
			Limits: Limits{MaxBytes: 8192, MaxNesting: 50, MaxWork: 10000, MaxValueBytes: 1 << 20},
		})
		if err != nil && result != nil {
			t.Fatal("failed evaluation returned partial declarations")
		}
	})
}

func TestPreflightRejectsNULAndInvalidUTF8(t *testing.T) {
	for _, source := range []string{
		"module(name = \"root\")\n\x00\nbazel_dep(name = \"dep\", version = \"1\")",
		"# truncated\x00\nbazel_dep(name = \"dep\", version = \"1\")",
		"# invalid UTF-8 \xff",
	} {
		_, err := Evaluate(context.Background(), "MODULE.bazel", []byte(source), Options{})
		if err == nil {
			t.Fatalf("accepted malformed source: %q", source)
		}
	}
}

func BenchmarkHostileRejection(b *testing.B) {
	for name, source := range map[string]string{
		"gigabyte-string":  `x = "x" * 1073741824`,
		"tuple-dag":        nestedOperationSource("(", ")"),
		"list-dag":         nestedOperationSource("[", "]"),
		"deep-parentheses": "x = " + strings.Repeat("(", 1000000) + "0" + strings.Repeat(")", 1000000),
	} {
		b.Run(name, func(b *testing.B) {
			input := []byte(source)
			b.ReportAllocs()
			for b.Loop() {
				_, err := Evaluate(context.Background(), "MODULE.bazel", input, Options{})
				var limit *LimitError
				if !errors.As(err, &limit) {
					b.Fatalf("want resource rejection, got %v", err)
				}
			}
		})
	}
}

func TestNodepVersionGateWhenDevIgnored(t *testing.T) {
	_, err := Evaluate(context.Background(), "MODULE.bazel", []byte(`bazel_dep(name = "dep", version = "1", repo_name = None, dev_dependency = True)`),
		Options{BazelVersion: "7.5.0", IgnoreDev: true})
	if err == nil {
		t.Fatal("accepted nodep before Bazel supported it")
	}
}
