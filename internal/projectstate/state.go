// Package projectstate manages APC's persistent identity and workflow records.
package projectstate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	stateDir     = ".apc"
	stateFile    = "state.json"
	stateVersion = 1
	idBytes      = 16
)

// ErrMissing indicates that no project snapshot has been published.
var ErrMissing = errors.New("project state is missing")

var errSnapshotChanged = errors.New("snapshot changed while opening")
var errHardLinkedStateFile = errors.New("hard links to project state files are unsupported")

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
	snapshot, _, err := readProject(configDir, read)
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

func openStateDir(project *os.Root, required bool) (*os.Root, error) {
	info, err := project.Lstat(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		if required {
			return nil, fmt.Errorf("state directory changed: %w", err)
		}
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New(".apc must be a directory entry in the project")
	}
	return openStateDirEntry(project, info)
}

func openStateDirEntry(project *os.Root, observed os.FileInfo) (*os.Root, error) {
	dir, err := project.OpenRoot(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("state directory changed: %w", err)
	}
	if err != nil {
		return nil, err
	}
	if err := checkStateDir(project, dir, observed); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func checkStateDir(project, dir *os.Root, observed os.FileInfo) error {
	// Lstat rejects a symlink even when it points to the original directory.
	entry, err := project.Lstat(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("state directory changed: %w", err)
	}
	if err != nil {
		return err
	}
	info, err := dir.Stat(".")
	if err != nil {
		return err
	}
	if !entry.IsDir() || !os.SameFile(info, entry) || (observed != nil && !os.SameFile(info, observed)) {
		return errors.New("state directory changed")
	}
	return nil
}

type snapshotFile struct {
	info os.FileInfo
	data []byte
}

func read(dir *os.Root) (Snapshot, *snapshotFile, error) {
	path := filepath.Join(dir.Name(), stateFile)
	published, err := readSnapshotFile(dir, stateFile)
	if err != nil {
		return Snapshot{}, nil, stateError(path, err)
	}
	snapshot, err := decodeSnapshot(published.data)
	if err != nil {
		return Snapshot{}, nil, stateError(path, err)
	}
	return snapshot, published, nil
}

func readSnapshotFile(dir *os.Root, name string) (*snapshotFile, error) {
	return readSnapshotFileWith(dir, name, readSnapshotEntry)
}

func readSnapshotFileWith(dir *os.Root, name string, open func(*os.Root, string, os.FileInfo) (*snapshotFile, error)) (*snapshotFile, error) {
	// Several publications can race with the read. VirtioFS can report a
	// transient missing entry while opening a snapshot during replacement.
	const attempts = 5
	var lastErr error
	for attempt := range attempts {
		entry, err := regularEntry(dir, name)
		if attempt == 0 && errors.Is(err, os.ErrNotExist) {
			return nil, ErrMissing
		}
		if err == nil {
			snapshot, openErr := open(dir, name, entry)
			if openErr == nil {
				return snapshot, nil
			}
			err = openErr
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errSnapshotChanged) {
			return nil, err
		}
		lastErr = err
	}
	// This read already observed a snapshot. Preserve the underlying error
	// so callers cannot interpret disappearance as uninitialized state.
	return nil, lastErr
}

func readSnapshotEntry(dir *os.Root, name string, entry os.FileInfo) (*snapshotFile, error) {
	file, err := dir.OpenFile(name, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkOpenedFile(file, info); err != nil {
		return nil, err
	}
	// OpenFile can follow an in-root symlink introduced after inspection.
	// Require a regular current entry and match either generation so readers
	// can still use a complete old snapshot during ordinary publication.
	current, err := regularEntry(dir, name)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(entry, info) && !os.SameFile(current, info) {
		return nil, errSnapshotChanged
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	return &snapshotFile{info: info, data: data}, nil
}

func regularEntry(dir *os.Root, name string) (os.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	return info, nil
}

func checkOpenedFile(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular file")
	}
	links, err := linkCount(file, info)
	if err != nil {
		return err
	}
	// Zero links is valid: a reader may hold the old snapshot after replacement.
	if links > 1 {
		return errHardLinkedStateFile
	}
	return nil
}

func decodeSnapshot(data []byte) (Snapshot, error) {
	fields, err := decodeFields(data)
	if err != nil {
		return Snapshot{}, err
	}
	var version *big.Int
	if err := json.Unmarshal(fields["version"], &version); err != nil || version == nil {
		return Snapshot{}, errors.New("malformed state: version must be an integer")
	}
	switch version.Cmp(big.NewInt(stateVersion)) {
	case -1:
		return Snapshot{}, fmt.Errorf("unsupported state version %s (this APC supports version %d)", version, stateVersion)
	case 1:
		return Snapshot{}, fmt.Errorf("unsupported state version %s; a newer APC may be needed", version)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(fields["project_id"], &snapshot.ID); err != nil || !validID(snapshot.ID) {
		return Snapshot{}, errors.New("malformed state: project_id must contain 32 lowercase hexadecimal digits")
	}
	for key, raw := range fields {
		var records *map[string]json.RawMessage
		switch key {
		case "version", "project_id":
			continue
		case "ownership":
			records = &snapshot.Ownership
		case "recovery":
			records = &snapshot.Recovery
		default:
			return Snapshot{}, errors.New("malformed state: unexpected field")
		}
		entries, err := decodeFields(raw)
		if err != nil {
			return Snapshot{}, fmt.Errorf("%s must be an object with unique keys: %w", key, err)
		}
		*records = entries
	}
	return snapshot, nil
}

func decodeFields(data []byte) (map[string]json.RawMessage, error) {
	// Check the entire document and require an object with unique field names.
	if !utf8.Valid(data) || !json.Valid(data) || bytes.TrimSpace(data)[0] != '{' {
		return nil, errors.New("malformed state: expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	_, _ = decoder.Token() // Validated opening brace.
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		start := decoder.InputOffset()
		token, err := decoder.Token()
		if err != nil {
			return nil, errors.New("malformed state: invalid field name")
		}
		key := token.(string)
		if strings.ContainsRune(key, utf8.RuneError) && hasUnpairedSurrogate(data[start:decoder.InputOffset()]) {
			return nil, errors.New("malformed state: field name contains an unpaired Unicode surrogate")
		}
		if _, exists := fields[key]; exists {
			return nil, errors.New("malformed state: repeated field name")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errors.New("malformed state: invalid field value")
		}
		fields[key] = value
	}
	return fields, nil
}

// hasUnpairedSurrogate examines the escapes in a validated JSON field name.
// encoding/json substitutes U+FFFD for unpaired surrogates, which would rename
// the record the next time we publish its snapshot.
func hasUnpairedSurrogate(raw []byte) bool {
	for {
		escape := bytes.IndexByte(raw, '\\')
		if escape < 0 {
			return false
		}
		raw = raw[escape+1:]
		if raw[0] != 'u' {
			raw = raw[1:]
			continue
		}
		code, _ := strconv.ParseUint(string(raw[1:5]), 16, 16)
		raw = raw[5:]
		switch {
		case code >= 0xDC00 && code <= 0xDFFF:
			return true
		case code >= 0xD800 && code <= 0xDBFF:
			if len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
				return true
			}
			low, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return true
			}
			raw = raw[6:]
		}
	}
}

func validID(id string) bool {
	if len(id) != hex.EncodedLen(idBytes) || strings.ToLower(id) != id {
		return false
	}
	var decoded [idBytes]byte
	_, err := hex.Decode(decoded[:], []byte(id))
	return err == nil
}

func stateError(path string, err error) error {
	return fmt.Errorf("project state %q: %w", path, err)
}

// Locked offers state operations for the duration of a WithLock callback.
// Use it serially and only within that callback.
type Locked struct {
	ctx       context.Context
	project   *os.Root
	dir       *os.Root
	lock      *os.File
	projectID string
	base      *snapshotFile
	observed  bool
}

// Read returns the latest snapshot under the state lock and makes it the
// baseline for Publish. It reports an unexpected appearance, disappearance,
// or change of project identity while this lock is held.
func (l *Locked) Read() (Snapshot, error) {
	snapshot, file, err := l.read()
	if err == nil {
		l.projectID = snapshot.ID
		l.base = file
	}
	if err == nil || errors.Is(err, ErrMissing) {
		l.observed = true
	}
	return snapshot, err
}

func (l *Locked) read() (Snapshot, *snapshotFile, error) {
	return l.readWith(read)
}

func (l *Locked) readWith(load func(*os.Root) (Snapshot, *snapshotFile, error)) (Snapshot, *snapshotFile, error) {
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
	if l.base != nil && errors.Is(err, ErrMissing) {
		return Snapshot{}, nil, stateError(path, errors.New("snapshot changed since it was read: file disappeared"))
	}
	if err == nil && l.observed && l.base == nil {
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
	snapshot, err := l.Read()
	if !errors.Is(err, ErrMissing) {
		return snapshot, err
	}
	var id [idBytes]byte
	rand.Read(id[:])
	snapshot.ID = hex.EncodeToString(id[:])
	if err := l.write(snapshot, nil, replace); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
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
	snapshot, current, err := l.read()
	if err != nil {
		return err
	}
	if l.base == nil || !os.SameFile(l.base.info, current.info) || !bytes.Equal(l.base.data, current.data) {
		return stateError(filepath.Join(l.dir.Name(), stateFile), errors.New("snapshot changed since it was read"))
	}
	snapshot.Records = records
	return l.write(snapshot, l.base, replace)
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
	if err := validateRecordKeys("ownership", snapshot.Ownership); err != nil {
		return err
	}
	if err := validateRecordKeys("recovery", snapshot.Recovery); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Version int `json:"version"`
		Snapshot
	}{Version: stateVersion, Snapshot: snapshot})
	// RawMessage payloads can marshal individually but exceed the decoder's
	// nesting limit once embedded in the snapshot.
	if err != nil || !utf8.Valid(data) || !json.Valid(data) {
		return errors.New("snapshot must contain valid JSON")
	}
	staged := ".state-" + rand.Text()
	file, err := l.dir.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	info, statErr := file.Stat()
	if statErr == nil {
		defer func() {
			// Leave a substituted entry alone when cleaning up the staged file.
			if current, err := l.dir.Lstat(staged); err == nil && os.SameFile(info, current) {
				_ = l.dir.Remove(staged)
			}
		}()
	}
	if err := errors.Join(err, statErr, file.Close()); err != nil {
		return fmt.Errorf("stage snapshot: %w", err)
	}
	source := &snapshotFile{info: info, data: data}
	if err := l.publishStagedSnapshot(staged, source, previous, replace); err != nil {
		return err
	}
	l.projectID = snapshot.ID
	l.base = source
	return nil
}

func (l *Locked) publishStagedSnapshot(staged string, source, previous *snapshotFile, replace func(*os.Root, string, string) error) error {
	if err := checkSnapshotUnchanged(l.dir, stateFile, previous); err != nil {
		return err
	}
	// Windows can finalize the write time when the writing handle closes.
	// Use the closed file's timestamp after confirming it is still our file.
	info, err := regularEntry(l.dir, staged)
	if err != nil {
		return fmt.Errorf("staged snapshot changed: %w", err)
	}
	if !os.SameFile(source.info, info) || source.info.Size() != info.Size() || source.info.Mode() != info.Mode() {
		return errors.New("staged snapshot changed since it was written")
	}
	closed := &snapshotFile{info: info, data: source.data}
	if err := checkSnapshotUnchanged(l.dir, staged, closed); err != nil {
		return fmt.Errorf("staged snapshot changed: %w", err)
	}
	if err := l.checkLock(); err != nil {
		return err
	}
	if err := l.ctx.Err(); err != nil {
		return err
	}
	if err := replace(l.dir, staged, stateFile); err != nil {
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
	if !os.SameFile(previous.info, observed.info) || !bytes.Equal(previous.data, observed.data) ||
		!os.SameFile(previous.info, current) || previous.info.Size() != current.Size() ||
		!previous.info.ModTime().Equal(current.ModTime()) || previous.info.Mode() != current.Mode() {
		return errors.New("snapshot changed since it was read")
	}
	return nil
}

func validateRecordKeys(category string, records map[string]json.RawMessage) error {
	for key := range records {
		// encoding/json substitutes invalid UTF-8 bytes, which can change or
		// collide with another record key.
		if !utf8.ValidString(key) {
			return fmt.Errorf("%s record keys must be valid UTF-8", category)
		}
	}
	return nil
}
