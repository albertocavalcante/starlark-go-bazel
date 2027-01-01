package osdir_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertocavalcante/starlark-go-bazel/internal/osdir"
)

// workDir moves the test to an empty directory with cups/d and plates.
func workDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	for _, dir := range []string{"cups/d", "plates"} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("links are not available: %v", err)
	}
}

func wantCircle(t *testing.T, dir string) {
	t.Helper()
	if _, err := osdir.Read(dir); err == nil || !strings.Contains(err.Error(), "contains it") {
		t.Errorf("Read(%q) error = %v, want a link that contains itself", dir, err)
	}
}

// The path that is read can be relative while the target of the link is not.
func TestReadRelativePathToAbsoluteParent(t *testing.T) {
	root := workDir(t)
	link(t, filepath.Join(root, "cups"), "cups/d/up")
	wantCircle(t, "cups/d/up")
}

// A link can name its parent in another case where the file system allows it.
func TestReadParentInAnotherCase(t *testing.T) {
	workDir(t)
	if _, err := os.Stat("CUPS"); err != nil {
		t.Skip("the file system is case-sensitive")
	}
	link(t, filepath.Join("..", "..", "CUPS"), "cups/d/up")
	wantCircle(t, "cups/d/up")
}

func TestReadLinkToAnotherDirectory(t *testing.T) {
	workDir(t)
	link(t, filepath.Join("..", "..", "plates"), "cups/d/plates")
	if _, err := osdir.Read("cups/d/plates"); err != nil {
		t.Error(err)
	}
}
