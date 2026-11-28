package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrNotInProject is returned by Discover when no .coon exists on the way up
// to the filesystem root. Its text is the spec-locked user message.
var ErrNotInProject = errors.New("not in a coon project (no .coon found walking up)")

// skipDirs are never descended into while looking for .coon.<app> files
// (plans/08-cli-config.md discovery rule 3).
var skipDirs = map[string]bool{
	".git":         true,
	".coon":        true,
	"node_modules": true,
	"dist":         true,
	"build":        true,
	"target":       true,
	".venv":        true,
}

// Discover walks up from cwd to the filesystem root and returns the first
// directory containing a .coon file — the project root. Inner projects shadow
// outer ones; there is no inheritance or merging.
func Discover(cwd string) (string, error) {
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", cwd, err)
	}
	for {
		if info, statErr := os.Stat(filepath.Join(dir, FileName)); statErr == nil && !info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNotInProject
		}
		dir = parent
	}
}

// ListAppFiles returns the .coon.<app> files reachable from cwd, sorted.
//
// Unless all is true, discovery is restricted to the cwd subtree: from the
// project root that is the whole tree, from a subdirectory only that subtree.
// all forces root-wide discovery. Directories in skipDirs, conflict files and
// every hidden file other than .coon* are skipped.
func ListAppFiles(root, cwd string, all bool) ([]string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve project root %s: %w", root, err)
	}
	start := rootAbs
	if !all {
		cwdAbs, err := filepath.Abs(cwd)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", cwd, err)
		}
		if !within(rootAbs, cwdAbs) {
			return nil, fmt.Errorf("%s is outside the project root %s", cwdAbs, rootAbs)
		}
		start = cwdAbs
	}

	var files []string
	err = filepath.WalkDir(start, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != start && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if _, ok := AppNameFromPath(path); !ok {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", start, err)
	}
	sort.Strings(files)
	return files, nil
}

// within reports whether path is root or lives under it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
