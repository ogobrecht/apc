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
	dir, err := openStateDir(project, true)
	if err != nil {
		return lockError(path, err)
	}
	defer dir.Close()
	if err := checkRegular(dir, lockFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return lockError(path, err)
	}
	file, err := dir.OpenFile(lockFile, os.O_RDWR|os.O_CREATE|nonblock, 0o600)
	if err != nil {
		return lockError(path, err)
	}
	defer file.Close() // Closing this handle releases the OS lock on all supported platforms.
	info, err := file.Stat()
	if err != nil {
		return lockError(path, err)
	}
	if err := checkOpenedFile(file, info); err != nil {
		return lockError(path, err)
	}
	if err := waitForLock(waitCtx, file); err != nil {
		return lockError(path, err)
	}
	locked := &Locked{ctx: ctx, project: project, dir: dir, lock: file}
	if err := locked.checkLock(); err != nil {
		return lockError(path, err)
	}
	if _, _, err := read(dir); err != nil && !errors.Is(err, ErrMissing) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return lockError(path, err)
	}
	return fn(locked)
}

func (l *Locked) checkLock() error {
	entry, err := l.project.Lstat(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("state directory changed: %w", err)
	}
	if err != nil {
		return err
	}
	info, err := l.dir.Stat(".")
	if err != nil {
		return err
	}
	if !entry.IsDir() || !os.SameFile(info, entry) {
		return errors.New("state directory changed")
	}
	return checkLockFile(l.dir, l.lock)
}

func checkLockFile(dir *os.Root, file *os.File) error {
	entry, err := dir.Lstat(lockFile)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lock file changed: %w", err)
	}
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !entry.Mode().IsRegular() || !os.SameFile(info, entry) {
		return errors.New("lock file changed")
	}
	return checkOpenedFile(file, info)
}

func waitForLock(ctx context.Context, file *os.File) error {
	ticker := time.NewTicker(lockInterval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		acquired, err := tryLock(file)
		if err != nil {
			return err
		}
		if acquired {
			return ctx.Err()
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
