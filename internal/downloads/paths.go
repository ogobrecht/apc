package downloads

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// openParent walks from the volume root, rejecting aliases and symlinks in
// every component. Mutations use the returned directory handle.
func openParent(path string, create bool) (*os.Root, error) {
	volume := filepath.VolumeName(path)
	anchor := volume + string(filepath.Separator)
	if runtime.GOOS == "windows" {
		if strings.HasPrefix(volume, `\\?\`) || strings.HasPrefix(volume, `\\.\`) {
			return nil, errors.New("unsafe download path: Windows device namespace")
		}
		for component := range strings.SplitSeq(strings.TrimPrefix(path, anchor), string(filepath.Separator)) {
			if strings.Contains(component, ":") || strings.TrimRight(component, ". ") != component {
				return nil, fmt.Errorf("unsafe download path component %q", component)
			}
		}
	}
	root, err := os.OpenRoot(anchor)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(path)
	for component := range strings.SplitSeq(strings.TrimPrefix(parent, anchor), string(filepath.Separator)) {
		if component == "" {
			continue
		}
		child, err := openChild(root, component, create)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = child
	}
	return root, nil
}

// openChild checks the directory entry before opening it and verifies that the
// opened handle and the current entry still identify the checked directory.
func openChild(root *os.Root, name string, create bool) (*os.Root, error) {
	before, err := exactEntry(root, name)
	if errors.Is(err, os.ErrNotExist) && create {
		if err := root.Mkdir(name, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		before, err = exactEntry(root, name)
	}
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("unsafe parent %q: expected a directory entry", name)
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil {
		child.Close()
		return nil, err
	}
	current, err := exactEntry(root, name)
	if err != nil {
		child.Close()
		return nil, err
	}
	if !current.IsDir() || !os.SameFile(before, opened) || !os.SameFile(opened, current) {
		child.Close()
		return nil, fmt.Errorf("parent %q changed while opening", name)
	}
	return child, nil
}

func exactEntry(dir *os.Root, name string) (os.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	// Lstat alone accepts case, normalization and short-name aliases on
	// some filesystems. Require the directory's spelling of the entry.
	file, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	for {
		names, err := file.Readdirnames(128)
		if slices.Contains(names, name) {
			return info, nil
		}
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("unsafe path %q: aliases a directory entry", name)
		}
		if err != nil {
			return nil, err
		}
	}
}

func parentIdentity(dir *os.Root) (string, error) {
	file, err := dir.Open(".")
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	id, _, err := identify(file, info)
	return id, err
}

func verifyParent(path string, dir *os.Root) error {
	current, err := openParent(path, false)
	if err != nil {
		return fmt.Errorf("recheck target parent: %w", err)
	}
	defer current.Close()
	before, err := dir.Stat(".")
	if err != nil {
		return err
	}
	after, err := current.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) {
		return errors.New("target parent changed")
	}
	return nil
}
