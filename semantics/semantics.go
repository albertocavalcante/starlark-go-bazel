// Package semantics knows Bazel's Starlark language flags: which ones exist in
// each release, their defaults, and how Bazel reads them on the command line.
//
// These flags change how Bazel evaluates BUILD and .bzl files. They are the
// options of Bazel's BuildLanguageOptions class.
//
// This package only holds the data. It does not change how this library
// evaluates files.
package semantics

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

//go:generate go run ./internal/gen -out table.go

// Kind is the type of a flag's value.
type Kind uint8

// The kinds of value.
const (
	Bool   Kind = iota + 1
	Int         // A 32-bit or 64-bit number.
	String      // Any text.
	List        // Text separated by commas.
	Enum        // "off", "warning" or "error".
)

// The values of a Bool.
const (
	on  = "true"
	off = "false"
)

// Flag is a language flag in one release.
type Flag struct {
	Name    string
	Kind    Kind
	Default string
	// Value is the value in use: "true" or "false" for a Bool, a decimal
	// number for an Int, and comma-separated text for a List. Bazel treats some
	// lists as sets: those are sorted, without duplicates.
	Value string
}

// Bool returns the value of a Bool flag, and false for other kinds.
func (f Flag) Bool() bool { return f.Kind == Bool && f.Value == on }

// Int returns the value of an Int flag, and 0 for other kinds.
func (f Flag) Int() int64 {
	if f.Kind != Int {
		return 0
	}
	n, _ := strconv.ParseInt(f.Value, 10, 64) // Checked when it was set.
	return n
}

// List returns the items of a List flag, and nil for other kinds.
func (f Flag) List() []string {
	if f.Kind != List || f.Value == "" {
		return nil
	}
	return strings.Split(f.Value, ",")
}

// Semantics is the language flags of one Bazel release, with their values.
type Semantics struct {
	release string
	flags   []Flag // Sorted by name.
}

// Releases returns the Bazel releases this package knows, oldest first.
func Releases() []string { return slices.Clone(releases) }

// New returns the language flags of an exact Bazel release, such as "8.4.1",
// with args applied in order. Each argument is one flag as written on Bazel's
// command line: "--name", "--noname" or "--name=value".
//
// It fails for a release it has no data for, and for a flag or a value that
// the release does not accept. Bazel also accepts hexadecimal and octal
// numbers, and a plus sign. New does not.
func New(release string, args ...string) (*Semantics, error) {
	at := slices.Index(releases, release)
	if at < 0 {
		return nil, fmt.Errorf("no data for Bazel %q: known releases are %s to %s", release, releases[0], releases[len(releases)-1])
	}
	s := &Semantics{release: release}
	for _, h := range table {
		if value, ok := h.at(at); ok {
			value = h.normalize(value)
			s.flags = append(s.flags, Flag{Name: h.name, Kind: h.kind, Default: value, Value: value})
		}
	}
	seen := map[string]bool{}
	for _, arg := range args {
		if err := s.apply(at, arg, seen); err != nil {
			return nil, fmt.Errorf("with Bazel %s: %w", release, err)
		}
	}
	return s, nil
}

// Release returns the Bazel release.
func (s *Semantics) Release() string { return s.release }

// Flags returns every language flag of the release, sorted by name.
func (s *Semantics) Flags() []Flag { return slices.Clone(s.flags) }

// Flag returns a flag by its current name, and whether the release has it.
func (s *Semantics) Flag(name string) (Flag, bool) {
	if i, ok := s.index(name); ok {
		return s.flags[i], true
	}
	return Flag{}, false
}

func (s *Semantics) index(name string) (int, bool) {
	return slices.BinarySearchFunc(s.flags, name, func(f Flag, name string) int {
		return strings.Compare(f.Name, name)
	})
}

// apply sets one flag. seen holds the flags that were already set.
func (s *Semantics) apply(at int, arg string, seen map[string]bool) error {
	body, ok := strings.CutPrefix(arg, "--")
	if !ok {
		return fmt.Errorf("%q is not a flag: it must start with --", arg)
	}
	name, value, hasValue := strings.Cut(body, "=")

	h := find(name, at)
	negated := false
	if h == nil {
		if rest, ok := strings.CutPrefix(name, "no"); ok {
			if h = find(rest, at); h != nil && !h.booleanSyntax() {
				return fmt.Errorf("%s: only a boolean flag can start with --no", arg)
			}
			negated = h != nil
		}
	}
	switch {
	case h == nil:
		return unknown(name)
	case negated && hasValue:
		return fmt.Errorf("%s: a flag that starts with --no takes no value", arg)
	case negated:
		value = off
	case !hasValue && h.booleanSyntax():
		value = on
	case !hasValue:
		return fmt.Errorf("%s needs a value: write --%s=VALUE", arg, name)
	}

	value, err := h.parse(value)
	if err != nil {
		return fmt.Errorf("--%s: %w", name, err)
	}
	i, _ := s.index(h.name)
	if h.accumulates && seen[h.name] && s.flags[i].Value != "" {
		value = strings.TrimSuffix(s.flags[i].Value+","+value, ",")
	}
	seen[h.name] = true
	s.flags[i].Value = value
	return nil
}

// history is a flag over all releases.
type history struct {
	name         string
	kind         Kind
	bits         int  // Size of an Int.
	accumulates  bool // Each use adds to a List. Otherwise the last use wins.
	isSet        bool // The order and the number of copies in a List do not matter.
	noEmptyItems bool
	oldName      string
	changes      []change
}

// change is a new state of a flag that starts at releases[since].
type change struct {
	since        int
	exists       bool
	defaultValue string
}

// booleanSyntax reports whether Bazel accepts --name and --noname.
func (h *history) booleanSyntax() bool { return h.kind == Bool || h.kind == Enum }

// normalize returns a List that is a set in sorted order, without duplicates.
func (h *history) normalize(value string) string {
	if !h.isSet {
		return value
	}
	items := strings.Split(value, ",")
	slices.Sort(items)
	return strings.Join(slices.Compact(items), ",")
}

// at returns the default value at a release, and whether the flag exists there.
func (h *history) at(release int) (string, bool) {
	var current change
	for _, c := range h.changes {
		if c.since > release {
			break
		}
		current = c
	}
	return current.defaultValue, current.exists
}

// find returns the flag with a current or old name that exists at a release.
func find(name string, at int) *history {
	for i := range table {
		h := &table[i]
		if h.name != name && (h.oldName == "" || h.oldName != name) {
			continue
		}
		if _, ok := h.at(at); ok {
			return h
		}
	}
	return nil
}

func unknown(name string) error {
	for _, candidate := range []string{name, strings.TrimPrefix(name, "no")} {
		for _, h := range table {
			if h.name == candidate || (h.oldName != "" && h.oldName == candidate) {
				return fmt.Errorf("no language flag --%s (it exists in %s)", candidate, h.span())
			}
		}
	}
	return fmt.Errorf("no language flag --%s", name)
}

// span describes the releases that have the flag.
func (h *history) span() string {
	var spans []string
	for i, c := range h.changes {
		if !c.exists || (i > 0 && h.changes[i-1].exists) {
			continue
		}
		end := "on"
		for _, later := range h.changes[i+1:] {
			if !later.exists {
				end = "to " + releases[later.since-1]
				break
			}
		}
		spans = append(spans, releases[c.since]+" "+end)
	}
	return strings.Join(spans, ", ")
}

// parse checks a value from the command line and returns its normal form.
func (h *history) parse(value string) (string, error) {
	lower := strings.Map(asciiLower, value)
	switch h.kind {
	case Bool:
		if b, ok := parseBool(lower); ok {
			return strconv.FormatBool(b), nil
		}
		return "", fmt.Errorf("%q is not a boolean", value)
	case Int:
		n, err := strconv.ParseInt(value, 10, h.bits)
		if err != nil || strconv.FormatInt(n, 10) != value {
			return "", fmt.Errorf("%q is not a plain decimal number of %d bits", value, h.bits)
		}
		return value, nil
	case Enum:
		if b, ok := parseBool(lower); ok {
			if b {
				return "error", nil
			}
			return "off", nil
		}
		if slices.Contains([]string{"off", "warning", "error"}, lower) {
			return lower, nil
		}
		return "", fmt.Errorf("%q is not off, warning or error", value)
	case List:
		if h.noEmptyItems && value != "" && slices.Contains(strings.Split(value, ","), "") {
			return "", fmt.Errorf("%q has an empty item", value)
		}
	}
	return h.normalize(value), nil
}

// asciiLower leaves other letters alone, as Bazel does.
func asciiLower(r rune) rune {
	if 'A' <= r && r <= 'Z' {
		return r + 'a' - 'A'
	}
	return r
}

// parseBool reads the words that Bazel accepts for a boolean.
func parseBool(lower string) (value, ok bool) {
	switch lower {
	case on, "1", "yes", "t", "y":
		return true, true
	case off, "0", "no", "f", "n":
		return false, true
	}
	return false, false
}
