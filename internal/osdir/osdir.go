// Package osdir lists directories of the operating system the way glob() needs.
package osdir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Read lists a directory. An entry for a link has the type of its target, and a
// link without a target is left out. A link to a directory that contains it is
// an error, because a recursive walk would not end.
func Read(dir string) ([]fs.DirEntry, error) {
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
		link := filepath.Join(dir, entry.Name())
		info, err := os.Stat(link)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			if err := checkLink(dir, link); err != nil {
				return nil, err
			}
		}
		kept = append(kept, target{FileInfo: info, name: entry.Name()})
	}
	return kept, nil
}

func checkLink(dir, link string) error {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	realTarget, err := filepath.EvalSymlinks(link)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(realTarget, realDir)
	if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("the link %s points to a directory that contains it", link)
	}
	return nil
}

// target is the entry of a link with the type of its target.
type target struct {
	fs.FileInfo
	name string
}

func (t target) Name() string               { return t.name }
func (t target) Type() fs.FileMode          { return t.Mode().Type() }
func (t target) Info() (fs.FileInfo, error) { return t.FileInfo, nil }
