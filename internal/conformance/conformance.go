// Package conformance compares this library with real Bazel.
//
// Each file in testdata/cases is a small Bazel package. The command in record
// loads every package with real Bazel, for several releases, and saves the
// results in testdata/bazel.json. The tests load the same packages with this
// library and compare, so they do not need Bazel.
package conformance

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/albertocavalcante/starlark-go-bazel/bzl"
	"github.com/albertocavalcante/starlark-go-bazel/loader"
)

//go:generate go run ./record

// Releases are the Bazel releases to compare with.
var Releases = []string{"7.7.3", "8.9.0", "9.4.0"}

//go:embed testdata
var testdata embed.FS

// Case is a Bazel package. Its name is also the name of the package.
type Case struct {
	Name  string
	Files map[string]string // By path in the package.
}

// Result is what loading a package shows.
type Result struct {
	// Error is the first error, or empty. Only its presence is compared: the
	// text is for people.
	Error string `json:"error,omitempty"`
	// Prints are the messages of print(), in order.
	Prints []string `json:"prints,omitempty"`
	// Targets are the rule targets, as "KIND rule LABEL", sorted. They are
	// empty if there is an error.
	Targets []string `json:"targets,omitempty"`
}

// Results holds a result for each release and case name.
type Results map[string]map[string]Result

// Cases returns every case, sorted by name.
func Cases() ([]Case, error) {
	entries, err := testdata.ReadDir("testdata/cases")
	if err != nil {
		return nil, err
	}
	cases := make([]Case, 0, len(entries))
	for _, entry := range entries {
		data, err := testdata.ReadFile(path.Join("testdata/cases", entry.Name()))
		if err != nil {
			return nil, err
		}
		c, err := parseCase(strings.TrimSuffix(entry.Name(), ".txt"), string(data))
		if err != nil {
			return nil, err
		}
		cases = append(cases, c)
	}
	return cases, nil
}

// parseCase reads files that each start with a line "-- NAME --". Text before
// the first one is a comment.
func parseCase(name, text string) (Case, error) {
	c := Case{Name: name, Files: map[string]string{}}
	file := ""
	for line := range strings.Lines(text) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "-- ") && strings.HasSuffix(trimmed, " --") {
			file = strings.TrimSpace(trimmed[2 : len(trimmed)-2])
			c.Files[file] = ""
		} else if file != "" {
			c.Files[file] += line
		}
	}
	if _, ok := c.Files["BUILD"]; !ok {
		return Case{}, fmt.Errorf("case %s has no BUILD file", name)
	}
	return c, nil
}

// Recorded returns the results from real Bazel.
func Recorded() (Results, error) {
	data, err := testdata.ReadFile("testdata/bazel.json")
	if err != nil {
		return nil, err
	}
	var results Results
	err = json.Unmarshal(data, &results)
	return results, err
}

// Run loads a case with this library.
func Run(c Case) Result {
	files := loader.NewMemoryFileSystem()
	for name, content := range c.Files {
		files.AddFile(path.Join("/workspace", c.Name, name), []byte(content))
	}
	var result Result
	interpreter := bzl.New(bzl.Options{
		WorkspaceRoot: "/workspace",
		FileSystem:    files,
		PrintHandler:  func(message string) { result.Prints = append(result.Prints, message) },
	})
	evaluated, err := interpreter.Eval(c.Name+"/BUILD", []byte(c.Files["BUILD"]))
	if err != nil {
		result.Error = err.Error()
		return result
	}
	for _, name := range slices.Sorted(maps.Keys(evaluated.Targets)) {
		kind := evaluated.Targets[name].RuleClassName()
		result.Targets = append(result.Targets, fmt.Sprintf("%s rule //%s:%s", kind, c.Name, name))
	}
	slices.Sort(result.Targets)
	return result
}

// Difference describes how two results differ, or returns "".
func Difference(bazel, library Result) string {
	switch {
	case bazel.Error != "" && library.Error == "":
		return "Bazel fails, the library does not: " + bazel.Error
	case bazel.Error == "" && library.Error != "":
		return "the library fails, Bazel does not: " + library.Error
	case !slices.Equal(bazel.Prints, library.Prints):
		return fmt.Sprintf("prints: Bazel %q, library %q", bazel.Prints, library.Prints)
	case !slices.Equal(bazel.Targets, library.Targets):
		return fmt.Sprintf("targets: Bazel %q, library %q", bazel.Targets, library.Targets)
	}
	return ""
}
