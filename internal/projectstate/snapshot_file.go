package projectstate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

var errSnapshotChanged = errors.New("snapshot changed while opening")
var errHardLinkedStateFile = errors.New("hard links to project state files are unsupported")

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
		return fmt.Errorf("state directory changed: %w", err)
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
		return nil, errors.New("state directory changed while opening")
	}
	return dir, nil
}

func checkProjectDir(dir *os.Root) error {
	entry, err := os.Lstat(dir.Name())
	if err != nil {
		return fmt.Errorf("state directory changed: %w", err)
	}
	info, err := dir.Stat(".")
	if err != nil {
		return err
	}
	if !entry.IsDir() || !os.SameFile(info, entry) {
		return errors.New("state directory changed")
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

type snapshotFile struct {
	info os.FileInfo
	data []byte
}

// sameFileAndBytes compares the contents and file identity of two observations.
func (s *snapshotFile) sameFileAndBytes(other *snapshotFile) bool {
	if s == nil || other == nil {
		return s == other
	}
	return os.SameFile(s.info, other.info) && bytes.Equal(s.data, other.data)
}

func loadSnapshot(dir *os.Root) (Snapshot, *snapshotFile, error) {
	path := filepath.Join(dir.Name(), StateFilename)
	published, err := readSnapshotFile(dir, StateFilename)
	if err != nil {
		return Snapshot{}, nil, stateError(path, err)
	}
	snapshot, err := decodeSnapshot(published.data)
	if err != nil {
		return Snapshot{}, nil, stateError(path, err)
	}
	return snapshot, published, nil
}

func readSnapshotFile(dir *os.Root, name string) (*snapshotFile, error) {
	return readSnapshotFileWith(dir, name, readSnapshotEntry)
}

func readSnapshotFileWith(dir *os.Root, name string, open func(*os.Root, string, os.FileInfo) (*snapshotFile, error)) (*snapshotFile, error) {
	// Several publications can race with the read. VirtioFS can report a
	// transient missing entry while opening a snapshot during replacement.
	const attempts = 5
	var lastErr error
	for attempt := range attempts {
		entry, err := regularEntry(dir, name)
		if attempt == 0 && errors.Is(err, os.ErrNotExist) {
			return nil, ErrMissing
		}
		if err == nil {
			snapshot, openErr := open(dir, name, entry)
			if openErr == nil {
				return snapshot, nil
			}
			err = openErr
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errSnapshotChanged) {
			return nil, err
		}
		lastErr = err
	}
	// This read already observed a snapshot. Preserve the underlying error
	// so callers cannot interpret disappearance as uninitialized state.
	return nil, lastErr
}

func readSnapshotEntry(dir *os.Root, name string, entry os.FileInfo) (*snapshotFile, error) {
	file, err := dir.OpenFile(name, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkOpenedSnapshot(file, info); err != nil {
		return nil, err
	}
	// OpenFile can follow an in-root symlink introduced after inspection.
	// Require a regular current entry and match either generation so readers
	// can still use a complete old snapshot during ordinary publication.
	current, err := regularEntry(dir, name)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(entry, info) && !os.SameFile(current, info) {
		return nil, errSnapshotChanged
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	return &snapshotFile{info: info, data: data}, nil
}

func regularEntry(dir *os.Root, name string) (os.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	return info, nil
}

func checkOpenedSnapshot(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular file")
	}
	links, err := linkCount(file, info)
	if err != nil {
		return err
	}
	// Zero links is valid: a reader may hold the old snapshot after replacement.
	if links > 1 {
		return errHardLinkedStateFile
	}
	return nil
}
