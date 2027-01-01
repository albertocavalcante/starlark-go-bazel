// Command gen writes the table of Bazel's Starlark language flags.
//
// It reads two Java files from Bazel's source for each release in releases.txt.
// To add a release, add a line to that file, in version order, and run
// "go generate ./semantics".
package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	base      = "https://raw.githubusercontent.com/bazelbuild/bazel/%s/src/main/java/com/google/devtools/build/lib/packages/semantics/"
	options   = base + "BuildLanguageOptions.java"
	constants = base + "FlagConstants.java" // Missing in older releases.
)

//go:embed releases.txt
var releaseList string

var errNotFound = errors.New("not found")

func main() {
	log.SetFlags(0)
	out := flag.String("out", "table.go", "file to write")
	flag.Parse()

	releases := strings.Fields(releaseList)
	byRelease := make([]map[string]option, len(releases))
	for i, release := range releases {
		flags, err := read(release)
		if err != nil {
			log.Fatalf("%s: %v", release, err)
		}
		byRelease[i] = flags
	}
	source, err := table(releases, byRelease)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, source, 0o600); err != nil {
		log.Fatal(err)
	}
}

func read(release string) (map[string]option, error) {
	java, err := fetch(fmt.Sprintf(options, release))
	if err != nil {
		return nil, err
	}
	consts, err := fetch(fmt.Sprintf(constants, release))
	if err != nil && !errors.Is(err, errNotFound) {
		return nil, err
	}
	return parse(java, consts)
}

func fetch(url string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", err
	}
	reply, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer func() { _ = reply.Body.Close() }()
	switch reply.StatusCode {
	case http.StatusOK:
		body, err := io.ReadAll(reply.Body)
		return string(body), err
	case http.StatusNotFound:
		return "", fmt.Errorf("%s: %w", url, errNotFound)
	}
	return "", fmt.Errorf("%s: %s", url, reply.Status)
}

// option is one @Option of a Java file.
type option struct {
	javaType     string
	defaultValue string
	oldName      string
	accumulates  bool
	converter    string // The class that reads a List.
}

var (
	constantRE     = regexp.MustCompile(`String (\w+)\s*=\s*([^;]+);`)
	onlyLiteralsRE = regexp.MustCompile(`^\s*"[^"]*"(?:\s*\+\s*"[^"]*")*\s*$`)
	literalRE      = regexp.MustCompile(`"([^"]*)"`)
	// Anchored to the line, so that help text cannot match.
	nameRE      = regexp.MustCompile(`(?m)^\s*name = "([^"]+)"`)
	oldNameRE   = regexp.MustCompile(`(?m)^\s*oldName = "([^"]+)"`)
	multipleRE  = regexp.MustCompile(`(?m)^\s*allowMultiple = true`)
	converterRE = regexp.MustCompile(`(?m)^\s*converter = ([\w.]+)\.class`)
	defaultRE   = regexp.MustCompile(`(?m)^\s*defaultValue =\s*(?://[^\n]*\n\s*)*((?:"[^"]*"\s*\+?\s*)+|[\w.]+),`)
	fieldRE     = regexp.MustCompile(`\n {2}public (?:abstract )?(\S+) `)
)

// parse returns the options of BuildLanguageOptions.java by name. It fails if
// it cannot read every one of them.
func parse(java, constantsJava string) (map[string]option, error) {
	values := map[string]string{}
	for _, m := range constantRE.FindAllStringSubmatch(java+constantsJava, -1) {
		if onlyLiteralsRE.MatchString(m[2]) { // No other constant in it.
			values[m[1]] = literal(m[2])
		}
	}

	parsed := map[string]option{}
	for _, block := range strings.Split(java, "\n  @Option(\n")[1:] {
		name := nameRE.FindStringSubmatch(block)
		value := defaultRE.FindStringSubmatch(block)
		field := fieldRE.FindStringSubmatchIndex(block)
		if name == nil || value == nil || field == nil {
			return nil, fmt.Errorf("cannot read the option %.200q", block)
		}
		annotation := block[:field[0]]
		o := option{javaType: block[field[2]:field[3]], accumulates: multipleRE.MatchString(annotation)}
		if old := oldNameRE.FindStringSubmatch(annotation); old != nil {
			o.oldName = old[1]
		}
		if converter := converterRE.FindStringSubmatch(annotation); converter != nil {
			o.converter = converter[1]
		}
		if text := strings.TrimSpace(value[1]); strings.HasPrefix(text, `"`) {
			o.defaultValue = literal(text)
		} else {
			constant := text[strings.LastIndex(text, ".")+1:]
			known, ok := values[constant]
			if !ok {
				return nil, fmt.Errorf("%s: unknown constant %s", name[1], text)
			}
			o.defaultValue = known
		}
		if o.defaultValue == "null" { // Bazel's mark for "no default".
			o.defaultValue = ""
		}
		parsed[name[1]] = o
	}
	if want := strings.Count(java, "@Option("); len(parsed) != want || want == 0 {
		return nil, fmt.Errorf("read %d of %d options", len(parsed), want)
	}
	return parsed, nil
}

// literal joins the string literals of a Java expression.
func literal(expression string) string {
	var joined strings.Builder
	for _, m := range literalRE.FindAllStringSubmatch(expression, -1) {
		joined.WriteString(m[1])
	}
	return joined.String()
}

// kinds maps a Java type to the fields that describe it in the table.
var kinds = map[string]string{
	"boolean":               "kind: Bool",
	"int":                   "kind: Int, bits: 32",
	"long":                  "kind: Int, bits: 64",
	"String":                "kind: String",
	"List<String>":          "kind: List",
	"ImmutableList<String>": "kind: List",
	"Utf8EnforcementMode":   "kind: Enum",
}

// converters maps the class that reads a List to fields of the table.
var converters = map[string]string{
	"CommaSeparatedOptionListConverter":         "",
	"CommaSeparatedNonEmptyOptionListConverter": "noEmptyItems: true, ",
	"CommaSeparatedOptionSetConverter":          "isSet: true, ",
}

func table(releases []string, byRelease []map[string]option) ([]byte, error) {
	var names []string
	for _, flags := range byRelease {
		for name := range flags {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	var b bytes.Buffer
	b.WriteString("// Code generated by internal/gen from Bazel's source. DO NOT EDIT.\n\npackage semantics\n\n")
	fmt.Fprintf(&b, "var releases = %#v\n\nvar table = []history{\n", releases)
	for _, name := range slices.Compact(names) {
		if err := row(&b, name, byRelease); err != nil {
			return nil, err
		}
	}
	b.WriteString("}\n")
	return format.Source(b.Bytes())
}

// row writes one flag. Only its default may change between releases.
func row(b *bytes.Buffer, name string, byRelease []map[string]option) error {
	var first, previous option
	existed := false
	var changes strings.Builder
	for i, flags := range byRelease {
		o, exists := flags[name]
		if exists && first.javaType == "" {
			first = o
		}
		if exists && (o.javaType != first.javaType || o.oldName != first.oldName || o.accumulates != first.accumulates || o.converter != first.converter) {
			return fmt.Errorf("%s: its definition changed between releases", name)
		}
		if exists != existed || o.defaultValue != previous.defaultValue {
			fmt.Fprintf(&changes, "{%d, %t, %q}, ", i, exists, o.defaultValue)
		}
		previous, existed = o, exists
	}
	kind, ok := kinds[first.javaType]
	if !ok {
		return fmt.Errorf("%s: unknown Java type %s", name, first.javaType)
	}
	fmt.Fprintf(b, "{name: %q, %s, ", name, kind)
	if strings.HasSuffix(kind, "List") {
		fields, ok := converters[first.converter]
		if !ok {
			return fmt.Errorf("%s: unknown converter %q", name, first.converter)
		}
		b.WriteString(fields)
	}
	if first.accumulates {
		b.WriteString("accumulates: true, ")
	}
	if first.oldName != "" {
		fmt.Fprintf(b, "oldName: %q, ", first.oldName)
	}
	fmt.Fprintf(b, "changes: []change{%s}},\n", strings.TrimSuffix(changes.String(), ", "))
	return nil
}
