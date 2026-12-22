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
	"os/signal"
	"path/filepath"
	"testing"
)

// TestStatePeer is also the entry point for the manual filesystem probes.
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
	case "probe-wait-update", "probe-wait-owner-exit":
		if err := probeWaitingWriter(t.Context(), dir, mode, key, holderKey); err != nil {
			t.Fatal(err)
		}
		return
	}
	stdin := bufio.NewReader(os.Stdin)
	// The manual share probe runs from two independent terminals. Regular
	// subprocess tests still use the initial byte to synchronize their peers.
	switch mode {
	case "probe-hold", "probe-hold-recovery", "probe-read", "probe-hold-update",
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
	if mode == "lifecycle-hold" {
		if err := withLifecycle(t.Context(), key, dir, func(Lifecycle) error { return pause() }); err != nil {
			t.Fatal(err)
		}
		return
	}
	err := WithLock(t.Context(), dir, func(locked *Locked) error {
		switch mode {
		case "hold", "probe-hold":
			return pause()
		case "before-initialize", "after-initialize":
			checkpoint := interruptionCheckpoint(mode == "after-initialize", "initialization checkpoint resumed without interruption", pause)
			if _, err := locked.initialize(checkpoint); err != nil {
				return err
			}
			return errors.New("initialization checkpoint requires missing project state")
		case "update", "probe-hold-update":
			if mode == "probe-hold-update" {
				if err := pause(); err != nil {
					return err
				}
			}
			snapshot, err := locked.initialize((*os.Root).Rename)
			if err != nil {
				return err
			}
			return publishProbeOwnership(locked, snapshot, key)
		case "before-replace", "after-replace", "probe-hold-recovery":
			return publishProbeRecovery(locked, mode, key, pause)
		default:
			return fmt.Errorf("unknown peer mode %q", mode)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func probeWaitingWriter(ctx context.Context, dir, mode, key, holderKey string) error {
	var baseline Snapshot
	var ownerSnapshot *snapshotFile
	var err error
	if mode == "probe-wait-update" {
		baseline, err = Read(dir)
	} else {
		_, ownerSnapshot, err = readProject(dir, loadSnapshot)
	}
	if err != nil && !errors.Is(err, ErrMissing) {
		return err
	}
	if _, exists := baseline.Ownership[holderKey]; exists {
		return fmt.Errorf("holder's ownership record %q already exists", holderKey)
	}
	contended := false
	return withLock(ctx, dir, func() {
		contended = true
		fmt.Println("ready")
	}, func(locked *Locked) error {
		if !contended {
			return errors.New("waiting writer acquired the state lock without observing contention")
		}

		var snapshot Snapshot
		var err error
		if mode == "probe-wait-update" {
			snapshot, err = readHolderPublication(locked, baseline, holderKey)
		} else {
			if !ownerSnapshot.sameFileAndBytes(locked.baseline) {
				return errors.New("project state changed while waiting for the owner to exit")
			}
			snapshot, err = locked.initialize((*os.Root).Rename)
		}
		if err != nil {
			return err
		}
		return publishProbeOwnership(locked, snapshot, key)
	})
}

func readHolderPublication(locked *Locked, baseline Snapshot, holderKey string) (Snapshot, error) {
	snapshot, err := locked.Read()
	switch {
	case err == nil && baseline.ID != "" && snapshot.ID != baseline.ID:
		return Snapshot{}, errors.New("snapshot identity changed while waiting for the holder's publication")
	case errors.Is(err, ErrMissing), err == nil && string(snapshot.Ownership[holderKey]) != fmt.Sprintf("%q", snapshot.ID):
		return Snapshot{}, fmt.Errorf("holder's ownership record %q is missing or invalid", holderKey)
	case err != nil:
		return Snapshot{}, err
	}
	if err := checkProbeRecords(baseline.Records, snapshot.Records, holderKey); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

func publishProbeOwnership(locked *Locked, snapshot Snapshot, key string) error {
	if _, exists := snapshot.Ownership[key]; exists {
		return fmt.Errorf("probe ownership record %q already exists", key)
	}
	if snapshot.Ownership == nil {
		snapshot.Ownership = make(map[string]json.RawMessage)
	}
	snapshot.Ownership[key] = json.RawMessage(fmt.Sprintf("%q", snapshot.ID))
	return locked.Publish(snapshot.Records)
}

func publishProbeRecovery(locked *Locked, mode, key string, pause func() error) error {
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
	checkpoint := interruptionCheckpoint(mode == "after-replace", "update checkpoint resumed without interruption", pause)
	return locked.publish(snapshot.Records, checkpoint)
}

func interruptionCheckpoint(afterRename bool, resumedMessage string, pause func() error) func(*os.Root, string, string) error {
	return func(root *os.Root, staged, target string) error {
		if afterRename {
			if err := root.Rename(staged, target); err != nil {
				return err
			}
		}
		if err := pause(); err != nil {
			return err
		}
		return errors.New(resumedMessage)
	}
}

func probeLockWait(ctx context.Context, dir string, want error, onContention func()) error {
	_, before, err := readProject(dir, loadSnapshot)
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
	_, after, err := readProject(dir, loadSnapshot)
	if err != nil && !errors.Is(err, ErrMissing) {
		return err
	}
	if !before.sameFileAndBytes(after) {
		return errors.New("project state changed during the blocked wait")
	}
	return nil
}

func probeReadAcrossPublication(dir, key string, pause func() error) error {
	snapshot, published, err := readProject(dir, loadSnapshot)
	if err != nil {
		return err
	}
	if _, exists := snapshot.Ownership[key]; exists {
		return fmt.Errorf("probe ownership record %q already exists", key)
	}

	stateDir, err := os.OpenRoot(filepath.Join(dir, DirectoryName))
	if err != nil {
		return err
	}
	defer stateDir.Close()
	file, err := stateDir.Open(StateFilename)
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
	if !maps.EqualFunc(before.Ownership, ownership, equalRecord) {
		return errors.New("publication changed an existing ownership record")
	}
	if !maps.EqualFunc(before.Recovery, after.Recovery, equalRecord) {
		return errors.New("publication changed an existing recovery record")
	}
	return nil
}

func equalRecord(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	// Compare records after normalizing JSON whitespace and HTML escaping.
	before, beforeErr := json.Marshal(a)
	after, afterErr := json.Marshal(b)
	return beforeErr == nil && afterErr == nil && bytes.Equal(before, after)
}
