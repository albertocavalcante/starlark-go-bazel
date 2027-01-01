package types_test

import (
	"testing"

	"github.com/albertocavalcante/starlark-go-bazel/types"
)

func TestParseLabelRepository(t *testing.T) {
	for _, tc := range []struct{ in, repo, pkg, name string }{
		{"@cups//glass:mug", "cups", "glass", "mug"},
		{"@@cups//glass:mug", "cups", "glass", "mug"},
		{"@@//glass:mug", "", "glass", "mug"},
		{"@//glass", "", "glass", "glass"},
		{"@cups", "cups", "", "cups"},
		{"@@cups", "cups", "", "cups"},
	} {
		got, err := types.ParseLabel(tc.in)
		if err != nil {
			t.Errorf("ParseLabel(%q): %v", tc.in, err)
			continue
		}
		if got.Repo() != tc.repo || got.Pkg() != tc.pkg || got.Name() != tc.name {
			t.Errorf("ParseLabel(%q) = repo %q, package %q, name %q; want %q, %q, %q", tc.in, got.Repo(), got.Pkg(), got.Name(), tc.repo, tc.pkg, tc.name)
		}
	}
	for _, in := range []string{"@", "@@", "@cups:mug", "glass:mug"} {
		if got, err := types.ParseLabel(in); err == nil {
			t.Errorf("ParseLabel(%q) = %v, want an error", in, got)
		}
	}
}

func TestLabelText(t *testing.T) {
	for _, tc := range []struct{ in, text, display string }{
		{"//glass:mug", "@@//glass:mug", "//glass:mug"},
		{"@cups//glass", "@@cups//glass:glass", "@cups//glass:glass"},
	} {
		label, err := types.ParseLabel(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if label.String() != tc.text || label.Display() != tc.display {
			t.Errorf("%s: String() = %q, Display() = %q; want %q, %q", tc.in, label.String(), label.Display(), tc.text, tc.display)
		}
		for _, text := range []string{label.String(), label.Display()} {
			again, err := types.ParseLabel(text)
			if err != nil || again.String() != label.String() {
				t.Errorf("ParseLabel(%q) = %v, %v; want the same label", text, again, err)
			}
		}
	}
}
