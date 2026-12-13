package projectstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
)

const lifecycleDir = ".apc-lifecycle"

var errLifecycleIdentityChanged = errors.New("project identity changed while acquiring lifecycle lock")

// Lifecycle holds the per-account lifecycle lock for a project identity.
type Lifecycle struct {
	ID        string
	published bool
	configDir string
	home      string
	lock      *os.File
}

// HasIdentity reports whether the project had a published identity on entry.
func (l Lifecycle) HasIdentity() bool { return l.published }

// Initialize publishes the reserved identity after the caller has ruled out
// adoption. A cooperating state writer can win first, in which case preflight
// will be retried under the published identity's lifecycle lock.
func (l Lifecycle) Initialize(ctx context.Context) error {
	return WithLock(ctx, l.configDir, func(lock *Locked) error {
		snapshot, err := lock.initializeID(l.ID, (*os.Root).Rename)
		if err != nil {
			return err
		}
		if snapshot.ID != l.ID {
			return errLifecycleIdentityChanged
		}
		return nil
	})
}

// WithLifecycle serializes cooperating lifecycle operations from before
// preflight through the final mutation, including across copies of a project.
func WithLifecycle(ctx context.Context, configDir string, fn func(Lifecycle) error) error {
	account, err := user.Current()
	if err != nil {
		return fmt.Errorf("locate account home for lifecycle lock: %w", err)
	}
	return withLifecycle(ctx, account.HomeDir, configDir, fn)
}

func withLifecycle(ctx context.Context, home, configDir string, fn func(Lifecycle) error) error {
	withIdentityLock := func(observedID string) error {
		lifecycle := Lifecycle{ID: observedID, published: observedID != "", configDir: configDir, home: home}
		if !lifecycle.published {
			lifecycle.ID = newID()
		}
		return namedLifecycleLock(ctx, home, lifecycle.ID+".lock", func(file *os.File) error {
			lifecycle.lock = file
			current, err := Read(configDir)
			if err != nil && !errors.Is(err, ErrMissing) {
				return err
			}
			if current.ID != observedID {
				return errLifecycleIdentityChanged
			}
			return fn(lifecycle)
		})
	}
	for ctx.Err() == nil {
		snapshot, err := Read(configDir)
		switch {
		case errors.Is(err, ErrMissing):
			// Serialize first starts until there is an ID that can be used
			// by both the original directory and any copies.
			err = namedLifecycleLock(ctx, home, "initialize.lock", func(*os.File) error {
				snapshot, err := Read(configDir)
				if err != nil && !errors.Is(err, ErrMissing) {
					return err
				}
				return withIdentityLock(snapshot.ID)
			})
		case err == nil:
			err = withIdentityLock(snapshot.ID)
		}
		if !errors.Is(err, errLifecycleIdentityChanged) {
			return err
		}
	}
	return ctx.Err()
}

func namedLifecycleLock(ctx context.Context, home, name string, fn func(*os.File) error) error {
	file, err := acquireLifecycleLock(ctx, home, name)
	if err != nil {
		return fmt.Errorf("acquire lifecycle lock %q: %w", name, err)
	}
	defer file.Close()
	return fn(file)
}

func openLifecycleDir(home string, create bool) (*os.Root, *os.Root, error) {
	parent, err := os.OpenRoot(home)
	if err != nil {
		return nil, nil, err
	}
	dir, err := openLifecycleDirEntry(parent, create)
	if err != nil {
		parent.Close()
		return nil, nil, err
	}
	return parent, dir, nil
}

func openLifecycleDirEntry(parent *os.Root, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(lifecycleDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	entry, err := parent.Lstat(lifecycleDir)
	if err != nil {
		return nil, err
	}
	if !entry.IsDir() {
		return nil, errors.New("expected a lifecycle lock directory entry")
	}
	dir, err := parent.OpenRoot(lifecycleDir)
	if err != nil {
		return nil, err
	}
	if err := checkDirectoryEntry(parent, dir, lifecycleDir, entry); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func acquireLifecycleLock(ctx context.Context, home, name string) (*os.File, error) {
	parent, dir, err := openLifecycleDir(home, true)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	defer dir.Close()
	info, err := regularEntry(dir, name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := openNamedLockEntry(dir, name, info)
	if err != nil {
		return nil, err
	}
	check := func() error { return checkLifecycleLock(parent, dir, name, file) }
	wait, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	err = waitForLock(wait, file, check, nil)
	if err == nil {
		err = check()
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func checkLifecycleLock(parent, dir *os.Root, name string, file *os.File) error {
	if err := checkDirectoryEntry(parent, dir, lifecycleDir, nil); err != nil {
		return err
	}
	return checkLockFile(dir, name, file, nil)
}
