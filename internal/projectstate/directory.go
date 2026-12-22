package projectstate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// DirectoryName is the APC-managed directory in the config directory.
const DirectoryName = ".apc"

// OpenDirectory opens the APC-managed directory beneath project. It reports
// ErrMissing if create is false and the directory has not been created.
func OpenDirectory(project *os.Root, create bool) (*os.Root, error) {
	if create {
		// The generated config export may also be read by project workloads.
		if err := project.Mkdir(DirectoryName, 0o777); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	entry, err := project.Lstat(DirectoryName)
	if !create && errors.Is(err, os.ErrNotExist) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	return openManagedDirEntry(project, DirectoryName, entry)
}

// CheckDirectory verifies that the config directory and its APC-managed
// directory still identify the opened directories.
func CheckDirectory(project, dir *os.Root) error {
	if err := checkProjectDir(project); err != nil {
		return err
	}
	if err := checkDirectoryEntry(project, dir, DirectoryName, nil); err != nil {
		return fmt.Errorf("APC directory changed: %w", err)
	}
	return nil
}

func openProjectDir(path string) (*os.Root, error) {
	// Resolve aliases before opening the directory so cooperating callers
	// continue to use one lock. Keep the resolved path for displacement checks.
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	observed, err := os.Lstat(resolved)
	if err != nil {
		return nil, err
	}
	return openProjectDirEntry(resolved, observed)
}

func openProjectDirEntry(resolved string, observed os.FileInfo) (*os.Root, error) {
	dir, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, err
	}
	if err := checkProjectDir(dir); err != nil {
		dir.Close()
		return nil, err
	}
	info, err := dir.Stat(".")
	if err != nil || !os.SameFile(observed, info) {
		dir.Close()
		return nil, errors.New("config directory changed while opening")
	}
	return dir, nil
}

func checkProjectDir(dir *os.Root) error {
	entry, err := os.Lstat(dir.Name())
	if err != nil {
		return fmt.Errorf("config directory changed: %w", err)
	}
	info, err := dir.Stat(".")
	if err != nil {
		return err
	}
	if !entry.IsDir() || !os.SameFile(info, entry) {
		return errors.New("config directory changed")
	}
	return nil
}

func checkDirectoryEntry(project, dir *os.Root, name string, observed os.FileInfo) error {
	// Lstat rejects a symlink even when it points to the original directory.
	entry, err := project.Lstat(name)
	if err != nil {
		return err
	}
	info, err := dir.Stat(".")
	if err != nil {
		return err
	}
	if !entry.IsDir() || !os.SameFile(info, entry) || (observed != nil && !os.SameFile(info, observed)) {
		return fmt.Errorf("directory %q changed", name)
	}
	return nil
}

func openManagedDir(parent *os.Root, name string) (*os.Root, error) {
	if err := parent.Mkdir(name, 0o700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	entry, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	return openManagedDirEntry(parent, name, entry)
}

func openManagedDirEntry(parent *os.Root, name string, entry os.FileInfo) (*os.Root, error) {
	if !entry.IsDir() {
		return nil, fmt.Errorf("expected directory entry %q", name)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if err := checkDirectoryEntry(parent, dir, name, entry); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}
