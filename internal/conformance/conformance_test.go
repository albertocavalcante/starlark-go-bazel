package conformance

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the library's current results to testdata/known.json")

const knownPath = "testdata/known.json"

// known is a difference between Bazel and this library that is accepted for now.
type known struct {
	Case     string   `json:"case"`
	Releases []string `json:"releases"`
	Why      string   `json:"why"`
	// Library is the exact result of the library, so that an entry cannot hide
	// another difference in the same case.
	Library Result `json:"library"`
}

// TestAgreesWithBazel fails for a new difference, for a known one that changed,
// and for a known one that is gone: then remove it from testdata/known.json.
func TestAgreesWithBazel(t *testing.T) {
	cases, err := Cases()
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := Recorded()
	if err != nil {
		t.Fatal(err)
	}
	entries := readKnown(t)
	accepted := map[string]*known{}
	for i := range entries {
		for _, release := range entries[i].Releases {
			accepted[release+" "+entries[i].Case] = &entries[i]
		}
	}

	for _, release := range Releases {
		if len(recorded[release]) != len(cases) {
			t.Errorf("Bazel %s has %d results for %d cases. Run go generate ./internal/conformance", release, len(recorded[release]), len(cases))
		}
		for _, c := range cases {
			key := release + " " + c.Name
			bazel, ok := recorded[release][c.Name]
			if !ok {
				t.Errorf("%s: no result from Bazel. Run go generate ./internal/conformance", key)
				continue
			}
			library := Run(c)
			difference := Difference(bazel, library)
			entry := accepted[key]
			delete(accepted, key)
			switch {
			case difference == "" && entry != nil:
				t.Errorf("%s: this difference is gone. Remove it from %s", key, knownPath)
			case difference != "" && entry == nil:
				t.Errorf("%s: %s", key, difference)
			case difference != "" && *update:
				entry.Library = library
			case difference != "" && !reflect.DeepEqual(entry.Library, library):
				t.Errorf("%s: the known difference changed: now %+v, was %+v. If that is right, run go test ./internal/conformance -update", key, library, entry.Library)
			}
		}
	}
	for key := range accepted {
		t.Errorf("%s: no case %q", knownPath, key)
	}
	if *update {
		writeKnown(t, entries)
	}
}

func TestOnlyTheComparedReleasesAreRecorded(t *testing.T) {
	recorded, err := Recorded()
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(recorded)); !slices.Equal(got, Releases) {
		t.Errorf("recorded releases = %q, want %q", got, Releases)
	}
}

func readKnown(t *testing.T) []known {
	t.Helper()
	data, err := testdata.ReadFile(knownPath)
	if err != nil {
		t.Fatal(err)
	}
	var entries []known
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func writeKnown(t *testing.T, entries []known) {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(entries); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(knownPath, encoded.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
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
