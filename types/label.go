// Package types provides core Starlark types for Bazel's dialect.
package types

import (
	"fmt"
	"maps"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Label represents a Bazel label like //pkg:target or @repo//pkg:target.
type Label struct {
	repo   string // Repository name (empty for main repo)
	pkg    string // Package path
	name   string // Target name
	frozen bool
}

var (
	_ starlark.Value      = (*Label)(nil)
	_ starlark.HasAttrs   = (*Label)(nil)
	_ starlark.Comparable = (*Label)(nil)
)

// NewLabel creates a Label from components.
func NewLabel(repo, pkg, name string) *Label {
	return &Label{repo: repo, pkg: pkg, name: name}
}

// ParseLabel parses a label string like "//pkg:target" or "@repo//pkg:target".
// A canonical repository name ("@@repo//pkg:target") gives the same label, and
// "@repo" is short for "@repo//:repo".
func ParseLabel(s string) (*Label, error) {
	l := &Label{}

	// Handle repository prefix
	if strings.HasPrefix(s, "@") {
		repo, rest, found := strings.Cut(strings.TrimPrefix(s[1:], "@"), "//")
		if !found {
			if repo == "" || strings.Contains(repo, ":") {
				return nil, fmt.Errorf("invalid label %q: missing //", s)
			}
			return &Label{repo: repo, name: repo}, nil
		}
		l.repo = repo
		s = "//" + rest
	}

	// Must start with //
	if !strings.HasPrefix(s, "//") {
		return nil, fmt.Errorf("invalid label %q: must start with // or @", s)
	}
	s = s[2:]

	// Split package and target
	if idx := strings.LastIndex(s, ":"); idx != -1 {
		l.pkg = s[:idx]
		l.name = s[idx+1:]
	} else {
		// No colon means target name equals last component of package
		l.pkg = s
		if idx := strings.LastIndex(s, "/"); idx != -1 {
			l.name = s[idx+1:]
		} else {
			l.name = s
		}
	}

	return l, nil
}

// String returns the text that str() gives in Bazel, such as "@@//pkg:target" or
// "@@repo//pkg:target". Use Display for a label as people write it.
func (l *Label) String() string {
	return "@@" + l.repo + "//" + l.pkg + ":" + l.name
}

// Display returns the label as people write it, such as "//pkg:target" or
// "@repo//pkg:target".
func (l *Label) Display() string {
	if l.repo == "" {
		return "//" + l.pkg + ":" + l.name
	}
	return "@" + l.repo + "//" + l.pkg + ":" + l.name
}

// Type returns "Label".
func (l *Label) Type() string { return "Label" }

// Freeze marks the label as frozen.
func (l *Label) Freeze() {
	if !l.frozen {
		l.frozen = true
	}
}

// Truth returns true (labels are always truthy).
func (l *Label) Truth() starlark.Bool { return true }

// Hash returns a hash for the label.
func (l *Label) Hash() (uint32, error) {
	return starlark.String(l.String()).Hash()
}

// CompareSameType implements comparison.
func (l *Label) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	other := y.(*Label)
	cmp := strings.Compare(l.String(), other.String())
	switch op {
	case syntax.EQL:
		return cmp == 0, nil
	case syntax.NEQ:
		return cmp != 0, nil
	case syntax.LT:
		return cmp < 0, nil
	case syntax.LE:
		return cmp <= 0, nil
	case syntax.GT:
		return cmp > 0, nil
	case syntax.GE:
		return cmp >= 0, nil
	default:
		return false, fmt.Errorf("unsupported comparison: %s", op)
	}
}

// Attr returns an attribute of the label.
func (l *Label) Attr(name string) (starlark.Value, error) {
	switch name {
	case attrName:
		return starlark.String(l.name), nil
	case "package":
		return starlark.String(l.pkg), nil
	case "repo_name":
		return starlark.String(l.repo), nil
	case "relative":
		return starlark.NewBuiltin("relative", l.relative), nil
	case "same_package_label":
		return starlark.NewBuiltin("same_package_label", l.samePackageLabel), nil
	case "workspace_name":
		return starlark.String(l.repo), nil
	case "workspace_root":
		if l.repo == "" {
			return starlark.String(""), nil
		}
		return starlark.String("external/" + l.repo), nil
	default:
		return nil, starlark.NoSuchAttrError(fmt.Sprintf("Label has no attribute %q", name))
	}
}

// AttrNames returns the list of attribute names.
func (l *Label) AttrNames() []string {
	return []string{attrName, "package", "relative", "repo_name", "same_package_label", "workspace_name", "workspace_root"}
}

// Repo returns the repository name.
func (l *Label) Repo() string { return l.repo }

// Pkg returns the package path.
func (l *Label) Pkg() string { return l.pkg }

// Name returns the target name.
func (l *Label) Name() string { return l.name }

// relative implements Label.relative(), which is deprecated in Bazel.
func (l *Label) relative(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs("relative", args, kwargs, "relName", &name); err != nil {
		return nil, err
	}
	return parseLabelIn(name, l.repo, l.pkg)
}

func (l *Label) samePackageLabel(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs("same_package_label", args, kwargs, "target_name", &name); err != nil {
		return nil, err
	}
	return parseLabelIn(":"+name, l.repo, l.pkg)
}

// defaultLabel is the Label() function of files that were not prepared with
// WithLabelsIn. It only accepts absolute labels.
var defaultLabel = starlark.NewBuiltin("Label", LabelBuiltin)

// DefaultLabel returns the Label() function to predeclare in .bzl files.
func DefaultLabel() *starlark.Builtin { return defaultLabel }

// LabelUser is a predeclared value that reads labels, such as the attr module.
type LabelUser interface {
	starlark.Value
	// WithLabels returns a copy that resolves relative labels with resolve.
	WithLabels(resolve LabelResolver) starlark.Value
}

// WithLabelsIn returns the predeclared names for one .bzl file. In them, Label()
// and each LabelUser resolve a relative label in the package of that file, also
// when a function of the file is called from another one. It leaves a Label() of
// the caller alone.
func WithLabelsIn(predeclared starlark.StringDict, repo, pkg string) starlark.StringDict {
	resolve := LabelsIn(repo, pkg)
	own := maps.Clone(predeclared)
	for name, value := range predeclared {
		if user, ok := value.(LabelUser); ok {
			own[name] = user.WithLabels(resolve)
		}
	}
	if current, ok := predeclared["Label"].(*starlark.Builtin); ok && current == defaultLabel {
		own["Label"] = starlark.NewBuiltin("Label", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			return makeLabel(args, kwargs, resolve)
		})
	}
	return own
}

// LabelBuiltin is a Label() constructor for Starlark that only accepts absolute
// labels. See WithLabelsIn.
func LabelBuiltin(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return makeLabel(args, kwargs, func(s string) (*Label, error) {
		if _, err := ParseLabel(s); err != nil {
			return nil, err
		}
		return parseLabelIn(s, "", "")
	})
}

func makeLabel(args starlark.Tuple, kwargs []starlark.Tuple, parse LabelResolver) (starlark.Value, error) {
	var input starlark.Value
	if err := starlark.UnpackArgs("Label", args, kwargs, "input", &input); err != nil {
		return nil, err
	}
	switch input := input.(type) {
	case *Label:
		return input, nil
	case starlark.String:
		return parse(string(input))
	}
	return nil, fmt.Errorf("Label: got %s, want string or Label", input.Type())
}

// parseLabelIn is ParseLabelRelative, but refuses names that Bazel refuses.
func parseLabelIn(s, repo, pkg string) (*Label, error) {
	label, err := ParseLabelRelative(s, repo, pkg)
	if err != nil {
		return nil, err
	}
	name := label.name
	switch {
	case name == "":
		return nil, fmt.Errorf("invalid label %q: empty target name", s)
	case strings.Contains(name, ":"), strings.Contains(label.pkg, ":"):
		return nil, fmt.Errorf("invalid label %q: a name cannot contain ':'", s)
	case strings.HasPrefix(name, "/"), strings.HasSuffix(name, "/"), strings.Contains(name, "//"):
		return nil, fmt.Errorf("invalid label %q: a target name cannot start or end with '/', or contain '//'", s)
	}
	return label, nil
}

// ParseLabelRelative parses a label string relative to a given package context.
// It handles:
//   - Absolute labels: "//pkg:target" or "@repo//pkg:target"
//   - Package-relative labels: ":target" -> "//currentPkg:target"
//   - Bare target names: "target" -> "//currentPkg:target"
//
// Reference: bazel/src/main/java/com/google/devtools/build/lib/cmdline/Label.java
func ParseLabelRelative(s, currentRepo, currentPkg string) (*Label, error) {
	// Handle absolute labels with repo
	if strings.HasPrefix(s, "@") {
		return ParseLabel(s)
	}

	// Handle absolute labels without repo
	if strings.HasPrefix(s, "//") {
		l, err := ParseLabel(s)
		if err != nil {
			return nil, err
		}
		// Use current repo if not specified
		if l.repo == "" {
			l.repo = currentRepo
		}
		return l, nil
	}

	// Handle package-relative labels (":target")
	if strings.HasPrefix(s, ":") {
		return &Label{
			repo: currentRepo,
			pkg:  currentPkg,
			name: s[1:],
		}, nil
	}

	// Handle bare target names ("target")
	// These are relative to the current package
	return &Label{
		repo: currentRepo,
		pkg:  currentPkg,
		name: s,
	}, nil
}
