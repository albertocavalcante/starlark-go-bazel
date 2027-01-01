package eval_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertocavalcante/starlark-go-bazel/eval"
	"github.com/albertocavalcante/starlark-go-bazel/loader"
)

// evalGlob evaluates an expression in the BUILD file of package "cups".
func evalGlob(t *testing.T, files loader.FileSystem, root, expression string) (string, error) {
	t.Helper()
	evaluator := eval.New(eval.Options{BzlLoader: loader.NewBzlFileLoader(files, root)})
	result, err := evaluator.EvalBuild("cups/BUILD", []byte("found = "+expression+"\n"))
	if err != nil {
		return "", err
	}
	return result.Globals["found"].String(), nil
}

func writeFiles(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGlobOnDiskFollowsLinks(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, "cups/BUILD", "cups/a.txt", "cups/d/b.txt", "cups/sub/BUILD", "cups/sub/c.txt", "other/e.txt")
	for link, target := range map[string]string{"cups/link": "other", "cups/file.txt": "other/e.txt", "cups/broken.txt": "none", "cups/loop.txt": "cups/loop.txt"} {
		if err := os.Symlink(filepath.Join(root, target), filepath.Join(root, link)); err != nil {
			t.Skip(err)
		}
	}
	got, err := evalGlob(t, loader.NewOSFileSystem(root), "", `[glob(["**/*.txt"]), subpackages(include = ["**"])]`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `[["a.txt", "d/b.txt", "file.txt", "link/e.txt"], ["sub"]]`; got != want {
		t.Errorf("found %s, want %s", got, want)
	}
}

func TestGlobRefusesEndlessLinks(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, "cups/BUILD", "cups/d/b.txt")
	if err := os.Symlink(filepath.Join(root, "cups"), filepath.Join(root, "cups/d/up")); err != nil {
		t.Skip(err)
	}
	// A pattern that does not need the link works.
	if got, err := evalGlob(t, loader.NewOSFileSystem(root), "", `glob(["d/*.txt"])`); err != nil || got != `["d/b.txt"]` {
		t.Errorf("found %s, %v; want d/b.txt", got, err)
	}
	if _, err := evalGlob(t, loader.NewOSFileSystem(root), "", `glob(["**"])`); err == nil || !strings.Contains(err.Error(), "contains it") {
		t.Errorf("error = %v, want one about the link", err)
	}
}

// Without a check, four links give a number of paths that doubles at each level.
func TestGlobRefusesLinksInACircle(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, "cups/BUILD", "cups/a/x.txt", "cups/b/y.txt")
	for link, target := range map[string]string{"a/l": "../b", "a/m": "../b", "b/l": "../a", "b/m": "../a"} {
		if err := os.Symlink(filepath.FromSlash(target), filepath.Join(root, "cups", link)); err != nil {
			t.Skip(err)
		}
	}
	if got, err := evalGlob(t, loader.NewOSFileSystem(root), "", `glob(["**"])`); err == nil || !strings.Contains(err.Error(), "contains it") {
		t.Errorf("found %s, %v; want an error about a link", got, err)
	}
	// Each link alone is fine.
	if got, err := evalGlob(t, loader.NewOSFileSystem(root), "", `glob(["a/l/*.txt"])`); err != nil || got != `["a/l/y.txt"]` {
		t.Errorf("found %s, %v; want a/l/y.txt", got, err)
	}
}

// A wrong root must not look like a package without files.
func TestGlobInMissingPackageIsAnError(t *testing.T) {
	if got, err := evalGlob(t, loader.NewOSFileSystem(t.TempDir()), "", `glob(["*"], allow_empty = True)`); err == nil || !strings.Contains(err.Error(), `package "cups"`) {
		t.Errorf("found %s, %v; want an error about the package", got, err)
	}
}

func TestGlobInAnotherRepository(t *testing.T) {
	files := loader.NewMemoryFileSystem()
	files.AddFile("/ext/glass/a.txt", nil)
	evaluator := eval.New(eval.Options{BzlLoader: loader.NewBzlFileLoader(files, "/w", loader.WithRepoMapping(map[string]string{"cups": "/ext"}))})
	result, err := evaluator.EvalBuild("@cups//glass:BUILD", []byte(`found = glob(["*"])`))
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Globals["found"].String(); got != `["a.txt"]` {
		t.Errorf("found %s, want a.txt", got)
	}
}

// listless is a file system of a caller that cannot list directories.
type listless struct{ *loader.MemoryFileSystem }

func (listless) ReadDir() {}

func TestGlobWithoutDirectoriesIsAnError(t *testing.T) {
	var _ loader.FileSystem = listless{}
	if _, ok := any(listless{}).(loader.DirReader); ok {
		t.Fatal("the test needs a file system that is not a DirReader")
	}
	if got, err := evalGlob(t, listless{loader.NewMemoryFileSystem()}, "/w", `glob(["*"], allow_empty = True)`); err == nil {
		t.Errorf("found %s, want an error", got)
	}
}

func TestMemoryFileSystemReadDir(t *testing.T) {
	files := loader.NewMemoryFileSystem()
	for _, name := range []string{"/w/b.txt", "/w/a/c.txt", "/w/a/d/e.txt", "/other/f.txt"} {
		files.AddFile(name, nil)
	}
	entries, err := files.ReadDir("/w")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != "a" || !entries[0].IsDir() || entries[1].Name() != "b.txt" || entries[1].IsDir() {
		t.Errorf("entries = %v, want the directory a and the file b.txt", entries)
	}
	if _, err := files.ReadDir("/none"); !os.IsNotExist(err) {
		t.Errorf("error = %v, want %v", err, fs.ErrNotExist)
	}
}
