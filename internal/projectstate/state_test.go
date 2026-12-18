package projectstate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestIdentityPersistsAcrossMove(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(project, "apc.toml"), "same configuration")

	if _, err := Read(project); !errors.Is(err, ErrMissing) {
		t.Fatalf("read returned %v, want missing state", err)
	}
	if _, err := os.Lstat(filepath.Join(project, ".apc")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read touched the state directory: %v", err)
	}

	firstWriter := startPeer(t, "update", project, "before-move")
	firstWriter.goAhead(t)
	firstWriter.wait(t)
	recoveryWriter := startPeer(t, "probe-hold-recovery", project, "downloads")
	recoveryWriter.ready(t)
	recoveryWriter.goAhead(t)
	recoveryWriter.wait(t)
	first, err := Read(project)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile("^[0-9a-f]{32}$").MatchString(first.ID) {
		t.Fatalf("invalid project ID %q", first.ID)
	}
	moved := filepath.Join(dir, "moved")
	if err := os.Rename(project, moved); err != nil {
		t.Fatal(err)
	}
	movedWriter := startPeer(t, "update", moved, "after-move")
	movedWriter.goAhead(t)
	movedWriter.wait(t)
	got, err := Read(moved)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != first.ID || !equalRecord(got.Recovery["downloads"], json.RawMessage(pendingRecord)) {
		t.Fatalf("moved project lost its identity or pending recovery record: %+v", got)
	}
	for _, key := range []string{"before-move", "after-move"} {
		if want := `"` + first.ID + `"`; string(got.Ownership[key]) != want {
			t.Errorf("ownership record %q after move = %s, want %s", key, got.Ownership[key], want)
		}
	}
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(project, "apc.toml"), "same configuration")
	freshWriter := startPeer(t, "update", project, "fresh")
	freshWriter.goAhead(t)
	freshWriter.wait(t)
	fresh, err := Read(project)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ID == first.ID || len(fresh.Ownership) != 1 || string(fresh.Ownership["fresh"]) != `"`+fresh.ID+`"` || len(fresh.Recovery) != 0 {
		t.Fatalf("fresh project did not get independent state: %+v", fresh)
	}
}

func initialize(t *testing.T, dir string) Snapshot {
	t.Helper()
	var snapshot Snapshot
	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		var err error
		snapshot, err = locked.Initialize()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPublishIndentsState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateDir, stateFile)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, `{"version":1,"project_id":"0123456789abcdef0123456789abcdef","recovery":{"downloads":{"phase":"pending"}}}`)

	if err := WithLock(t.Context(), dir, func(locked *Locked) error {
		snapshot, err := locked.Read()
		if err != nil {
			return err
		}
		return locked.Publish(snapshot.Records)
	}); err != nil {
		t.Fatal(err)
	}

	const want = `{
  "version": 1,
  "project_id": "0123456789abcdef0123456789abcdef",
  "recovery": {
    "downloads": {
      "phase": "pending"
    }
  }
}
`
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("published state = %s\nwant:\n%s", data, want)
	}
}

func TestInvalidStateIsPreserved(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for _, tt := range []struct {
		name, data, diagnostic string
	}{
		{"broken JSON", "{", "malformed state"},
		{"invalid encoding", "{\"version\":1,\"\xff\":null}", "malformed state"},
		{"trailing data", "{}{}", "malformed state"},
		{"no version", "{}", "version must be an integer"},
		{"null version", `{"version":null}`, "version must be an integer"},
		{"quoted version", `{"version":"1"}`, "version must be an integer"},
		{"fractional version", `{"version":1.0}`, "version must be an integer"},
		{"older version", `{"version":0}`, "unsupported state version 0 (this APC supports version 1)"},
		{"older version outside integer range", `{"version":-9223372036854775809}`, "unsupported state version -9223372036854775809 (this APC supports version 1)"},
		{"future version", `{"version":2,"future_field":{"data":true}}`, "unsupported state version 2; a newer APC may be needed"},
		{"future version outside integer range", `{"version":9223372036854775808}`, "unsupported state version 9223372036854775808; a newer APC may be needed"},
		{"missing ID", `{"version":1}`, "project_id"},
		{"uppercase ID", `{"version":1,"project_id":"0123456789abcdef0123456789ABCDEF"}`, "project_id"},
		{"duplicate ID", `{"version":1,"project_id":"` + id + `","project_id":"` + id + `"}`, "repeated field"},
		{"unknown field", `{"version":1,"project_id":"` + id + `","future_record":true}`, "unexpected field"},
		{"invalid records", `{"version":1,"project_id":"` + id + `","ownership":[]}`, "ownership must be an object"},
		{"null records", `{"version":1,"project_id":"` + id + `","recovery":null}`, "recovery must be an object"},
		{"duplicate records", `{"version":1,"project_id":"` + id + `","recovery":{"downloads":{},"downloads":{}}}`, "recovery must be an object with unique keys"},
		{"unpaired surrogate field", `{"version":1,"project_id":"` + id + `","\ud800":{}}`, "field name contains an unpaired Unicode surrogate"},
		{"unpaired high surrogate record key", `{"version":1,"project_id":"` + id + `","ownership":{"\ud800":{}}}`, "field name contains an unpaired Unicode surrogate"},
		{"unpaired low surrogate record key", `{"version":1,"project_id":"` + id + `","recovery":{"\udc00":{}}}`, "field name contains an unpaired Unicode surrogate"},
		{"invalid surrogate pair record key", `{"version":1,"project_id":"` + id + `","recovery":{"\ud800\ud800":{}}}`, "field name contains an unpaired Unicode surrogate"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, stateDir, stateFile)
			if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, path, tt.data)
			_, err := Read(dir)
			assertStateDiagnostic(t, err, tt.diagnostic)
			err = WithLock(t.Context(), dir, func(*Locked) error {
				t.Error("attempted operation with invalid state")
				return nil
			})
			assertStateDiagnostic(t, err, tt.diagnostic)
			if data, err := os.ReadFile(path); err != nil || string(data) != tt.data {
				t.Fatalf("invalid state changed: %q, %v", data, err)
			}
		})
	}
}

func TestReadUnicodeRecordKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateDir, stateFile)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, `{"version":1,"project_id":"0123456789abcdef0123456789abcdef",
		"recovery":{"\uD83D\uDE00":true,"\ufffd":false,"\\ud800":null,"�":true}}`)
	// Escaped and literal forms of the same valid key still count as duplicates.
	_, err := Read(dir)
	assertStateDiagnostic(t, err, "repeated field name")
	writeFile(t, path, `{"version":1,"project_id":"0123456789abcdef0123456789abcdef",
		"recovery":{"\uD83D\uDE00\ufffd":true,"\ufffd":false,"\\ud800�":null}}`)
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"😀�": "true", "�": "false", `\ud800�`: "null"} {
		if value := string(got.Recovery[key]); value != want {
			t.Errorf("recovery[%q] = %q, want %q", key, value, want)
		}
	}
}

func TestUnreadableStateIsDistinctFromMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix file permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, stateDir, stateFile)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "{}")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("filesystem or process permits reading the file despite mode 000")
	}
	_, err := Read(dir)
	if !errors.Is(err, os.ErrPermission) || errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), stateFile) {
		t.Fatalf("got %v, want state file permission error", err)
	}
}

func TestStatePathMustBeRegularAndUnaliased(t *testing.T) {
	for _, name := range []string{"directory", "dangling symlink", "hard link"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, stateDir), 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, stateDir, stateFile)
			diagnostic := "expected a regular file"
			switch name {
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			case "dangling symlink":
				if err := os.Symlink(filepath.Join(dir, "absent"), path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			case "hard link":
				original := filepath.Join(dir, "original")
				writeFile(t, original, "preserve me")
				if err := os.Link(original, path); err != nil {
					t.Skipf("hard link unavailable: %v", err)
				}
				diagnostic = "hard links to project state files are unsupported"
			}
			_, err := Read(dir)
			assertStateDiagnostic(t, err, diagnostic)
			err = WithLock(t.Context(), dir, func(*Locked) error {
				t.Error("attempted operation through an invalid state path")
				return nil
			})
			assertStateDiagnostic(t, err, diagnostic)
			if _, err := os.Lstat(path); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("state directory symlink", func(t *testing.T) {
		dir, target := t.TempDir(), t.TempDir()
		if err := os.Symlink(target, filepath.Join(dir, stateDir)); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		_, err := Read(dir)
		assertStateDiagnostic(t, err, ".apc must be a directory entry")
		err = WithLock(t.Context(), dir, func(*Locked) error {
			t.Error("attempted operation through a state directory symlink")
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), ".apc must be a directory entry") {
			t.Fatalf("unexpected lock error: %v", err)
		}
		if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
			t.Fatalf("target changed: %v, %v", entries, err)
		}
	})
}

func TestOpenLockDoesNotCreateThroughSymlink(t *testing.T) {
	for _, name := range []string{"missing lock", "existing lock"} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir()
			dir, err := os.OpenRoot(path)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()

			var entry os.FileInfo
			if name == "existing lock" {
				writeFile(t, filepath.Join(path, lockFile), "")
				entry, err = regularEntry(dir, lockFile)
				if err != nil {
					t.Fatal(err)
				}
				if err := dir.Remove(lockFile); err != nil {
					t.Fatal(err)
				}
			}

			const target = "unrelated"
			if err := os.Symlink(target, filepath.Join(path, lockFile)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
			file, err := openLockEntry(dir, entry)
			if file != nil {
				file.Close()
			}
			if _, err := dir.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("opening the lock changed the symlink target: %v", err)
			}
			if err == nil {
				t.Fatal("opened a lock through a dangling symlink")
			}
		})
	}
}

func TestOpenLockUsesConcurrentCreation(t *testing.T) {
	path := t.TempDir()
	dir, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()

	writeFile(t, filepath.Join(path, lockFile), "")
	entry, err := regularEntry(dir, lockFile)
	if err != nil {
		t.Fatal(err)
	}
	file, err := openLockEntry(dir, nil) // The waiter previously observed a missing entry.
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(info, entry) {
		t.Fatal("opened a different lock file")
	}
}

func TestLockCheckRejectsUnlinkAfterInspection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix unlink semantics for an open file")
	}
	path := filepath.Join(t.TempDir(), lockFile)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	entry, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := checkLockEntry(file, entry, nil); err == nil || !strings.Contains(err.Error(), "lock file changed") {
		t.Fatalf("lock check after unlink = %v, want a changed lock error", err)
	}
}

func TestOpenLockRejectsReplacementAfterInspection(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()

	writeFile(t, filepath.Join(dir.Name(), lockFile), "original")
	entry, err := regularEntry(dir, lockFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.Rename(lockFile, "displaced.lock"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir.Name(), lockFile), "replacement")

	file, err := openLockEntry(dir, entry)
	if file != nil {
		file.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "lock file changed") {
		t.Fatalf("opening replaced lock = %v, want lock file changed", err)
	}
}

func TestReadRejectsSnapshotSymlinkIntroducedAfterInspection(t *testing.T) {
	dir := t.TempDir()
	snapshot := initialize(t, dir)
	root, err := os.OpenRoot(filepath.Join(dir, stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	entry, err := regularEntry(root, stateFile)
	if err != nil {
		t.Fatal(err)
	}
	const displaced = "displaced.json"
	if err := root.Rename(stateFile, displaced); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(displaced, filepath.Join(root.Name(), stateFile)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if got, err := readSnapshotEntry(root, stateFile, entry); got != nil || err == nil || !strings.Contains(err.Error(), "expected a regular file") {
		t.Fatalf("read snapshot through symlink after inspection: %v, %v", got, err)
	}
	data, err := root.ReadFile(displaced)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err := decodeSnapshot(data)
	if err != nil || preserved.ID != snapshot.ID {
		t.Fatalf("displaced snapshot changed: %s, %v", data, err)
	}
}

func TestReadRetriesTransientSnapshotOpenFailures(t *testing.T) {
	dir := t.TempDir()
	first := initialize(t, dir)
	root, err := os.OpenRoot(filepath.Join(dir, stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	misses := 0
	snapshot, err := readSnapshotFileWith(root, stateFile, func(root *os.Root, name string, entry os.FileInfo) (*snapshotFile, error) {
		if misses < 2 {
			misses++
			return nil, &os.PathError{Op: "openat", Path: name, Err: os.ErrNotExist}
		}
		return readSnapshotEntry(root, name, entry)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeSnapshot(snapshot.data)
	if err != nil || got.ID != first.ID {
		t.Fatalf("read = %q, %v; want %q", got.ID, err, first.ID)
	}

	snapshot, err = readSnapshotFileWith(root, stateFile, func(root *os.Root, name string, entry os.FileInfo) (*snapshotFile, error) {
		if err := root.Remove(name); err != nil {
			return nil, err
		}
		return readSnapshotEntry(root, name, entry)
	})
	if snapshot != nil || !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrMissing) {
		t.Fatalf("read after the observed snapshot disappeared = %v, %v; want a file-not-found error distinct from missing state", snapshot, err)
	}
}

func TestOpenStateDirDistinguishesDisappearanceFromMissing(t *testing.T) {
	project, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer project.Close()
	if _, err := Read(project.Name()); !errors.Is(err, ErrMissing) {
		t.Fatalf("read without a state directory = %v, want missing state", err)
	}

	if err := project.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const displaced = stateDir + ".displaced"
	if err := project.Rename(stateDir, displaced); err != nil {
		t.Fatal(err)
	}
	dir, err := openStateDir(project, true)
	if dir != nil {
		dir.Close()
	}
	if err == nil || errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "state directory changed") {
		t.Fatalf("open after lock setup = %v, want state directory changed", err)
	}
}

func TestOpenStateDirRejectsReplacementAfterInspection(t *testing.T) {
	for _, replacement := range []string{"directory", "symlink to original"} {
		t.Run(replacement, func(t *testing.T) {
			dir := t.TempDir()
			initialize(t, dir)
			project, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer project.Close()
			observed, err := project.Lstat(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			displaced := stateDir + ".old"
			if err := project.Rename(stateDir, displaced); err != nil {
				t.Fatal(err)
			}
			if replacement == "directory" {
				if err := project.Mkdir(stateDir, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(displaced, filepath.Join(dir, stateDir)); err != nil {
				t.Skipf("directory symlink unavailable: %v", err)
			}

			opened, err := openStateDirEntry(project, observed)
			if opened != nil {
				opened.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "state directory changed") {
				t.Fatalf("opening replaced state directory = %v, want state directory changed", err)
			}
		})
	}
}

func TestFailedPublicationPreservesSnapshot(t *testing.T) {
	dir := t.TempDir()
	first := initialize(t, dir)
	path := filepath.Join(dir, stateDir, stateFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = WithLock(t.Context(), dir, func(locked *Locked) error {
		if err := locked.Publish(Records{Recovery: map[string]json.RawMessage{"downloads": []byte("{")}}); err == nil {
			t.Error("published invalid records")
		}
		return locked.publish(Records{}, func(*os.Root, string, string) error {
			return os.ErrPermission
		})
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("got %v, want permission error", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != string(before) {
		t.Fatalf("published state changed: %q, %v", data, err)
	}
	if got, err := Read(dir); err != nil || got.ID != first.ID {
		t.Fatalf("read = %q, %v; want %q", got.ID, err, first.ID)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected only state and lock files: %v, %v", entries, err)
	}
}

func TestPublicationPreservesSnapshotChangedSinceRead(t *testing.T) {
	for _, name := range []string{"initialization", "replacement", "in-place edit"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if name != "initialization" {
				initialize(t, dir)
			}
			path := filepath.Join(dir, stateDir, stateFile)
			const replacement = `{"version":2,"future_record":true}`
			err := WithLock(t.Context(), dir, func(locked *Locked) error {
				pending, previous, err := locked.readCurrent()
				if name == "initialization" {
					if !errors.Is(err, ErrMissing) {
						t.Fatalf("read = %v, want missing state", err)
					}
					pending.ID = "0123456789abcdef0123456789abcdef"
				} else if err != nil {
					t.Fatal(err)
				}
				// Change the destination after the writer's read (or missing
				// check) without disturbing its open state directory or lock.
				if name == "in-place edit" {
					writeFile(t, path, replacement)
				} else {
					writeFile(t, path+".replacement", replacement)
					if err := locked.dir.Rename(stateFile+".replacement", stateFile); err != nil {
						t.Fatal(err)
					}
				}
				return locked.write(pending, previous, (*os.Root).Rename)
			})
			if data, readErr := os.ReadFile(path); readErr != nil || string(data) != replacement {
				t.Fatalf("changed snapshot was overwritten: %q, %v", data, readErr)
			}
			assertStateDiagnostic(t, err, "snapshot changed")
		})
	}
}

func TestPublishRejectsRecordsPreparedFromReplacedSnapshot(t *testing.T) {
	dir := t.TempDir()
	initial := initialize(t, dir)
	path := filepath.Join(dir, stateDir, stateFile)
	replacement := `{"version":1,"project_id":"` + initial.ID + `","recovery":{"downloads":{"phase":"pending"}}}`

	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		snapshot, err := locked.Read()
		if err != nil {
			return err
		}
		writeFile(t, path+".replacement", replacement)
		if err := locked.dir.Rename(stateFile+".replacement", stateFile); err != nil {
			return err
		}
		snapshot.Ownership = map[string]json.RawMessage{"certificates": json.RawMessage(`true`)}
		return locked.Publish(snapshot.Records)
	})
	assertStateDiagnostic(t, err, "snapshot changed")
	if got, err := os.ReadFile(path); err != nil || string(got) != replacement {
		t.Fatalf("publication changed the replacement snapshot: %q, %v", got, err)
	}
}

func TestPublishAdvancesBaselineUnderSameLock(t *testing.T) {
	dir := t.TempDir()
	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		snapshot, err := locked.Initialize()
		if err != nil {
			return err
		}
		snapshot.Recovery = map[string]json.RawMessage{"downloads": json.RawMessage(pendingRecord)}
		if err := locked.Publish(snapshot.Records); err != nil {
			return err
		}
		snapshot.Ownership = map[string]json.RawMessage{"downloads": json.RawMessage(`true`)}
		return locked.Publish(snapshot.Records)
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := Read(dir)
	if err != nil || !equalRecord(snapshot.Recovery["downloads"], json.RawMessage(pendingRecord)) || string(snapshot.Ownership["downloads"]) != "true" {
		t.Fatalf("read after repeated publication = %+v, %v", snapshot, err)
	}
}

func TestInitializeRejectsSnapshotLostUnderSameLock(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	path := filepath.Join(dir, stateDir, stateFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = WithLock(t.Context(), dir, func(locked *Locked) error {
		// WithLock has already observed this snapshot. Move it out of the
		// way before the caller tries to initialize the same project.
		if err := locked.dir.Rename(stateFile, stateFile+".displaced"); err != nil {
			return err
		}
		if _, err := locked.Read(); err == nil || errors.Is(err, ErrMissing) {
			t.Errorf("locked read after snapshot loss = %v, want a state change error", err)
		}
		_, err := locked.Initialize()
		return err
	})
	assertStateDiagnostic(t, err, "snapshot changed")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initialization recreated the lost snapshot: %v", err)
	}
	if data, err := os.ReadFile(path + ".displaced"); err != nil || string(data) != string(before) {
		t.Fatalf("displaced snapshot changed: %q, %v", data, err)
	}
}

func TestInitializeRejectsSnapshotAppearingUnderSameLock(t *testing.T) {
	dir := t.TempDir()
	other := initialize(t, t.TempDir())
	path := filepath.Join(dir, stateDir, stateFile)
	replacement := `{"version":1,"project_id":"` + other.ID + `","recovery":{"downloads":{"phase":"pending"}}}`

	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		// WithLock observed missing state. Simulate a writer that did not
		// share the lock publishing before this caller initializes.
		writeFile(t, path+".replacement", replacement)
		if err := locked.dir.Rename(stateFile+".replacement", stateFile); err != nil {
			return err
		}
		for _, read := range []func() (Snapshot, error){locked.Read, locked.Initialize} {
			snapshot, err := read()
			assertStateDiagnostic(t, err, "snapshot appeared")
			if snapshot.ID != "" {
				t.Fatalf("accepted unexpected project ID %q", snapshot.ID)
			}
		}
		return locked.Publish(Records{})
	})
	assertStateDiagnostic(t, err, "snapshot appeared")
	if got, err := os.ReadFile(path); err != nil || string(got) != replacement {
		t.Fatalf("unexpected snapshot was changed: %q, %v", got, err)
	}
	if got := initialize(t, dir); got.ID != other.ID || !equalRecord(got.Recovery["downloads"], json.RawMessage(pendingRecord)) {
		t.Fatalf("new lock session did not retain the published snapshot: %+v", got)
	}
}

func TestLockedReadRejectsChangedProjectIdentity(t *testing.T) {
	dir := t.TempDir()
	initial := initialize(t, dir)
	other := initialize(t, t.TempDir())
	path := filepath.Join(dir, stateDir, stateFile)
	replacement := `{"version":1,"project_id":"` + other.ID + `","recovery":{"downloads":{"phase":"pending"}}}`

	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		writeFile(t, path+".replacement", replacement)
		if err := locked.dir.Rename(stateFile+".replacement", stateFile); err != nil {
			t.Fatal(err)
		}
		for _, read := range []func() (Snapshot, error){locked.Read, locked.Initialize} {
			snapshot, err := read()
			assertStateDiagnostic(t, err, "project identity changed")
			if snapshot.ID != "" {
				t.Fatalf("returned replacement project ID %q", snapshot.ID)
			}
		}
		// The rejected reads must not authorize publication to the other project.
		return locked.Publish(initial.Records)
	})
	assertStateDiagnostic(t, err, "project identity changed")
	if got, err := os.ReadFile(path); err != nil || string(got) != replacement {
		t.Fatalf("replacement snapshot changed: %q, %v", got, err)
	}
}

func TestPublicationPreservesSameSizeEditWithRestoredModTime(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	path := filepath.Join(dir, stateDir, stateFile)
	stamp := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := strings.Replace(string(data), `"version": 1`, `"version": 2`, 1)
	if replacement == string(data) {
		t.Fatal("fixture is missing version 1")
	}
	err = WithLock(t.Context(), dir, func(locked *Locked) error {
		pending, previous, err := locked.readCurrent()
		if err != nil {
			return err
		}
		writeFile(t, path, replacement)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			return err
		}
		return locked.write(pending, previous, (*os.Root).Rename)
	})
	if data, readErr := os.ReadFile(path); readErr != nil || string(data) != replacement {
		t.Fatalf("changed snapshot was overwritten: %q, %v", data, readErr)
	}
	assertStateDiagnostic(t, err, "snapshot changed")
}

func TestPublicationUsesClosedStagedSnapshotTimestamp(t *testing.T) {
	dir := t.TempDir()
	initial := initialize(t, dir)
	path := filepath.Join(dir, stateDir, stateFile)
	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		_, previous, err := locked.readCurrent()
		if err != nil {
			return err
		}
		const staged = ".state-test"
		stagedPath := filepath.Join(dir, stateDir, staged)
		data := `{"version":1,"project_id":"` + initial.ID + `","recovery":{"downloads":{"phase":"pending"}}}`
		writeFile(t, stagedPath, data)
		info, err := locked.dir.Lstat(staged)
		if err != nil {
			return err
		}
		// Model a filesystem that finalizes the write time on close.
		stamp := info.ModTime().Add(-time.Hour)
		if err := os.Chtimes(stagedPath, stamp, stamp); err != nil {
			return err
		}
		source := &snapshotFile{info: info, data: []byte(data)}
		if err := locked.publishStagedSnapshot(staged, source, previous, (*os.Root).Rename); err != nil {
			return err
		}
		published, err := locked.dir.Lstat(stateFile)
		if err != nil {
			return err
		}
		if !os.SameFile(info, published) || !source.info.ModTime().Equal(published.ModTime()) ||
			source.info.ModTime().Equal(info.ModTime()) {
			t.Fatal("publication did not retain the staged file and its finalized timestamp")
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != data {
			t.Fatalf("published snapshot = %q, %v; want staged bytes", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublicationRejectsChangedStagedSnapshot(t *testing.T) {
	for _, change := range []string{"replacement", "in-place edit"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			initialize(t, dir)
			path := filepath.Join(dir, stateDir, stateFile)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			err = WithLock(t.Context(), dir, func(locked *Locked) error {
				_, previous, err := locked.readCurrent()
				if err != nil {
					return err
				}
				const staged = ".state-test"
				stagedPath := filepath.Join(dir, stateDir, staged)
				writeFile(t, stagedPath, string(original))
				info, err := locked.dir.Lstat(staged)
				if err != nil {
					return err
				}
				if change == "replacement" {
					writeFile(t, stagedPath+".replacement", string(original))
					if err := locked.dir.Rename(staged+".replacement", staged); err != nil {
						return err
					}
				} else {
					changed := strings.Replace(string(original), `"version": 1`, `"version": 2`, 1)
					if changed == string(original) {
						t.Fatal("fixture is missing version 1")
					}
					writeFile(t, stagedPath, changed)
					if err := os.Chtimes(stagedPath, info.ModTime(), info.ModTime()); err != nil {
						return err
					}
				}
				return locked.publishStagedSnapshot(staged, &snapshotFile{info: info, data: original}, previous, (*os.Root).Rename)
			})
			if data, readErr := os.ReadFile(path); readErr != nil || string(data) != string(original) {
				t.Fatalf("published state was overwritten: %q, %v", data, readErr)
			}
			if err == nil || !strings.Contains(err.Error(), "staged snapshot changed") {
				t.Fatalf("publication error = %v, want staged snapshot changed", err)
			}
		})
	}
}

func TestPublicationRejectsDisappearingSnapshot(t *testing.T) {
	const staged = ".state-test"
	for _, removed := range []string{stateFile, staged} {
		t.Run(removed, func(t *testing.T) {
			dir := t.TempDir()
			first := initialize(t, dir)
			err := WithLock(t.Context(), dir, func(locked *Locked) error {
				_, previous, err := locked.readCurrent()
				if err != nil {
					return err
				}
				writeFile(t, filepath.Join(dir, stateDir, staged), string(previous.data))
				info, err := locked.dir.Lstat(staged)
				if err != nil {
					return err
				}
				if err := locked.dir.Remove(removed); err != nil {
					return err
				}
				return locked.publishStagedSnapshot(staged, &snapshotFile{info: info, data: previous.data}, previous, func(*os.Root, string, string) error {
					t.Error("attempted to publish after a snapshot disappeared")
					return nil
				})
			})
			if err == nil || errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "snapshot changed") {
				t.Fatalf("publication error = %v, want a snapshot change distinct from missing state", err)
			}
			got, err := Read(dir)
			if removed == staged && (err != nil || got.ID != first.ID) {
				t.Fatalf("read after losing the staged file = %q, %v; want %q", got.ID, err, first.ID)
			}
			if removed == stateFile && !errors.Is(err, ErrMissing) {
				t.Fatalf("read after losing the published file = %v, want missing state", err)
			}
		})
	}
}

func TestInvalidRecordKeysPreserveSnapshot(t *testing.T) {
	for _, category := range []string{"ownership", "recovery"} {
		t.Run(category, func(t *testing.T) {
			dir := t.TempDir()
			first := initialize(t, dir)
			path := filepath.Join(dir, stateDir, stateFile)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// encoding/json replaces invalid key bytes with U+FFFD, colliding
			// with the explicitly named record.
			entries := map[string]json.RawMessage{"\xff": []byte(`true`), "\uFFFD": []byte(`false`)}
			var records Records
			if category == "ownership" {
				records.Ownership = entries
			} else {
				records.Recovery = entries
			}
			err = WithLock(t.Context(), dir, func(locked *Locked) error {
				return locked.Publish(records)
			})
			assertStateDiagnostic(t, err, category+" record keys must be valid UTF-8")
			if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
				t.Fatalf("published state changed: %q, %v", after, err)
			}
			if got, err := Read(dir); err != nil || got.ID != first.ID {
				t.Fatalf("read = %q, %v; want %q", got.ID, err, first.ID)
			}
		})
	}
}

func TestExcessiveSnapshotNestingPreservesState(t *testing.T) {
	dir := t.TempDir()
	first := initialize(t, dir)
	if err := WithLock(t.Context(), dir, func(locked *Locked) error {
		return locked.Publish(Records{Recovery: map[string]json.RawMessage{"downloads": json.RawMessage(pendingRecord)}})
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateDir, stateFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// This record is valid on its own, but the snapshot adds two object levels.
	const depth = 9999
	record := json.RawMessage(strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth))
	if !json.Valid(record) {
		t.Fatal("expected the standalone record to be valid")
	}
	err = WithLock(t.Context(), dir, func(locked *Locked) error {
		return locked.Publish(Records{Recovery: map[string]json.RawMessage{"downloads": record}})
	})
	assertStateDiagnostic(t, err, "snapshot must contain valid JSON")
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatalf("published state changed (before %d bytes, after %d bytes): %v", len(before), len(after), err)
	}
	assertRecovery(t, dir, first.ID, "")
}

func TestPrecancelledAcquisitionCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := WithLock(ctx, dir, func(*Locked) error {
		t.Error("attempted operation with cancelled context")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, stateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("acquisition touched the state directory: %v", err)
	}
}

func TestReadRejectsDisplacementDuringValidation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		wantErr error
	}{
		{"existing state", nil},
		{"missing state", ErrMissing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project := t.TempDir()
			path := filepath.Join(project, stateDir)
			if tt.wantErr == nil {
				initialize(t, project)
			} else if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}

			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			var replacement Snapshot
			snapshot, file, err := readProject(project, func(dir *os.Root) (Snapshot, *snapshotFile, error) {
				snapshot, file, err := loadSnapshot(dir)
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("read before displacement = %v, want %v", err, tt.wantErr)
				}
				if err := root.Rename(stateDir, stateDir+".displaced"); err != nil {
					t.Fatal(err)
				}
				replacement = initialize(t, project)
				return snapshot, file, err
			})
			assertStateDiagnostic(t, err, "state directory changed")
			if snapshot.ID != "" || file != nil {
				t.Fatalf("returned snapshot from the displaced directory: %q", snapshot.ID)
			}
			if got, err := Read(project); err != nil || got.ID != replacement.ID {
				t.Fatalf("read after displacement = %q, %v; want %q", got.ID, err, replacement.ID)
			}
		})
	}
}

func TestLockedReadRejectsDisplacementDuringValidation(t *testing.T) {
	for _, tt := range []struct {
		entry, diagnostic string
		missing           bool
	}{
		{lockFile, "lock file changed", false},
		{stateDir, "state directory changed", true},
	} {
		t.Run(tt.entry, func(t *testing.T) {
			dir := t.TempDir()
			if !tt.missing {
				initialize(t, dir)
			}
			err := WithLock(t.Context(), dir, func(locked *Locked) error {
				snapshot, file, err := locked.readCurrentWith(func(root *os.Root) (Snapshot, *snapshotFile, error) {
					snapshot, file, err := loadSnapshot(root)
					if (err != nil && !errors.Is(err, ErrMissing)) || errors.Is(err, ErrMissing) != tt.missing {
						t.Fatalf("read before displacement = %v, want missing state: %t", err, tt.missing)
					}
					parent := locked.dir
					if tt.entry == stateDir {
						parent = locked.project
					}
					if err := parent.Rename(tt.entry, tt.entry+".displaced"); err != nil {
						t.Fatal(err)
					}
					return snapshot, file, err
				})
				if snapshot.ID != "" || file != nil {
					t.Errorf("returned a snapshot under a displaced lock: %q, %v", snapshot.ID, err)
				}
				return err
			})
			assertStateDiagnostic(t, err, tt.diagnostic)
			if errors.Is(err, ErrMissing) {
				t.Fatal("displaced state directory reported missing state")
			}
		})
	}
}

func assertStateDiagnostic(t *testing.T, err error, diagnostic string) {
	t.Helper()
	if err == nil || errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), stateFile) ||
		!strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("got %v, want state file diagnostic containing %q", err, diagnostic)
	}
}
