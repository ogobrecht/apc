package projectstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLifecycleLockCoordinatesProjectCopiesAcrossProcesses(t *testing.T) {
	home, original, copied := t.TempDir(), t.TempDir(), t.TempDir()
	var id string
	if err := withLifecycle(t.Context(), home, original, func(lifecycle Lifecycle) error {
		if lifecycle.HasIdentity() {
			t.Fatal("new project already had an identity")
		}
		id = lifecycle.ID
		return lifecycle.Initialize(t.Context())
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(original, stateDir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(copied, stateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, stateDir, stateFile), data, 0o600); err != nil {
		t.Fatal(err)
	}

	owner := startPeer(t, "lifecycle-hold", original, home)
	owner.goAhead(t)
	owner.ready(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err = withLifecycle(ctx, home, copied, func(Lifecycle) error {
		t.Error("copied project entered preflight while the original held the lock")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for copied project's lifecycle lock: %v", err)
	}
	owner.goAhead(t)
	owner.wait(t)

	if err := withLifecycle(t.Context(), home, copied, func(lifecycle Lifecycle) error {
		if !lifecycle.HasIdentity() || lifecycle.ID != id {
			t.Errorf("copied identity = %q, want %q", lifecycle.ID, id)
		}
		return WithLock(t.Context(), copied, func(*Locked) error { return nil })
	}); err != nil {
		t.Fatal(err)
	}
}
