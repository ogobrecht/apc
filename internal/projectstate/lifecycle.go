package projectstate

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"

	"github.com/ogobrecht/apc/internal/names"
)

const lifecycleDir = ".apc"
const podLockFile = "pod.lock"

// Lifecycle holds the per-account lifecycle lock for a configured pod name.
type Lifecycle struct {
	check func() error
	dir   *os.Root
}

type lifecycleHomeKey struct{}

// WithLifecycleHome supplies a home directory for lifecycle operations in ctx.
// Callers exercising a workflow in isolation can use a temporary directory.
func WithLifecycleHome(ctx context.Context, home string) context.Context {
	return context.WithValue(ctx, lifecycleHomeKey{}, home)
}

// WithLifecycle serializes cooperating commands for a pod name, including
// commands using different config directories.
func WithLifecycle(ctx context.Context, podName string, fn func(Lifecycle) error) error {
	if home, ok := ctx.Value(lifecycleHomeKey{}).(string); ok {
		return withLifecycle(ctx, home, podName, fn)
	}
	account, err := user.Current()
	if err != nil {
		return fmt.Errorf("locate account home for lifecycle lock: %w", err)
	}
	return withLifecycle(ctx, account.HomeDir, podName, fn)
}

func withLifecycle(ctx context.Context, home, podName string, fn func(Lifecycle) error) error {
	if !names.MatchesProjectNamePattern(podName) {
		return fmt.Errorf("invalid pod name for lifecycle lock: %q", podName)
	}
	entryName := podName
	if !filepath.IsLocal(entryName) {
		// Windows reserves device names such as con and nul.
		entryName = "." + entryName
	}
	err := withPodLock(ctx, home, entryName, fn)
	if err != nil {
		return fmt.Errorf("pod lifecycle %q: %w", podName, err)
	}
	return nil
}

func withPodLock(ctx context.Context, home, entryName string, fn func(Lifecycle) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parent, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer parent.Close()
	base, err := openManagedDir(parent, lifecycleDir)
	if err != nil {
		return err
	}
	defer base.Close()
	dir, err := openManagedDir(base, entryName)
	if err != nil {
		return err
	}
	defer dir.Close()

	entry, err := regularEntry(dir, podLockFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := openNamedLockEntry(dir, podLockFile, entry)
	if err != nil {
		return err
	}
	defer file.Close()
	check := func() error {
		if err := checkDirectoryEntry(parent, base, lifecycleDir, nil); err != nil {
			return err
		}
		if err := checkDirectoryEntry(base, dir, entryName, nil); err != nil {
			return err
		}
		return checkLockFile(dir, podLockFile, file, nil)
	}
	wait, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	if err := waitForLock(wait, file, check, nil); err != nil {
		return fmt.Errorf("acquire lifecycle lock: %w", err)
	}
	if err := check(); err != nil {
		return err
	}
	return fn(Lifecycle{dir: dir, check: check})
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
