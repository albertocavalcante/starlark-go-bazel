package conformance

import (
	"strings"
	"testing"
)

// TestAgreesWithBazel fails for a new difference, and also for a difference in
// testdata/known.txt that is gone: then remove its line.
func TestAgreesWithBazel(t *testing.T) {
	cases, err := Cases()
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := Recorded()
	if err != nil {
		t.Fatal(err)
	}
	known := knownDifferences(t)

	for _, release := range Releases {
		for _, c := range cases {
			key := release + " " + c.Name
			bazel, ok := recorded[release][c.Name]
			if !ok {
				t.Errorf("%s: no result from Bazel. Run go generate ./internal/conformance", key)
				continue
			}
			difference := Difference(bazel, Run(c))
			switch {
			case difference != "" && !known[key]:
				t.Errorf("%s: %s", key, difference)
			case difference == "" && known[key]:
				t.Errorf("%s: this difference is gone. Remove it from testdata/known.txt", key)
			}
			delete(known, key)
		}
	}
	for key := range known {
		t.Errorf("testdata/known.txt: no case %q", key)
	}
}

// knownDifferences reads lines "CASE RELEASE...". Text after # is a comment.
func knownDifferences(t *testing.T) map[string]bool {
	t.Helper()
	data, err := testdata.ReadFile("testdata/known.txt")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) == 1 {
			t.Errorf("testdata/known.txt: %s has no release", fields[0])
		}
		for _, release := range fields[1:] {
			known[release+" "+fields[0]] = true
		}
	}
	return known
}

func TestParseCase(t *testing.T) {
	c, err := parseCase("cup", "A comment.\n-- BUILD --\na = 1\n-- empty.txt --\n-- defs.bzl --\nb = 2\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Files["BUILD"] != "a = 1\n" || c.Files["defs.bzl"] != "b = 2\n" || len(c.Files) != 3 {
		t.Errorf("files = %q", c.Files)
	}
	if _, err := parseCase("cup", "-- defs.bzl --\n"); err == nil {
		t.Error("a case without a BUILD file was accepted")
	}
}

func TestDifference(t *testing.T) {
	for _, test := range []struct {
		bazel, library Result
		want           string
	}{
		{Result{Error: "a"}, Result{Error: "b"}, ""},
		{Result{Error: "a"}, Result{}, "Bazel fails"},
		{Result{}, Result{Error: "b"}, "the library fails"},
		{Result{Prints: []string{"1"}}, Result{}, "prints"},
		{Result{Targets: []string{"1"}}, Result{}, "targets"},
	} {
		got := Difference(test.bazel, test.library)
		if (got == "") != (test.want == "") || !strings.HasPrefix(got, test.want) {
			t.Errorf("Difference(%+v, %+v) = %q, want %q", test.bazel, test.library, got, test.want)
		}
	}
}
