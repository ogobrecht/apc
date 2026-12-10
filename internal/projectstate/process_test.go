package projectstate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const pendingRecord = `{"phase":"pending"}`
const nextRecord = `{"phase":"published"}`

func TestCompetingStateProcesses(t *testing.T) {
	dir := t.TempDir()
	alias := alternatePath(t, dir)
	var peers []*statePeer
	for i := range 8 {
		path := dir
		if i%2 == 1 {
			path = alias
		}
		peers = append(peers, startPeer(t, "update", path, fmt.Sprint(i)))
	}

	ready := make(chan struct{})
	stop := make(chan struct{})
	reader := make(chan error, 1)
	go func() {
		_, err := Read(dir)
		close(ready)
		if !errors.Is(err, ErrMissing) {
			reader <- fmt.Errorf("expected missing state before starting writers, got %v", err)
			return
		}
		var previous Snapshot
		for {
			finished := false
			select {
			case <-stop:
				finished = true
			case <-t.Context().Done():
				return
			default:
			}
			snapshot, err := Read(dir)
			if errors.Is(err, ErrMissing) && previous.ID == "" && !finished {
				continue
			}
			if err != nil {
				reader <- err
				return
			}
			if previous.ID != "" && snapshot.ID != previous.ID {
				reader <- fmt.Errorf("project identity changed between reads: %q to %q", previous.ID, snapshot.ID)
				return
			}
			for key := range previous.Ownership {
				if _, exists := snapshot.Ownership[key]; !exists {
					reader <- fmt.Errorf("snapshot %q lost previously published record %q", snapshot.ID, key)
					return
				}
			}
			for key, value := range snapshot.Ownership {
				if string(value) != fmt.Sprintf("%q", snapshot.ID) {
					reader <- fmt.Errorf("snapshot %q has inconsistent identity in record %q", snapshot.ID, key)
					return
				}
			}
			if finished {
				reader <- nil
				return
			}
			previous = snapshot
		}
	}()

	<-ready
	for _, peer := range peers {
		peer.goAhead(t)
	}
	for _, peer := range peers {
		peer.wait(t)
	}
	close(stop)
	if err := <-reader; err != nil {
		t.Fatal(err)
	}
	snapshot, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Ownership) != len(peers) {
		t.Fatalf("concurrent writers lost records: %v", snapshot.Ownership)
	}
	for i := range peers {
		if got := string(snapshot.Ownership[fmt.Sprint(i)]); got != fmt.Sprintf("%q", snapshot.ID) {
			t.Fatalf("process %d saw a different identity: %q, want %q", i, got, snapshot.ID)
		}
	}
}

func TestStateLockWaitAndOwnerExit(t *testing.T) {
	dir := t.TempDir()
	alias := alternatePath(t, dir)
	owner := startPeer(t, "hold", dir, "")
	owner.goAhead(t)
	owner.ready(t)
	blocked := func(*Locked) error {
		t.Error("waiter entered callback while another process held the lock")
		return nil
	}

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	err := WithLock(ctx, alias, blocked)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected timed-out wait, got %v", err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	timer := time.AfterFunc(80*time.Millisecond, cancel)
	err = WithLock(ctx, alias, blocked)
	timer.Stop()
	cancel()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled wait, got %v", err)
	}

	t.Run("default acquisition deadline", func(t *testing.T) {
		// The owner is a real process. Virtual time lets the waiter exercise
		// APC's full deadline on every test volume without a ten-second pause.
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 11*time.Second)
			defer cancel()
			started := time.Now()
			err := WithLock(ctx, alias, func(*Locked) error {
				t.Error("waiter entered callback while another process held the lock")
				return nil
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected the default lock deadline, got %v", err)
			}
			if elapsed := time.Since(started); elapsed != 10*time.Second {
				t.Fatalf("default lock deadline elapsed after %v, want 10s", elapsed)
			}
		})
	})

	if _, err := Read(dir); !errors.Is(err, ErrMissing) {
		t.Fatalf("waiting processes changed state: %v", err)
	}
	waitForWriterAfterOwnerExit(t, dir, alias, owner)
	snapshot, err := Read(dir)
	if err != nil || string(snapshot.Ownership["waiting-writer"]) != fmt.Sprintf("%q", snapshot.ID) {
		t.Fatalf("published snapshot = %+v, %v; want ownership record from the waiting writer", snapshot, err)
	}
}

func TestWaitingWriterKeepsRecoveryAfterOwnerExit(t *testing.T) {
	dir := t.TempDir()
	alias := alternatePath(t, dir)
	initial := startPeer(t, "update", dir, "earlier-writer")
	initial.goAhead(t)
	initial.wait(t)

	owner := startPeer(t, "probe-hold-recovery", dir, "downloads")
	owner.ready(t)
	before, err := Read(alias)
	if err != nil {
		t.Fatal(err)
	}
	if string(before.Ownership["earlier-writer"]) != fmt.Sprintf("%q", before.ID) {
		t.Fatalf("earlier ownership record is missing: %+v", before.Ownership)
	}
	if string(before.Recovery["downloads"]) != pendingRecord {
		t.Fatalf("holder's pending recovery record is missing: %+v", before.Recovery)
	}
	waitForWriterAfterOwnerExit(t, dir, alias, owner)

	for _, path := range []string{dir, alias} {
		after, err := Read(path)
		if err != nil {
			t.Fatal(err)
		}
		if after.ID != before.ID || string(after.Ownership["waiting-writer"]) != fmt.Sprintf("%q", before.ID) {
			t.Fatalf("published snapshot = %+v; want original project ID %q and waiting writer record", after, before.ID)
		}
		if err := checkProbeRecords(before.Records, after.Records, "waiting-writer"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestShareProbeWaitingWriterRejectsDisappearedSnapshot(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	owner := startPeer(t, "probe-hold-recovery", dir, "downloads")
	owner.ready(t)
	waiter := startPeer(t, "probe-wait-owner-exit", alternatePath(t, dir), "waiting-writer")
	waiter.ready(t)

	// Simulate a change outside the lock protocol while the owner is alive.
	if err := os.Remove(filepath.Join(dir, stateDir, stateFile)); err != nil {
		t.Fatal(err)
	}
	owner.kill(t)

	output, err := io.ReadAll(waiter.stdout)
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := waiter.cmd.Wait(); !errors.As(err, &exit) || !bytes.Contains(output, []byte("project state changed while waiting for the owner to exit")) {
		t.Fatalf("expected refusal before publication, got %v\n%s%s", err, output, &waiter.stderr)
	}
	if _, err := Read(dir); !errors.Is(err, ErrMissing) {
		t.Fatalf("waiter initialized a new project after the snapshot disappeared: %v", err)
	}
}

func waitForWriterAfterOwnerExit(t *testing.T, dir, alias string, owner *statePeer) {
	t.Helper()
	_, before, err := readProject(dir, read)
	if err != nil && !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	project, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer project.Close()
	lockPath := filepath.Join(stateDir, lockFile)
	// Capture identity from a handle so Windows cannot resolve it lazily
	// from the path after the owner has exited.
	openLock, err := project.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer openLock.Close()
	originalLock, err := openLock.Stat()
	if err != nil {
		t.Fatal(err)
	}
	waiter := startPeer(t, "probe-wait-owner-exit", alias, "waiting-writer")
	waiter.ready(t)
	_, during, err := readProject(dir, read)
	if err != nil && !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	if !sameProbeSnapshot(before, during) {
		t.Fatal("waiting writer changed state while the owner was alive")
	}
	owner.kill(t)
	waiter.wait(t)
	currentLock, err := project.Lstat(lockPath)
	if err != nil || !os.SameFile(originalLock, currentLock) {
		t.Fatalf("lock entry changed after owner termination: %v", err)
	}
}

func TestShareProbeCompetingWriters(t *testing.T) {
	dir := t.TempDir()
	alias := alternatePath(t, dir)

	var id string
	var keys []string
	for _, tt := range []struct {
		stage, holderPath, waiterPath string
	}{
		{"initialize", dir, alias},
		{"update", alias, dir},
	} {
		if tt.stage == "update" {
			recovery := startPeer(t, "probe-hold-recovery", dir, "downloads")
			recovery.ready(t)
			recovery.goAhead(t)
			recovery.wait(t)
		}
		ownerKey, waiterKey := tt.stage+"-holder", tt.stage+"-waiter"
		holder := startPeer(t, "probe-hold-update", tt.holderPath, ownerKey)
		holder.ready(t)
		waiter := startPeer(t, "probe-wait-update", tt.waiterPath, waiterKey, ownerKey)
		waiter.ready(t)
		if tt.stage == "initialize" {
			if _, err := Read(dir); !errors.Is(err, ErrMissing) {
				t.Fatalf("snapshot before the holder wrote = %v, want missing state", err)
			}
		}

		holder.goAhead(t)
		holder.wait(t)
		waiter.wait(t)
		keys = append(keys, ownerKey, waiterKey)
		for _, path := range []string{dir, alias} {
			snapshot, err := Read(path)
			if err != nil {
				t.Fatal(err)
			}
			if id == "" {
				id = snapshot.ID
			}
			if snapshot.ID != id || len(snapshot.Ownership) != len(keys) {
				t.Fatalf("snapshot at %q = %+v, want ID %q and keys %v", path, snapshot, id, keys)
			}
			for _, key := range keys {
				if got := string(snapshot.Ownership[key]); got != fmt.Sprintf("%q", id) {
					t.Errorf("record %q at %q = %s, want %q", key, path, got, id)
				}
			}
			if tt.stage == "update" {
				assertRecovery(t, path, id, "")
			}
		}
	}
}

func TestShareProbeWriterRequiresContention(t *testing.T) {
	for _, tt := range []struct {
		mode  string
		extra []string
	}{
		{mode: "probe-wait-update", extra: []string{"first"}},
		{mode: "probe-wait-owner-exit"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			dir := t.TempDir()
			waiter := startPeer(t, tt.mode, dir, "unexpected", tt.extra...)
			if err := waiter.stdin.Close(); err != nil {
				t.Fatal(err)
			}
			output, err := io.ReadAll(waiter.stdout)
			if err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := waiter.cmd.Wait(); !errors.As(err, &exit) || !bytes.Contains(output, []byte("without observing contention")) {
				t.Fatalf("expected refusal before publication, got %v\n%s%s", err, output, &waiter.stderr)
			}
			if _, err := Read(dir); !errors.Is(err, ErrMissing) {
				t.Fatalf("no-holder probe changed state: %v", err)
			}
		})
	}
}

func TestShareProbeCompetingWriterRequiresHolderPublication(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	_, before, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}

	holder := startPeer(t, "probe-hold-update", dir, "first")
	holder.ready(t)
	waiter := startPeer(t, "probe-wait-update", alternatePath(t, dir), "second", "first")
	waiter.ready(t)
	holder.kill(t)

	output, err := io.ReadAll(waiter.stdout)
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := waiter.cmd.Wait(); !errors.As(err, &exit) || !bytes.Contains(output, []byte(`holder's ownership record "first" is missing or invalid`)) {
		t.Fatalf("expected refusal before publication, got %v\n%s%s", err, output, &waiter.stderr)
	}
	_, after, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before.info, after.info) || !bytes.Equal(before.data, after.data) {
		t.Fatal("waiter changed the published snapshot after the holder exited without publishing")
	}
}

func TestShareProbeCompetingWriterRejectsChangedIdentity(t *testing.T) {
	dir := t.TempDir()
	initial := initialize(t, dir)
	replacement := initialize(t, t.TempDir())
	if initial.ID == replacement.ID {
		t.Fatal("expected distinct project identities")
	}

	holder := startPeer(t, "probe-hold-update", dir, "first")
	holder.ready(t)
	waiter := startPeer(t, "probe-wait-update", alternatePath(t, dir), "second", "first")
	waiter.ready(t)

	// Simulate an out-of-band publication while the holder is paused.
	root, err := os.OpenRoot(filepath.Join(dir, stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const staged = "replacement"
	data := fmt.Appendf(nil, `{"version":1,"project_id":%q,"ownership":{"first":%q}}`, replacement.ID, replacement.ID)
	if err := root.WriteFile(staged, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(staged, stateFile); err != nil {
		t.Fatal(err)
	}
	_, before, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}
	holder.kill(t)

	output, err := io.ReadAll(waiter.stdout)
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := waiter.cmd.Wait(); !errors.As(err, &exit) || !bytes.Contains(output, []byte("project identity changed while waiting")) {
		t.Fatalf("expected refusal before publication, got %v\n%s%s", err, output, &waiter.stderr)
	}
	_, after, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before.info, after.info) || !bytes.Equal(before.data, after.data) {
		t.Fatal("waiter changed the snapshot published under the replacement identity")
	}
}

func TestShareProbeCompetingWriterRejectsLostRecoveryRecord(t *testing.T) {
	dir := t.TempDir()
	initial := initialize(t, dir)
	if err := WithLock(t.Context(), dir, func(locked *Locked) error {
		return locked.Publish(Records{Recovery: map[string]json.RawMessage{
			"downloads": json.RawMessage(pendingRecord),
		}})
	}); err != nil {
		t.Fatal(err)
	}

	holder := startPeer(t, "probe-hold-update", dir, "first")
	holder.ready(t)
	waiter := startPeer(t, "probe-wait-update", alternatePath(t, dir), "second", "first")
	waiter.ready(t)

	// Simulate a holder publication that preserves the ID and adds its
	// ownership record but drops an earlier recovery record.
	root, err := os.OpenRoot(filepath.Join(dir, stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const staged = "replacement"
	data := fmt.Appendf(nil, `{"version":1,"project_id":%q,"ownership":{"first":%q}}`, initial.ID, initial.ID)
	if err := root.WriteFile(staged, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(staged, stateFile); err != nil {
		t.Fatal(err)
	}
	_, before, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}
	holder.kill(t)

	output, err := io.ReadAll(waiter.stdout)
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := waiter.cmd.Wait(); !errors.As(err, &exit) || !bytes.Contains(output, []byte("publication changed an existing recovery record")) {
		t.Fatalf("expected refusal before publication, got %v\n%s%s", err, output, &waiter.stderr)
	}
	_, after, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before.info, after.info) || !bytes.Equal(before.data, after.data) {
		t.Fatal("waiter changed the snapshot after the holder dropped the recovery record")
	}
}

func TestShareProbeWithPublishedState(t *testing.T) {
	dir := t.TempDir()
	alias := alternatePath(t, dir)
	first := initialize(t, dir)
	owner := startPeer(t, "probe-hold-recovery", dir, "downloads")
	owner.ready(t)
	assertRecovery(t, dir, first.ID, "")

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	if err := probeLockWait(ctx, alias, context.DeadlineExceeded, nil); err != nil {
		t.Fatal(err)
	}
	assertRecovery(t, dir, first.ID, "")

	ctx, cancelWait := context.WithCancel(t.Context())
	defer cancelWait()
	if err := probeLockWait(ctx, alias, context.Canceled, cancelWait); err != nil {
		t.Fatal(err)
	}
	assertRecovery(t, dir, first.ID, "")

	owner.kill(t)
	assertRecovery(t, dir, first.ID, "")
	if err := probeLockWait(t.Context(), dir, context.DeadlineExceeded, nil); err == nil || !strings.Contains(err.Error(), "probe acquired the state lock") {
		t.Fatalf("probe without a holder = %v, want unexpected acquisition", err)
	}
	reader := startPeer(t, "probe-read", dir, "peer")
	reader.ready(t)
	peer := startPeer(t, "update", alias, "peer")
	peer.goAhead(t)
	peer.wait(t)
	reader.goAhead(t)
	reader.wait(t)
	assertRecovery(t, dir, first.ID, "")
	snapshot, err := Read(dir)
	if err != nil || string(snapshot.Ownership["peer"]) != fmt.Sprintf("%q", first.ID) {
		t.Fatalf("update after owner exit = %+v, %v; want ownership of %q", snapshot, err, first.ID)
	}
}

func TestShareProbeInterruptsWaitingProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Process.Signal does not support os.Interrupt on Windows")
	}
	for _, stage := range []string{"missing", "published"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			alias := alternatePath(t, dir)
			mode := "probe-hold"
			var id string
			if stage == "published" {
				id = initialize(t, dir).ID
				mode = "probe-hold-recovery"
			}
			owner := startPeer(t, mode, dir, "downloads")
			owner.ready(t)

			waiter := startPeer(t, "probe-cancelled", alias, "")
			waiter.ready(t)
			if err := waiter.cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			// The waiter verifies the published file's identity and bytes, or
			// its continued absence, before exiting successfully.
			waiter.wait(t)
			owner.kill(t)

			writer := startPeer(t, "update", alias, "peer")
			writer.goAhead(t)
			writer.wait(t)
			if stage == "published" {
				assertRecovery(t, dir, id, "")
			}
			snapshot, err := Read(dir)
			if err != nil || string(snapshot.Ownership["peer"]) != fmt.Sprintf("%q", snapshot.ID) {
				t.Fatalf("update after owner exit = %+v, %v; want ownership matching the project ID", snapshot, err)
			}
		})
	}
}

func TestShareProbeRejectsCancellationBeforeContention(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := probeLockWait(ctx, dir, context.Canceled, func() {
		t.Error("pre-cancelled waiter reported contention")
	})
	if err == nil || !strings.Contains(err.Error(), "before observing lock contention") {
		t.Fatalf("pre-cancelled probe = %v, want a failure before contention", err)
	}
}

func TestShareProbeDetectsSnapshotByteChanges(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	path := filepath.Join(dir, stateDir, stateFile)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	owner := startPeer(t, "hold", dir, "")
	owner.goAhead(t)
	owner.ready(t)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		go func() {
			// Virtual time advances once the probe starts waiting for the
			// separate process. Trailing whitespace preserves all JSON values.
			time.Sleep(100 * time.Millisecond)
			if err := os.WriteFile(path, append(original, '\n'), 0o600); err != nil {
				t.Error(err)
			}
		}()
		err := probeLockWait(ctx, dir, context.DeadlineExceeded, nil)
		if err == nil || !strings.Contains(err.Error(), "project state changed during the blocked wait") {
			t.Fatalf("probe result = %v, want snapshot change", err)
		}
	})
	owner.kill(t)
}

func TestShareProbeDetectsByteIdenticalReplacement(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	root, err := os.OpenRoot(filepath.Join(dir, stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	original, err := root.ReadFile(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	const staged = "replacement"
	if err := root.WriteFile(staged, original, 0o600); err != nil {
		t.Fatal(err)
	}
	owner := startPeer(t, "probe-hold", dir, "")
	owner.ready(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = probeLockWait(ctx, dir, context.Canceled, func() {
		// Simulate a writer bypassing the held lock and publishing the same bytes.
		if err := root.Rename(staged, stateFile); err != nil {
			t.Error(err)
		}
		cancel()
	})
	if err == nil || !strings.Contains(err.Error(), "project state changed during the blocked wait") {
		t.Fatalf("probe result = %v, want snapshot replacement diagnostic", err)
	}
	owner.kill(t)
}

func TestShareProbeAcceptsRepublishedRecordFormatting(t *testing.T) {
	dir := t.TempDir()
	first := initialize(t, dir)
	writeFile(t, filepath.Join(dir, stateDir, stateFile), fmt.Sprintf(`{
		"version": 1,
		"project_id": %q,
		"ownership": {"previous": {"a": true, "b": false}},
		"recovery": {"downloads": {"target": "a&b"}}
	}`, first.ID))

	reader := startPeer(t, "probe-read", dir, "peer")
	reader.ready(t)
	writer := startPeer(t, "update", dir, "peer")
	writer.goAhead(t)
	writer.wait(t)
	reader.goAhead(t)
	reader.wait(t)
}

func TestShareProbeRejectsAliasedReaderSnapshot(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	path := filepath.Join(dir, stateDir, stateFile)
	alias := filepath.Join(dir, "snapshot-alias")
	if err := os.Link(path, alias); err != nil {
		t.Skipf("hard link unavailable: %v", err)
	}
	err := probeReadAcrossPublication(dir, "peer", func() error {
		t.Error("reader reached its checkpoint with a hard-linked snapshot")
		return errors.New("unexpected checkpoint")
	})
	if !errors.Is(err, errHardLinkedStateFile) {
		t.Fatalf("reader probe = %v, want a hard-link diagnostic", err)
	}
}

func TestShareProbeDetectsLostRecords(t *testing.T) {
	for _, category := range []string{"ownership", "recovery"} {
		t.Run(category, func(t *testing.T) {
			dir := t.TempDir()
			initialize(t, dir)
			publish := func(records Records) error {
				return WithLock(t.Context(), dir, func(locked *Locked) error {
					return locked.Publish(records)
				})
			}
			records := Records{
				Ownership: map[string]json.RawMessage{"previous": json.RawMessage(`true`)},
				Recovery:  map[string]json.RawMessage{"downloads": json.RawMessage(pendingRecord)},
			}
			if err := publish(records); err != nil {
				t.Fatal(err)
			}
			err := probeReadAcrossPublication(dir, "peer", func() error {
				snapshot, err := Read(dir)
				if err != nil {
					return err
				}
				if category == "ownership" {
					delete(snapshot.Ownership, "previous")
				} else {
					delete(snapshot.Recovery, "downloads")
				}
				snapshot.Ownership["peer"] = json.RawMessage(fmt.Sprintf("%q", snapshot.ID))
				return publish(snapshot.Records)
			})
			if err == nil || !strings.Contains(err.Error(), "changed an existing "+category+" record") {
				t.Fatalf("probe result = %v, want diagnostic for lost %s record", err, category)
			}
		})
	}
}

func TestStateLockRejectsHardLinkToLiveOwner(t *testing.T) {
	ownerDir, waiterDir := t.TempDir(), t.TempDir()
	owner := startPeer(t, "hold", ownerDir, "")
	owner.goAhead(t)
	owner.ready(t)

	waiterState := filepath.Join(waiterDir, stateDir)
	if err := os.Mkdir(waiterState, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(ownerDir, stateDir, lockFile), filepath.Join(waiterState, lockFile)); err != nil {
		t.Skipf("hard link to an open lock file unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	err := WithLock(ctx, waiterDir, func(*Locked) error {
		t.Error("entered callback through an aliased lock file")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "hard links to project state files are unsupported") {
		t.Fatalf("expected a hard-link diagnostic with a live owner, got %v", err)
	}
	if _, err := Read(waiterDir); !errors.Is(err, ErrMissing) {
		t.Fatalf("rejected waiter changed state: %v", err)
	}
}

func TestStateLockRejectsDisplacedHandle(t *testing.T) {
	for _, tt := range []struct {
		name       string
		duringWait bool
		entry      string
		diagnostic string
	}{
		{"lock before waiting", false, lockFile, "lock file changed"},
		{"lock while waiting", true, lockFile, "lock file changed"},
		{"directory while waiting", true, stateDir, "state directory changed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testDisplacedLock(t, tt.duringWait, tt.entry, tt.diagnostic)
		})
	}
}

func testDisplacedLock(t *testing.T, duringWait bool, entry, diagnostic string) {
	t.Helper()
	dir := t.TempDir()
	owner := startPeer(t, "hold", dir, "")
	owner.goAhead(t)
	owner.ready(t)

	project, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer project.Close()
	root, err := openStateDir(project, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	file, err := root.OpenFile(lockFile, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	waiter := &Locked{project: project, dir: root, lock: file}

	displace := func(t *testing.T) {
		t.Helper()
		parent := root
		if entry == stateDir {
			parent = project
		}
		if err := parent.Rename(entry, entry+".old"); err != nil {
			t.Fatal(err)
		}
		if entry == stateDir {
			if err := parent.Mkdir(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(dir, stateDir, lockFile), "")
	}

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if !duringWait {
			displace(t)
		}
		result := make(chan error, 1)
		go func() { result <- waiter.waitForLock(ctx, nil) }()
		if duringWait {
			// The waiter has polled the live owner's lock and is now waiting
			// for its next attempt. The owner keeps that lock throughout.
			synctest.Wait()
			displace(t)
		}
		if err := <-result; err == nil || !strings.Contains(err.Error(), diagnostic) {
			t.Fatalf("waiting with a displaced %s entry = %v, want %q", entry, err, diagnostic)
		}
	})
	if _, err := Read(dir); !errors.Is(err, ErrMissing) {
		t.Fatalf("waiting with a displaced %s entry changed state: %v", entry, err)
	}
}

func TestStateWriterCannotPublishThroughReplacedLock(t *testing.T) {
	dir := t.TempDir()
	first := initialize(t, dir)
	statePath := filepath.Join(dir, stateDir, stateFile)
	var published []byte
	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		// Moving the lock aside leaves this callback holding the old file.
		if err := locked.dir.Rename(lockFile, lockFile+".old"); err != nil {
			t.Fatal(err)
		}
		peer := startPeer(t, "update", dir, "peer")
		peer.goAhead(t)
		peer.wait(t)

		var err error
		published, err = os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		return locked.Publish(first.Records)
	})
	assertStateDiagnostic(t, err, "lock file changed")
	if got, err := os.ReadFile(statePath); err != nil || !bytes.Equal(got, published) {
		t.Fatalf("stale writer changed the peer's snapshot: %s, %v", got, err)
	}
}

func TestStateWriterCannotPublishThroughReplacedDirectory(t *testing.T) {
	dir := t.TempDir()
	first := initialize(t, dir)
	statePath := filepath.Join(dir, stateDir, stateFile)
	original, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var published []byte
	err = WithLock(t.Context(), dir, func(locked *Locked) error {
		_, previous, err := locked.read()
		if err != nil {
			t.Fatal(err)
		}
		if err := locked.project.Rename(stateDir, stateDir+".old"); err != nil {
			t.Fatal(err)
		}
		peer := startPeer(t, "update", dir, "peer")
		peer.goAhead(t)
		peer.wait(t)

		published, err = os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = locked.Initialize()
		assertStateDiagnostic(t, err, "state directory changed")
		// Exercise the final guard with the identity read before displacement.
		first.Recovery = map[string]json.RawMessage{"downloads": json.RawMessage(pendingRecord)}
		return locked.write(first, previous, (*os.Root).Rename)
	})
	assertStateDiagnostic(t, err, "state directory changed")
	if got, err := os.ReadFile(statePath); err != nil || !bytes.Equal(got, published) {
		t.Fatalf("stale writer changed the peer's snapshot: %s, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, stateDir+".old", stateFile)); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("stale writer changed the snapshot in the displaced directory: %s, %v", got, err)
	}
}

func TestInterruptedStatePublication(t *testing.T) {
	for _, tt := range []struct {
		mode string
		want string
	}{
		{"before-replace", ""},
		{"after-replace", nextRecord},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			dir := t.TempDir()
			alias := alternatePath(t, dir)
			first := initialize(t, dir)
			if err := WithLock(t.Context(), dir, func(locked *Locked) error {
				return locked.Publish(Records{
					Ownership: map[string]json.RawMessage{"original": json.RawMessage(fmt.Sprintf("%q", first.ID))},
					Recovery:  map[string]json.RawMessage{"downloads": json.RawMessage(pendingRecord)},
				})
			}); err != nil {
				t.Fatal(err)
			}
			project, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer project.Close()
			previous, err := project.Open(filepath.Join(stateDir, stateFile))
			if err != nil {
				t.Fatal(err)
			}
			defer previous.Close()
			path := filepath.Join(dir, stateDir, stateFile)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			writer := startPeer(t, tt.mode, alias, "certificates")
			writer.ready(t)
			atCheckpoint := assertRecovery(t, dir, first.ID, tt.want)
			if got := string(atCheckpoint.Ownership["original"]); got != fmt.Sprintf("%q", first.ID) {
				t.Fatalf("original ownership record at checkpoint = %q, want the project ID %q", got, first.ID)
			}
			stagedEntries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			var stagedPath string
			for _, entry := range stagedEntries {
				if strings.HasPrefix(entry.Name(), ".state-") {
					if stagedPath != "" {
						t.Fatal("found more than one staged snapshot")
					}
					stagedPath = filepath.Join(filepath.Dir(path), entry.Name())
				}
			}
			var stagedBytes []byte
			if tt.mode == "before-replace" {
				if stagedPath == "" {
					t.Fatal("no staged snapshot at the pre-publication checkpoint")
				}
				stagedBytes, err = os.ReadFile(stagedPath)
				if err != nil {
					t.Fatal(err)
				}
				staged, err := decodeSnapshot(stagedBytes)
				if err != nil {
					t.Fatalf("staged snapshot is incomplete: %v", err)
				}
				if staged.ID != first.ID || string(staged.Recovery["downloads"]) != pendingRecord ||
					string(staged.Recovery["certificates"]) != nextRecord ||
					string(staged.Ownership["original"]) != fmt.Sprintf("%q", first.ID) {
					t.Fatalf("staged update lost the project ID or earlier records: %+v", staged)
				}
			} else if stagedPath != "" {
				t.Fatalf("staged snapshot still present after publication: %s", stagedPath)
			}
			published, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tt.want == "" && !bytes.Equal(published, before) {
				t.Fatal("snapshot bytes changed before publication")
			}
			writer.kill(t)
			assertRecovery(t, dir, first.ID, tt.want)
			if stagedPath != "" {
				if got, err := os.ReadFile(stagedPath); err != nil || !bytes.Equal(got, stagedBytes) {
					t.Fatalf("staged snapshot changed after process termination: %v", err)
				}
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, published) {
				t.Fatalf("published snapshot changed after process termination: %v", err)
			}

			data, err := io.ReadAll(previous)
			if err != nil || !bytes.Equal(data, before) {
				t.Fatalf("open reader lost its old snapshot bytes: %v", err)
			}

			// A new process must add its own record while retaining the
			// recovery records from the last publication.
			retry := startPeer(t, "update", dir, "retry")
			retry.goAhead(t)
			retry.wait(t)
			snapshot := assertRecovery(t, dir, first.ID, tt.want)
			if got := string(snapshot.Ownership["retry"]); got != fmt.Sprintf("%q", first.ID) {
				t.Fatalf("retry ownership record = %q, want the project ID %q", got, first.ID)
			}
			if err := checkProbeRecords(atCheckpoint.Records, snapshot.Records, "retry"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInterruptedUpdateCheckpointRequiresInterruption(t *testing.T) {
	for _, mode := range []string{"before-replace", "after-replace"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			initialize(t, dir)
			writer := startPeer(t, mode, alternatePath(t, dir), "downloads")
			writer.ready(t)

			path := filepath.Join(dir, stateDir, stateFile)
			checkpoint, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writer.goAhead(t)
			output, err := io.ReadAll(writer.stdout)
			if err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := writer.cmd.Wait(); !errors.As(err, &exit) || !bytes.Contains(output, []byte("update checkpoint resumed without interruption")) {
				t.Fatalf("expected the resumed checkpoint to fail, got %v\n%s%s", err, output, &writer.stderr)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, checkpoint) {
				t.Fatalf("resuming the checkpoint changed the published snapshot: %v", err)
			}
		})
	}
}

func TestShareProbeRejectsExistingRecoveryRecord(t *testing.T) {
	dir := t.TempDir()
	initialize(t, dir)
	const key = "downloads"
	if err := WithLock(t.Context(), dir, func(locked *Locked) error {
		return locked.Publish(Records{Recovery: map[string]json.RawMessage{
			key: json.RawMessage(nextRecord),
		}})
	}); err != nil {
		t.Fatal(err)
	}
	_, before, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"before-replace", "after-replace", "probe-hold-recovery"} {
		t.Run(mode, func(t *testing.T) {
			writer := startPeer(t, mode, alternatePath(t, dir), key)
			if err := writer.stdin.Close(); err != nil {
				t.Fatal(err)
			}
			output, err := io.ReadAll(writer.stdout)
			if err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := writer.cmd.Wait(); !errors.As(err, &exit) ||
				bytes.Contains(output, []byte("ready\n")) ||
				!bytes.Contains(output, []byte(`probe recovery record "downloads" already exists`)) {
				t.Errorf("probe did not reject existing recovery record: %v\n%s%s", err, output, &writer.stderr)
			}
			_, after, err := readProject(dir, read)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before.data, after.data) || !os.SameFile(before.info, after.info) {
				t.Error("probe changed the published snapshot")
			}
		})
	}
}

func TestShareProbeUpdateRequiresFreshOwnershipRecord(t *testing.T) {
	dir := t.TempDir()
	const key = "peer"
	first := startPeer(t, "update", dir, key)
	first.goAhead(t)
	first.wait(t)
	snapshot, before, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(snapshot.Ownership[key]); got != fmt.Sprintf("%q", snapshot.ID) {
		t.Fatalf("probe ownership record = %q, want the project ID %q", got, snapshot.ID)
	}

	retry := startPeer(t, "update", alternatePath(t, dir), key)
	retry.goAhead(t)
	output, err := io.ReadAll(retry.stdout)
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := retry.cmd.Wait(); !errors.As(err, &exit) ||
		!bytes.Contains(output, []byte(`probe ownership record "peer" already exists`)) {
		t.Errorf("probe did not reject existing ownership record: %v\n%s%s", err, output, &retry.stderr)
	}
	_, after, err := readProject(dir, read)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before.info, after.info) || !bytes.Equal(before.data, after.data) {
		t.Error("probe changed the published snapshot")
	}
}

func TestInterruptedInitializationLeavesStateMissing(t *testing.T) {
	dir := t.TempDir()
	writer := startPeer(t, "before-initialize", alternatePath(t, dir), "")
	writer.ready(t)

	stagingDir := filepath.Join(dir, stateDir)
	entries, err := os.ReadDir(stagingDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected the lock and staged snapshot, got %v", entries)
	}
	var stagedPath string
	for _, entry := range entries {
		if entry.Name() != lockFile {
			stagedPath = filepath.Join(stagingDir, entry.Name())
			break
		}
	}
	data, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := decodeSnapshot(data)
	if err != nil {
		t.Fatalf("expected a complete staged identity: %v", err)
	}
	if _, err := Read(dir); !errors.Is(err, ErrMissing) {
		t.Fatalf("read before publication = %v, want missing state", err)
	}

	writer.kill(t)
	if abandoned, err := os.ReadFile(stagedPath); err != nil || !bytes.Equal(abandoned, data) {
		t.Fatalf("complete staged file did not survive process termination: %v", err)
	}
	if _, err := Read(dir); !errors.Is(err, ErrMissing) {
		t.Fatalf("read after interrupted initialization = %v, want missing state", err)
	}
	fresh := initialize(t, dir)
	if fresh.ID == staged.ID {
		t.Fatalf("retry reused the staged identity %q", staged.ID)
	}
	if got, err := Read(dir); err != nil || got.ID != fresh.ID {
		t.Fatalf("read after retry = %q, %v; want %q", got.ID, err, fresh.ID)
	}
}

func TestInitializationCheckpointRejectsExistingState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateDir, stateFile)
	initialize(t, dir)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"before-initialize", "after-initialize"} {
		t.Run(mode, func(t *testing.T) {
			writer := startPeer(t, mode, dir, "")
			if err := writer.stdin.Close(); err != nil {
				t.Fatal(err)
			}
			output, err := io.ReadAll(writer.stdout)
			if err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := writer.cmd.Wait(); !errors.As(err, &exit) || !bytes.Contains(output, []byte("requires missing project state")) {
				t.Fatalf("checkpoint did not reject existing state: %v\n%s%s", err, output, &writer.stderr)
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("checkpoint changed the published snapshot: %v", err)
			}
		})
	}
}

func TestInterruptedInitializationKeepsPublishedIdentity(t *testing.T) {
	dir := t.TempDir()
	alias := alternatePath(t, dir)
	writer := startPeer(t, "after-initialize", alias, "")
	writer.ready(t)

	stagingDir := filepath.Join(dir, stateDir)
	entries, err := os.ReadDir(stagingDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != stateFile || entries[1].Name() != lockFile {
		t.Fatalf("expected just the published snapshot and lock at the checkpoint, got %v", entries)
	}
	path := filepath.Join(stagingDir, stateFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	published, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}

	writer.kill(t)
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("published bytes changed after termination: %v", err)
	}
	if got, err := Read(dir); err != nil || got.ID != published.ID {
		t.Fatalf("read after termination = %q, %v; want %q", got.ID, err, published.ID)
	}

	retry := startPeer(t, "update", dir, "retry")
	retry.goAhead(t)
	retry.wait(t)
	for _, path := range []string{dir, alias} {
		got, err := Read(path)
		if err != nil || got.ID != published.ID || string(got.Ownership["retry"]) != fmt.Sprintf("%q", published.ID) {
			t.Fatalf("state after retry through %q = %+v, %v; want published ID %q and retry record", path, got, err, published.ID)
		}
	}
}

func assertRecovery(t *testing.T, dir, id, want string) Snapshot {
	t.Helper()
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || string(got.Recovery["downloads"]) != pendingRecord ||
		string(got.Recovery["certificates"]) != want {
		t.Fatalf("unexpected recovery snapshot: %+v", got)
	}
	return got
}

func alternatePath(t *testing.T, dir string) string {
	t.Helper()
	parent := t.TempDir()
	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(dir, alias); err == nil {
		return alias
	} else if runtime.GOOS != "windows" {
		t.Fatalf("create alternate project path: %v", err)
	}
	t.Log("directory symlink unavailable; using a path with a redundant component")
	return dir + string(filepath.Separator) + "."
}

type statePeer struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr bytes.Buffer
}

func startPeer(t *testing.T, mode, dir, key string, extra ...string) *statePeer {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	args := append([]string{"-test.run=^TestStatePeer$", "--", mode, dir, key}, extra...)
	peer := &statePeer{cmd: exec.CommandContext(ctx, exe, args...)}
	peer.cmd.Stderr = &peer.stderr
	peer.stdin, err = peer.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := peer.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	peer.stdout = bufio.NewReader(stdout)
	if err := peer.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if peer.cmd.ProcessState == nil {
			_ = peer.cmd.Process.Kill()
			_ = peer.cmd.Wait()
		}
	})
	return peer
}

func (p *statePeer) goAhead(t *testing.T) {
	t.Helper()
	if _, err := p.stdin.Write([]byte("g")); err != nil {
		t.Fatal(err)
	}
}

func (p *statePeer) ready(t *testing.T) {
	t.Helper()
	line, err := p.stdout.ReadString('\n')
	if err != nil || line != "ready\n" {
		rest, _ := io.ReadAll(p.stdout)
		t.Fatalf("peer did not reach checkpoint: %q (%v)", line+string(rest), err)
	}
}

func (p *statePeer) wait(t *testing.T) {
	t.Helper()
	output, err := io.ReadAll(p.stdout)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Wait(); err != nil {
		t.Fatalf("peer failed: %v\n%s%s", err, output, &p.stderr)
	}
}

func (p *statePeer) kill(t *testing.T) {
	t.Helper()
	if err := killStatePeer(p.cmd.Process); err != nil {
		t.Fatal(err)
	}
	if err := checkStatePeerInterruption(p.cmd.Wait()); err != nil {
		t.Fatal(err)
	}
}

func checkStatePeerInterruption(err error) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !statePeerWasKilled(exit.ProcessState) {
		return fmt.Errorf("expected a killed process, got %v", err)
	}
	return nil
}

func TestInterruptionRejectsEarlierCheckpointFailure(t *testing.T) {
	writer := startPeer(t, "before-initialize", t.TempDir(), "peer")
	writer.ready(t)
	writer.goAhead(t)
	// Resume instead of interrupting so the peer exits with an ordinary
	// test failure after reaching the checkpoint.
	output, err := io.ReadAll(writer.stdout)
	if err != nil || !bytes.Contains(output, []byte("initialization checkpoint resumed without interruption")) {
		t.Fatalf("expected the checkpoint to fail before interruption: %s (%v)", output, err)
	}
	if err := checkStatePeerInterruption(writer.cmd.Wait()); err == nil {
		t.Fatal("the checkpoint failure counted as a successful interruption")
	}
}

func probeLockWait(ctx context.Context, dir string, want error, onContention func()) error {
	_, before, err := readProject(dir, read)
	if err != nil && !errors.Is(err, ErrMissing) {
		return err
	}
	contended := false
	err = withLock(ctx, dir, func() {
		contended = true
		if onContention != nil {
			onContention()
		}
	}, func(*Locked) error {
		return errors.New("probe acquired the state lock while the peer should hold it")
	})
	if !errors.Is(err, want) {
		return fmt.Errorf("expected state lock wait to end with %v: %w", want, err)
	}
	if !contended {
		return fmt.Errorf("state lock wait ended before observing lock contention: %w", err)
	}
	_, after, err := readProject(dir, read)
	if err != nil && !errors.Is(err, ErrMissing) {
		return err
	}
	if !sameProbeSnapshot(before, after) {
		return errors.New("project state changed during the blocked wait")
	}
	return nil
}

func sameProbeSnapshot(before, after *snapshotFile) bool {
	if before == nil || after == nil {
		return before == after
	}
	return os.SameFile(before.info, after.info) && bytes.Equal(before.data, after.data)
}

func probeReadAcrossPublication(dir, key string, pause func() error) error {
	snapshot, published, err := readProject(dir, read)
	if err != nil {
		return err
	}
	if _, exists := snapshot.Ownership[key]; exists {
		return fmt.Errorf("probe ownership record %q already exists", key)
	}

	project, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer project.Close()
	file, err := project.Open(filepath.Join(stateDir, stateFile))
	if err != nil {
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}
	before, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	if !os.SameFile(info, published.info) || !bytes.Equal(before, published.data) {
		return errors.New("project state changed before the reader checkpoint")
	}
	if err := pause(); err != nil {
		return err
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	after, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	if !bytes.Equal(before, after) {
		return errors.New("open reader's snapshot changed during publication")
	}
	current, err := Read(dir)
	if err != nil {
		return err
	}
	if current.ID != snapshot.ID || string(current.Ownership[key]) != fmt.Sprintf("%q", snapshot.ID) {
		return fmt.Errorf("reopened snapshot must retain the project ID and contain probe ownership record %q", key)
	}
	return checkProbeRecords(snapshot.Records, current.Records, key)
}

func checkProbeRecords(before, after Records, addedOwnership string) error {
	ownership := maps.Clone(after.Ownership)
	delete(ownership, addedOwnership)
	equalRecord := func(a, b json.RawMessage) bool {
		// Publication compacts and HTML-escapes RawMessage payloads.
		before, beforeErr := json.Marshal(a)
		after, afterErr := json.Marshal(b)
		return beforeErr == nil && afterErr == nil && bytes.Equal(before, after)
	}
	if !maps.EqualFunc(before.Ownership, ownership, equalRecord) {
		return errors.New("publication changed an existing ownership record")
	}
	if !maps.EqualFunc(before.Recovery, after.Recovery, equalRecord) {
		return errors.New("publication changed an existing recovery record")
	}
	return nil
}

func TestStatePeer(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[2] != "--" {
		return
	}
	if len(args) < 6 {
		t.Fatal("expected peer mode, project directory and record key")
	}
	mode, dir, key := args[3], args[4], args[5]
	var holderKey string
	if mode == "probe-wait-update" {
		if len(args) != 7 || args[6] == "" || args[6] == key {
			t.Fatal("waiting writer requires a distinct holder record key")
		}
		holderKey = args[6]
	} else if len(args) != 6 {
		t.Fatal("unexpected extra peer arguments")
	}
	switch mode {
	case "probe-blocked":
		if err := probeLockWait(t.Context(), dir, context.DeadlineExceeded, nil); err != nil {
			t.Fatal(err)
		}
		return
	case "probe-cancelled":
		ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt)
		defer stop()
		if err := probeLockWait(ctx, dir, context.Canceled, func() { fmt.Println("ready") }); err != nil {
			t.Fatal(err)
		}
		return
	}
	stdin := bufio.NewReader(os.Stdin)
	// The manual share probe runs from two independent terminals. Regular
	// subprocess tests still use the initial byte to synchronize their peers.
	switch mode {
	case "probe-hold", "probe-hold-recovery", "probe-read", "probe-hold-update", "probe-wait-update", "probe-wait-owner-exit",
		"before-initialize", "after-initialize", "before-replace", "after-replace":
	default:
		if _, err := stdin.ReadByte(); err != nil {
			t.Fatal(err)
		}
	}
	pause := func() error {
		fmt.Println("ready")
		_, err := stdin.ReadByte()
		return err
	}
	if mode == "probe-read" {
		if err := probeReadAcrossPublication(dir, key, pause); err != nil {
			t.Fatal(err)
		}
		return
	}
	var onContention func()
	var baseline Snapshot
	var ownerSnapshot *snapshotFile
	contended := false
	waitsForOwner := mode == "probe-wait-update" || mode == "probe-wait-owner-exit"
	if mode == "probe-wait-update" {
		var err error
		baseline, err = Read(dir)
		if err != nil && !errors.Is(err, ErrMissing) {
			t.Fatal(err)
		}
		if _, exists := baseline.Ownership[holderKey]; exists {
			t.Fatalf("holder's ownership record %q already exists", holderKey)
		}
	}
	if mode == "probe-wait-owner-exit" {
		var err error
		_, ownerSnapshot, err = readProject(dir, read)
		if err != nil && !errors.Is(err, ErrMissing) {
			t.Fatal(err)
		}
	}
	if waitsForOwner {
		onContention = func() {
			contended = true
			fmt.Println("ready")
		}
	}
	err := withLock(t.Context(), dir, onContention, func(locked *Locked) error {
		switch mode {
		case "hold", "probe-hold":
			return pause()
		case "before-initialize", "after-initialize":
			_, err := locked.initialize(func(root *os.Root, staged, target string) error {
				if mode == "after-initialize" {
					if err := root.Rename(staged, target); err != nil {
						return err
					}
				}
				if err := pause(); err != nil {
					return err
				}
				return errors.New("initialization checkpoint resumed without interruption")
			})
			if err != nil {
				return err
			}
			return errors.New("initialization checkpoint requires missing project state")
		case "update", "probe-hold-update", "probe-wait-update", "probe-wait-owner-exit":
			if mode == "probe-hold-update" {
				if err := pause(); err != nil {
					return err
				}
			}
			var snapshot Snapshot
			var err error
			if waitsForOwner && !contended {
				return errors.New("waiting writer acquired the state lock without observing contention")
			}
			if mode == "probe-wait-owner-exit" && !sameProbeSnapshot(ownerSnapshot, locked.base) {
				return errors.New("project state changed while waiting for the owner to exit")
			}
			switch mode {
			case "probe-wait-update":
				snapshot, err = locked.Read()
				if err == nil && baseline.ID != "" && snapshot.ID != baseline.ID {
					return errors.New("project identity changed while waiting for the holder's publication")
				}
				if errors.Is(err, ErrMissing) || (err == nil && string(snapshot.Ownership[holderKey]) != fmt.Sprintf("%q", snapshot.ID)) {
					return fmt.Errorf("holder's ownership record %q is missing or invalid", holderKey)
				}
				if err == nil {
					err = checkProbeRecords(baseline.Records, snapshot.Records, holderKey)
				}
			default:
				snapshot, err = locked.Initialize()
			}
			if err != nil {
				return err
			}
			if snapshot.Ownership == nil {
				snapshot.Ownership = make(map[string]json.RawMessage)
			}
			if _, exists := snapshot.Ownership[key]; exists {
				return fmt.Errorf("probe ownership record %q already exists", key)
			}
			snapshot.Ownership[key] = json.RawMessage(fmt.Sprintf("%q", snapshot.ID))
			return locked.Publish(snapshot.Records)
		case "before-replace", "after-replace", "probe-hold-recovery":
			snapshot, err := locked.Read()
			if err != nil {
				return err
			}
			if _, exists := snapshot.Recovery[key]; exists {
				return fmt.Errorf("probe recovery record %q already exists", key)
			}
			if snapshot.Recovery == nil {
				snapshot.Recovery = make(map[string]json.RawMessage)
			}
			if mode == "probe-hold-recovery" {
				snapshot.Recovery[key] = json.RawMessage(pendingRecord)
				if err := locked.Publish(snapshot.Records); err != nil {
					return err
				}
				return pause()
			}
			snapshot.Recovery[key] = json.RawMessage(nextRecord)
			return locked.publish(snapshot.Records, func(root *os.Root, staged, target string) error {
				if mode == "after-replace" {
					if err := root.Rename(staged, target); err != nil {
						return err
					}
				}
				if err := pause(); err != nil {
					return err
				}
				return errors.New("update checkpoint resumed without interruption")
			})
		default:
			return fmt.Errorf("unknown peer mode %q", mode)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
