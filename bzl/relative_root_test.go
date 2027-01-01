package bzl_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/albertocavalcante/starlark-go-bazel/bzl"
)

// glob() and load() work with a root that is relative to the current directory.
func TestRelativeWorkspaceRoot(t *testing.T) {
	t.Chdir(t.TempDir())
	for name, content := range map[string]string{
		"ws/cups/BUILD":    "load(\":defs.bzl\", \"x\")\nfound = glob([\"*.txt\"]) + [x]",
		"ws/cups/defs.bzl": `x = "loaded"`,
		"ws/cups/a.txt":    "",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := bzl.New(bzl.Options{WorkspaceRoot: "ws"}).EvalFile("cups/BUILD")
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Globals["found"].String(); got != `["a.txt", "loaded"]` {
		t.Errorf("found = %s, want a.txt and the loaded value", got)
	}
}
