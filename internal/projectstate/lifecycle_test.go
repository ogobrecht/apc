package projectstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectAtHomeSharesAPCDirectoryWithLifecycle(t *testing.T) {
	for _, lifecycleFirst := range []bool{false, true} {
		name := "project first"
		if lifecycleFirst {
			name = "lifecycle first"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			ctx := WithLifecycleHome(t.Context(), home)
			lockLifecycle := func() {
				t.Helper()
				if err := WithLifecycle(ctx, "lock", func(Lifecycle) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if lifecycleFirst {
				lockLifecycle()
			}
			if err := WithLock(ctx, home, func(*Locked) error { return nil }); err != nil {
				t.Fatal(err)
			}
			lockLifecycle()
		})
	}
}

func TestLifecycleLockCoordinatesPodNamesAcrossProcesses(t *testing.T) {
	home := t.TempDir()
	const podName = "demo"
	owner := startPeer(t, "lifecycle-hold", podName, home)
	owner.goAhead(t)
	owner.ready(t)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := withLifecycle(ctx, home, podName, func(Lifecycle) error {
		t.Error("second invocation entered while the first held the pod lock")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for pod lifecycle lock: %v", err)
	}
	if err := withLifecycle(t.Context(), home, "other", func(Lifecycle) error { return nil }); err != nil {
		t.Fatalf("locking a different pod: %v", err)
	}
	owner.goAhead(t)
	owner.wait(t)

	if err := withLifecycle(t.Context(), home, podName, func(Lifecycle) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".apc", podName, "pod.lock")); err != nil {
		t.Fatal(err)
	}
}
