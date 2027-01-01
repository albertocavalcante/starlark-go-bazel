package native

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/albertocavalcante/starlark-go-bazel/internal/osdir"
)

// pattern is a glob pattern, split at its slashes.
type pattern struct {
	text     string
	segments []string
}

func parsePattern(text string) (pattern, error) {
	p := pattern{text: text, segments: strings.Split(text, "/")}
	problem := ""
	switch {
	case text == "":
		problem = "pattern cannot be empty"
	case strings.HasPrefix(text, "/"):
		problem = "pattern cannot be absolute"
	case strings.Contains(text, "?"):
		problem = "wildcard ? forbidden"
	}
	for _, segment := range p.segments {
		switch {
		case problem != "":
		case segment == "":
			problem = "empty segment not permitted"
		case segment == "." || segment == "..":
			problem = fmt.Sprintf("segment '%s' not permitted", segment)
		case strings.Contains(segment, "**") && segment != "**":
			problem = "recursive wildcard must be its own segment"
		}
	}
	if problem != "" {
		return pattern{}, fmt.Errorf("invalid glob pattern '%s': %s", text, problem)
	}
	return p, nil
}

// progress says which segments of a pattern can match the next name of a path.
// The index after the last segment means that the path so far matches.
type progress []bool

func (p pattern) start() progress {
	next := make(progress, len(p.segments)+1)
	next[0] = true
	return p.skipEmpty(next)
}

// skipEmpty lets each ** match no name at all.
func (p pattern) skipEmpty(at progress) progress {
	for i, segment := range p.segments {
		if at[i] && segment == "**" {
			at[i+1] = true
		}
	}
	return at
}

// step goes on with one more name of the path.
func (p pattern) step(at progress, name string) progress {
	next := make(progress, len(at))
	for i, segment := range p.segments {
		switch {
		case !at[i]:
		case segment == "**":
			next[i] = true
		case matchName(segment, name):
			next[i+1] = true
		}
	}
	return p.skipEmpty(next)
}

func (at progress) matches() bool { return at[len(at)-1] }

// matchesFile reports whether a file matches, given the progress at its
// directory. Unlike a directory, a file "d" does not match "d/**".
func (p pattern) matchesFile(dir progress, name string) bool {
	last := len(p.segments) - 1
	return dir[last] && (p.segments[last] == "**" || matchName(p.segments[last], name))
}

// goesOn reports whether a longer path can match.
func (at progress) goesOn() bool { return slices.Contains(at[:len(at)-1], true) }

// matchName matches one name, where * stands for any text and ? for one
// character. A name that starts with a dot needs a pattern that does too, except
// for a plain *.
func matchName(segment, name string) bool {
	if segment == "*" {
		return true
	}
	if strings.HasPrefix(name, ".") && !strings.HasPrefix(segment, ".") {
		return false
	}
	// If the text after the last * does not match here, let that * take one more
	// character. Earlier ones never need to change.
	pattern, text := []rune(segment), []rune(name)
	star, retry := -1, 0
	p, t := 0, 0
	for t < len(text) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, retry = p, t
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == text[t]):
			p++
			t++
		case star >= 0:
			retry++
			p, t = star+1, retry
		default:
			return false
		}
	}
	return strings.Trim(string(pattern[p:]), "*") == ""
}

// finder walks the files of one package.
type finder struct {
	ctx              *PackageContext
	include, exclude []pattern
	// found has one entry for each include pattern.
	found []bool
	// wants says whether the walk looks for a file, directory or subpackage.
	wants   func(kind entryKind) bool
	results []string
}

type entryKind int

const (
	kindFile entryKind = iota
	kindDirectory
	kindSubpackage
)

// find returns the sorted paths that match. If empty results are not allowed,
// each pattern has to match something. what names the function in errors.
func find(ctx *PackageContext, what string, include, exclude []string, allowEmpty bool, wants func(entryKind) bool) ([]string, error) {
	if ctx.ReadDir == nil && ctx.PackageDir == "" {
		return nil, fmt.Errorf("%s() needs the files of the package, and this evaluation has no file system that can list them", what)
	}
	includes := make([]pattern, 0, len(include))
	for _, text := range include {
		p, err := parsePattern(text)
		if err != nil {
			return nil, err
		}
		includes = append(includes, p)
	}
	// Bazel does not check these, and ? is a wildcard in them.
	excludes := make([]pattern, 0, len(exclude))
	for _, text := range exclude {
		excludes = append(excludes, pattern{text: text, segments: strings.Split(text, "/")})
	}

	f := &finder{ctx: ctx, include: includes, exclude: excludes, found: make([]bool, len(includes)), wants: wants}
	entries, err := ctx.readDir("")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: no directory for package %q: %w", what, ctx.PackagePath, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := f.walk("", entries, starts(includes), starts(excludes)); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if !allowEmpty {
		if i := slices.Index(f.found, false); i >= 0 {
			return nil, fmt.Errorf("%s pattern '%s' didn't match anything, but allow_empty is set to False", what, includes[i].text)
		}
		if len(f.results) == 0 {
			return nil, fmt.Errorf("all files in the %s have been excluded, but allow_empty is set to False", what)
		}
	}
	slices.Sort(f.results)
	return f.results, nil
}

func starts(patterns []pattern) []progress {
	at := make([]progress, len(patterns))
	for i, p := range patterns {
		at[i] = p.start()
	}
	return at
}

func steps(patterns []pattern, at []progress, name string) []progress {
	next := make([]progress, len(patterns))
	for i, p := range patterns {
		next[i] = p.step(at[i], name)
	}
	return next
}

// walk looks at the entries of dir, a path in the package. The progress is that
// of each pattern at dir.
func (f *finder) walk(dir string, entries []fs.DirEntry, include, exclude []progress) error {
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		included, excluded := steps(f.include, include, entry.Name()), steps(f.exclude, exclude, entry.Name())
		if !entry.IsDir() {
			f.add(name, kindFile, excluded, func(i int) bool { return f.include[i].matchesFile(include[i], entry.Name()) })
			continue
		}
		goesOn := slices.ContainsFunc(included, progress.goesOn)
		if !goesOn && !slices.ContainsFunc(included, progress.matches) {
			continue
		}
		children, err := f.ctx.readDir(name)
		if err != nil {
			return err
		}
		kind := kindDirectory
		if f.ctx.isSubpackage(name, children) {
			kind = kindSubpackage
		}
		f.add(name, kind, excluded, func(i int) bool { return included[i].matches() })
		if kind == kindDirectory && goesOn {
			if err := f.walk(name, children, included, excluded); err != nil {
				return err
			}
		}
	}
	return nil
}

// add adds a path to the results if an include pattern matches it.
func (f *finder) add(name string, kind entryKind, excluded []progress, matches func(i int) bool) {
	if !f.wants(kind) {
		return
	}
	matched := false
	for i := range f.include {
		if matches(i) {
			f.found[i], matched = true, true
		}
	}
	if matched && !slices.ContainsFunc(excluded, progress.matches) {
		f.results = append(f.results, name)
	}
}

func (ctx *PackageContext) readDir(dir string) ([]fs.DirEntry, error) {
	if ctx.ReadDir != nil {
		return ctx.ReadDir(dir)
	}
	return osdir.Read(filepath.Join(ctx.PackageDir, filepath.FromSlash(dir)))
}

func (ctx *PackageContext) isSubpackage(dir string, entries []fs.DirEntry) bool {
	if ctx.BuildFileLocator != nil {
		return ctx.BuildFileLocator.HasBuildFile(filepath.Join(ctx.PackageDir, filepath.FromSlash(dir)))
	}
	return slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
		return !entry.IsDir() && (entry.Name() == "BUILD" || entry.Name() == "BUILD.bazel")
	})
}
