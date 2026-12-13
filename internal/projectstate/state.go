// Package projectstate manages APC's persistent identity and workflow records.
package projectstate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	stateDir  = ".apc"
	stateFile = "state.json"
)

// ErrMissing indicates that no project snapshot has been published.
var ErrMissing = errors.New("project state is missing")

// Records holds ownership and recovery data keyed by workflow. The workflow
// that owns a record defines and validates its JSON payload.
type Records struct {
	Ownership map[string]json.RawMessage `json:"ownership,omitempty"`
	Recovery  map[string]json.RawMessage `json:"recovery,omitempty"`
}

// Snapshot contains a project's immutable identity and its published records.
type Snapshot struct {
	ID string `json:"project_id"`
	Records
}

// Read reads the last complete snapshot without locking or creating files.
func Read(configDir string) (Snapshot, error) {
	snapshot, _, err := readProject(configDir, loadSnapshot)
	return snapshot, err
}

func readProject(configDir string, load func(*os.Root) (Snapshot, *snapshotFile, error)) (Snapshot, *snapshotFile, error) {
	path := filepath.Join(configDir, stateDir, stateFile)
	project, err := os.OpenRoot(configDir)
	if err != nil {
		return Snapshot{}, nil, stateError(path, err)
	}
	defer project.Close()
	dir, err := openStateDir(project, false)
	if err != nil {
		return Snapshot{}, nil, stateError(path, err)
	}
	defer dir.Close()
	snapshot, file, err := load(dir)
	if err != nil && !errors.Is(err, ErrMissing) {
		return Snapshot{}, nil, err
	}
	if dirErr := checkStateDir(project, dir, nil); dirErr != nil {
		return Snapshot{}, nil, stateError(path, dirErr)
	}
	return snapshot, file, err
}

func stateError(path string, err error) error {
	return fmt.Errorf("project state %q: %w", path, err)
}

// Locked offers state operations for the duration of a WithLock callback.
// Use it serially and only within that callback.
type Locked struct {
	ctx              context.Context
	project          *os.Root
	dir              *os.Root
	lock             *os.File
	projectID        string
	baseline         *snapshotFile
	baselineObserved bool // A nil baseline can represent observed missing state.
}

// Read returns the latest snapshot under the state lock and makes it the
// baseline for Publish. It reports an unexpected appearance, disappearance,
// or change of project identity while this lock is held.
func (l *Locked) Read() (Snapshot, error) {
	snapshot, file, err := l.readCurrent()
	if err == nil {
		l.projectID = snapshot.ID
		l.baseline = file
	}
	if err == nil || errors.Is(err, ErrMissing) {
		l.baselineObserved = true
	}
	return snapshot, err
}

func (l *Locked) readCurrent() (Snapshot, *snapshotFile, error) {
	return l.readCurrentWith(loadSnapshot)
}

func (l *Locked) readCurrentWith(load func(*os.Root) (Snapshot, *snapshotFile, error)) (Snapshot, *snapshotFile, error) {
	path := filepath.Join(l.dir.Name(), stateFile)
	if err := l.checkLock(); err != nil {
		return Snapshot{}, nil, stateError(path, err)
	}
	snapshot, file, err := load(l.dir)
	if err != nil && !errors.Is(err, ErrMissing) {
		return Snapshot{}, nil, err
	}
	// Either the snapshot or its absence may authorize work under the lock.
	if lockErr := l.checkLock(); lockErr != nil {
		return Snapshot{}, nil, stateError(path, lockErr)
	}
	if l.baseline != nil && errors.Is(err, ErrMissing) {
		return Snapshot{}, nil, stateError(path, errors.New("snapshot changed since it was read: file disappeared"))
	}
	if err == nil && l.baselineObserved && l.baseline == nil {
		return Snapshot{}, nil, stateError(path, errors.New("snapshot appeared after state was read as missing"))
	}
	if err == nil && l.projectID != "" && snapshot.ID != l.projectID {
		return Snapshot{}, nil, stateError(path, errors.New("snapshot changed since it was read: project identity changed"))
	}
	return snapshot, file, err
}

// Initialize returns the existing snapshot or publishes a new identity.
// The caller must establish that it can proceed without adopting resources
// before initializing a project whose state is missing.
func (l *Locked) Initialize() (Snapshot, error) {
	return l.initialize((*os.Root).Rename)
}

func (l *Locked) initialize(replace func(*os.Root, string, string) error) (Snapshot, error) {
	return l.initializeID("", replace)
}

func newID() string {
	var id [idBytes]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func (l *Locked) initializeID(id string, replace func(*os.Root, string, string) error) (Snapshot, error) {
	snapshot, err := l.Read()
	if !errors.Is(err, ErrMissing) {
		return snapshot, err
	}
	if id == "" {
		id = newID()
	}
	snapshot.ID = id
	if err := l.write(snapshot, nil, replace); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

// Check verifies that the lock and published snapshot still match the
// baseline before a caller acts on a recorded intent.
func (l *Locked) Check() error {
	if err := l.ctx.Err(); err != nil {
		return err
	}
	_, err := l.checkBaseline()
	return err
}

// Publish replaces the complete record set while preserving the project ID.
// It rejects changes to the snapshot observed at lock acquisition or by the
// last Read, Initialize, or successful Publish. Call Initialize first if the
// state is missing.
func (l *Locked) Publish(records Records) error {
	return l.publish(records, (*os.Root).Rename)
}

func (l *Locked) publish(records Records, replace func(*os.Root, string, string) error) error {
	// Diagnose an invalid current snapshot or displaced lock before staging.
	// The publication check still uses the baseline that the caller saw.
	snapshot, err := l.checkBaseline()
	if err != nil {
		return err
	}
	snapshot.Records = records
	return l.write(snapshot, l.baseline, replace)
}

func (l *Locked) checkBaseline() (Snapshot, error) {
	snapshot, current, err := l.readCurrent()
	if err != nil {
		return Snapshot{}, err
	}
	if l.baseline == nil || !l.baseline.sameFileAndBytes(current) {
		return Snapshot{}, stateError(filepath.Join(l.dir.Name(), stateFile), errors.New("snapshot changed since it was read"))
	}
	return snapshot, nil
}

func (l *Locked) write(snapshot Snapshot, previous *snapshotFile, replace func(*os.Root, string, string) error) error {
	if err := l.writeSnapshot(snapshot, previous, replace); err != nil {
		return stateError(filepath.Join(l.dir.Name(), stateFile), fmt.Errorf("publish: %w", err))
	}
	return nil
}

func (l *Locked) writeSnapshot(snapshot Snapshot, previous *snapshotFile, replace func(*os.Root, string, string) error) error {
	if err := l.ctx.Err(); err != nil {
		return err
	}
	data, err := encodeSnapshot(snapshot)
	if err != nil {
		return err
	}
	source, err := stageSnapshot(l.dir, data, func(staged string, source *snapshotFile) error {
		return l.publishStagedSnapshot(staged, source, previous, replace)
	})
	if err != nil {
		return err
	}
	l.projectID = snapshot.ID
	l.baseline = source
	return nil
}

func stageSnapshot(dir *os.Root, data []byte, publish func(string, *snapshotFile) error) (*snapshotFile, error) {
	staged := ".state-" + rand.Text()
	file, err := dir.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	info, statErr := file.Stat()
	if statErr == nil {
		defer func() {
			// Leave a substituted entry alone when cleaning up the staged file.
			if current, err := dir.Lstat(staged); err == nil && os.SameFile(info, current) {
				_ = dir.Remove(staged)
			}
		}()
	}
	if err := errors.Join(err, statErr, file.Close()); err != nil {
		return nil, fmt.Errorf("stage snapshot: %w", err)
	}
	source := &snapshotFile{info: info, data: data}
	if err := publish(staged, source); err != nil {
		return nil, err
	}
	return source, nil
}

func (l *Locked) publishStagedSnapshot(staged string, source, previous *snapshotFile, replace func(*os.Root, string, string) error) error {
	return publishStagedFile(l.ctx, l.dir, stateFile, staged, source, previous, l.checkLock, replace)
}

func publishStagedFile(ctx context.Context, dir *os.Root, name, staged string, source, previous *snapshotFile,
	check func() error, replace func(*os.Root, string, string) error,
) error {
	if err := checkSnapshotUnchanged(dir, name, previous); err != nil {
		return err
	}
	// Windows can finalize the write time when the writing handle closes.
	// Use the closed file's timestamp after confirming it is still our file.
	info, err := regularEntry(dir, staged)
	if err != nil {
		return fmt.Errorf("staged snapshot changed: %w", err)
	}
	if !os.SameFile(source.info, info) || source.info.Size() != info.Size() || source.info.Mode() != info.Mode() {
		return errors.New("staged snapshot changed since it was written")
	}
	closed := &snapshotFile{info: info, data: source.data}
	if err := checkSnapshotUnchanged(dir, staged, closed); err != nil {
		return fmt.Errorf("staged snapshot changed: %w", err)
	}
	if err := check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := replace(dir, staged, name); err != nil {
		return err
	}
	source.info = info
	return nil
}

// A nil previous entry means the writer saw missing state.
func checkSnapshotUnchanged(dir *os.Root, name string, previous *snapshotFile) error {
	if previous == nil {
		_, err := dir.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("snapshot changed since it was read")
	}
	observed, err := readSnapshotFile(dir, name)
	if errors.Is(err, ErrMissing) {
		return errors.New("snapshot changed since it was read: file disappeared")
	}
	if err != nil {
		return err
	}
	// The file may have been replaced while its contents were being read.
	current, err := dir.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("snapshot changed since it was read: %w", err)
	}
	if err != nil {
		return err
	}
	if !previous.sameFileAndBytes(observed) ||
		!os.SameFile(previous.info, current) || previous.info.Size() != current.Size() ||
		!previous.info.ModTime().Equal(current.ModTime()) || previous.info.Mode() != current.Mode() {
		return errors.New("snapshot changed since it was read")
	}
	return nil
}
