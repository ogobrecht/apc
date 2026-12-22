package projectstate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestWindowsSnapshotSharing(t *testing.T) {
	const sharingViolation = syscall.Errno(32)
	dir := t.TempDir()
	first := initialize(t, dir)
	path := filepath.Join(dir, DirectoryName, StateFilename)
	pending := Records{Recovery: map[string]json.RawMessage{"downloads": json.RawMessage(pendingRecord)}}
	updated := Records{
		Recovery:  pending.Recovery,
		Ownership: map[string]json.RawMessage{"downloads": json.RawMessage(`true`)},
	}
	publish := func(records Records) error {
		return WithLock(t.Context(), dir, func(locked *Locked) error {
			return locked.Publish(records)
		})
	}
	if err := publish(pending); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("deny read sharing", func(t *testing.T) {
		holdSnapshot(t, path, 0)
		_, err := Read(dir)
		if !errors.Is(err, sharingViolation) || errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), StateFilename) {
			t.Fatalf("read = %v, want state file sharing violation distinct from missing state", err)
		}
		err = WithLock(t.Context(), dir, func(*Locked) error {
			t.Error("entered guarded callback with unreadable state")
			return nil
		})
		if !errors.Is(err, sharingViolation) {
			t.Fatalf("locked read = %v, want sharing violation", err)
		}
	})

	t.Run("deny delete sharing", func(t *testing.T) {
		holdSnapshot(t, path, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE)
		if _, err := Read(dir); err != nil {
			t.Fatalf("readable snapshot could not be opened: %v", err)
		}
		err := publish(updated)
		if !(errors.Is(err, sharingViolation) || errors.Is(err, os.ErrPermission)) || !strings.Contains(err.Error(), "publish") {
			t.Fatalf("publication = %v, want a sharing or permission error", err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != string(before) {
			t.Fatalf("snapshot changed during failed publication: %v", err)
		}
	})

	assertRecovery(t, dir, first.ID, "")
	if err := publish(updated); err != nil {
		t.Fatalf("publication after the handle closed: %v", err)
	}
	assertRecovery(t, dir, first.ID, "")
	if got, err := Read(dir); err != nil || string(got.Ownership["downloads"]) != "true" {
		t.Fatalf("state after retry = %+v, %v; want the new ownership record", got, err)
	}
}

func holdSnapshot(t *testing.T, path string, share uint32) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ, share, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.CloseHandle(handle); err != nil {
			t.Error(err)
		}
	})
}
