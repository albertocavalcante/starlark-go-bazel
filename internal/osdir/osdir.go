// Package osdir lists directories of the operating system the way glob() needs.
package osdir

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Read lists a directory. An entry for a link has the type of its target, and a
// link that cannot be resolved is left out. It is an error to read a link to a
// directory that contains the link, because a recursive walk would not end.
func Read(dir string) ([]fs.DirEntry, error) {
	if info, err := os.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if err := checkLink(dir); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	kept := entries[:0]
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink == 0 {
			kept = append(kept, entry)
			continue
		}
		// This fails for a missing target and for a link to itself.
		if info, err := os.Stat(filepath.Join(dir, entry.Name())); err == nil {
			kept = append(kept, target{FileInfo: info, name: entry.Name()})
		}
	}
	return kept, nil
}

// checkLink fails if the link leads back to a directory on its own path. That
// path can go through other links, so that two links cannot form a circle.
func checkLink(link string) error {
	// A relative path would hide the directories above the working directory.
	link, err := filepath.Abs(link)
	if err != nil {
		return err
	}
	end, err := os.Stat(link)
	if err != nil {
		return err
	}
	for dir := filepath.Dir(link); ; dir = filepath.Dir(dir) {
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return err
		}
		inside, err := isInside(realDir, end)
		if err != nil {
			return err
		}
		if inside {
			return fmt.Errorf("the link %s points to a directory that contains it", link)
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// isInside reports whether dir, a path without links, is the directory end or is
// below it. It compares files and not names, because a file system can ignore case.
func isInside(dir string, end fs.FileInfo) (bool, error) {
	for {
		info, err := os.Stat(dir)
		if err != nil {
			return false, err
		}
		if os.SameFile(info, end) {
			return true, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}

// target is the entry of a link with the type of its target.
type target struct {
	fs.FileInfo
	name string
}

func (t target) Name() string               { return t.name }
func (t target) Type() fs.FileMode          { return t.Mode().Type() }
func (t target) Info() (fs.FileInfo, error) { return t.FileInfo, nil }
