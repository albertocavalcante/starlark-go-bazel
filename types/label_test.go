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
