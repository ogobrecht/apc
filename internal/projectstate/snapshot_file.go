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

func openStateDir(project *os.Root, required bool) (*os.Root, error) {
	info, err := project.Lstat(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		if required {
			return nil, fmt.Errorf("state directory changed: %w", err)
		}
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New(".apc must be a directory entry in the project")
	}
	return openStateDirEntry(project, info)
}

func openStateDirEntry(project *os.Root, observed os.FileInfo) (*os.Root, error) {
	dir, err := project.OpenRoot(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("state directory changed: %w", err)
	}
	if err != nil {
		return nil, err
	}
	if err := checkStateDir(project, dir, observed); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func checkStateDir(project, dir *os.Root, observed os.FileInfo) error {
	if err := checkDirectoryEntry(project, dir, stateDir, observed); err != nil {
		return fmt.Errorf("state directory changed: %w", err)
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
	path := filepath.Join(dir.Name(), stateFile)
	published, err := readSnapshotFile(dir, stateFile)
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
