package projectstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	lockFile     = "state.lock"
	lockTimeout  = 10 * time.Second
	lockInterval = 20 * time.Millisecond
)

// WithLock locks the project's state, validates its latest snapshot if present,
// and runs fn. The acquisition timeout is shortened by any earlier context
// deadline. The callback holds the lock until it returns, even if ctx is
// cancelled. The lock file stays in place so waiters always lock the same file.
func WithLock(ctx context.Context, configDir string, fn func(*Locked) error) error {
	return withLock(ctx, configDir, nil, fn)
}

func withLock(ctx context.Context, configDir string, onContention func(), fn func(*Locked) error) error {
	path := filepath.Join(configDir, stateDir, lockFile)
	waitCtx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	if err := waitCtx.Err(); err != nil {
		return lockError(path, err)
	}

	project, err := os.OpenRoot(configDir)
	if err != nil {
		return lockError(path, err)
	}
	defer project.Close()
	if err := project.Mkdir(stateDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return lockError(path, err)
	}
	dir, err := openStateDir(project, true)
	if err != nil {
		return lockError(path, err)
	}
	defer dir.Close()
	entry, err := regularEntry(dir, lockFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return lockError(path, err)
	}
	file, err := openLockEntry(dir, entry)
	if err != nil {
		return lockError(path, err)
	}
	defer file.Close() // Closing this handle releases the OS lock on all supported platforms.
	locked := &Locked{ctx: ctx, project: project, dir: dir, lock: file}
	if err := locked.waitForLock(waitCtx, onContention); err != nil {
		return lockError(path, err)
	}
	if _, err := locked.Read(); err != nil && !errors.Is(err, ErrMissing) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return lockError(path, err)
	}
	return fn(locked)
}

func openLockEntry(dir *os.Root, entry os.FileInfo) (*os.File, error) {
	return openNamedLockEntry(dir, lockFile, entry)
}

func openNamedLockEntry(dir *os.Root, name string, entry os.FileInfo) (*os.File, error) {
	const flags = os.O_RDWR | nonblock
	if entry == nil {
		// Exclusive creation cannot follow a symlink introduced after Lstat.
		file, err := dir.OpenFile(name, flags|os.O_CREATE|os.O_EXCL, 0o600)
		if !errors.Is(err, os.ErrExist) {
			return file, err
		}
		// A competing initializer may have created the same lock.
		entry, err = regularEntry(dir, name)
		if err != nil {
			return nil, err
		}
	}
	file, err := dir.OpenFile(name, flags, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("lock file changed: %w", err)
	}
	if err != nil {
		return nil, err
	}
	if err := checkLockFile(dir, name, file, entry); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func (l *Locked) checkLock() error {
	if err := checkStateDir(l.project, l.dir, nil); err != nil {
		return err
	}
	return checkLockFile(l.dir, lockFile, l.lock, nil)
}

func checkLockFile(dir *os.Root, name string, file *os.File, observed os.FileInfo) error {
	entry, err := dir.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lock file changed: %w", err)
	}
	if err != nil {
		return err
	}
	return checkLockEntry(file, entry, observed)
}

func checkLockEntry(file *os.File, entry, observed os.FileInfo) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !entry.Mode().IsRegular() || !os.SameFile(info, entry) ||
		(observed != nil && !os.SameFile(info, observed)) {
		return errors.New("lock file changed")
	}
	links, err := linkCount(file, info)
	if err != nil {
		return err
	}
	switch {
	case links == 0:
		// The lock may have been unlinked since Lstat captured the entry.
		return errors.New("lock file changed: file was unlinked")
	case links > 1:
		return errHardLinkedStateFile
	default:
		return nil
	}
}

func (l *Locked) waitForLock(ctx context.Context, onContention func()) error {
	return waitForLock(ctx, l.lock, l.checkLock, onContention)
}

func waitForLock(ctx context.Context, file *os.File, check func() error, onContention func()) error {
	ticker := time.NewTicker(lockInterval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		acquired, err := tryLock(file)
		if err != nil {
			return err
		}
		if acquired {
			return ctx.Err()
		}
		if onContention != nil {
			onContention()
			onContention = nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func lockError(path string, err error) error {
	return fmt.Errorf("lock project state %q: %w", path, err)
}
