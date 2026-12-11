package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/ogobrecht/apc/internal/projectstate"
)

type directoryStamp struct {
	ID       string    `json:"id"`
	Modified time.Time `json:"modified"`
}

func (d *directoryStamp) matches(other *directoryStamp) bool {
	if d == nil || other == nil {
		return d == other
	}
	return d.ID == other.ID && d.Modified.Equal(other.Modified)
}

func (d directoryStamp) valid() bool {
	return d.ID != "" && !d.Modified.IsZero()
}

type extractionSuccess struct {
	Owner             ownership   `json:"owner"`
	Directory         string      `json:"directory_id"`
	ArchivePath       string      `json:"archive_path"`
	ArchiveGeneration string      `json:"archive_generation,omitempty"`
	Archive           fingerprint `json:"archive"`
}

func (s extractionSuccess) valid() bool {
	return s.Owner.valid() && s.Directory != "" && filepath.IsAbs(s.ArchivePath) && s.Archive.valid()
}

type extractionIntent struct {
	Success       extractionSuccess `json:"success"`
	Stage         directoryStamp    `json:"staged"`
	Previous      *directoryStamp   `json:"previous,omitempty"`
	PreviousEmpty bool              `json:"previous_empty,omitempty"`
	Cleaning      bool              `json:"cleaning,omitempty"`
}

func (i extractionIntent) stage() string {
	return ".apc-extract-" + i.Success.Owner.Generation + "-stage"
}
func (i extractionIntent) backup() string {
	return ".apc-extract-" + i.Success.Owner.Generation + "-backup"
}

type extraction struct {
	lock *projectstate.Locked
	path string
	name string
}

func (x extraction) key() string { return "download.extraction:" + x.path }

func (x extraction) read() (projectstate.Snapshot, extractionSuccess, *extractionIntent, error) {
	snapshot, err := x.lock.Read()
	if err != nil && !errors.Is(err, projectstate.ErrMissing) {
		return snapshot, extractionSuccess{}, nil, err
	}
	var success extractionSuccess
	if raw, ok := snapshot.Ownership[x.key()]; ok {
		if err := json.Unmarshal(raw, &success); err != nil || !success.valid() {
			return snapshot, success, nil, errors.New("invalid extraction ownership record")
		}
	}
	var pending *extractionIntent
	if raw, ok := snapshot.Recovery[x.key()]; ok {
		if err := json.Unmarshal(raw, &pending); err != nil || pending == nil ||
			!pending.Success.valid() || !pending.Stage.valid() || pending.Stage.ID != pending.Success.Directory ||
			(pending.PreviousEmpty && pending.Previous == nil) ||
			(pending.Previous != nil && (!pending.Previous.valid() || pending.Previous.ID == pending.Stage.ID)) {
			return snapshot, success, nil, errors.New("invalid extraction recovery record")
		}
	}
	return snapshot, success, pending, nil
}

func setRecord(records *map[string]json.RawMessage, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if *records == nil {
		*records = make(map[string]json.RawMessage)
	}
	(*records)[key] = raw
	return nil
}

func inspectDirectory(parent *os.Root, name string) (*directoryStamp, error) {
	root, err := openChild(parent, name, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	id, _, err := identify(file, info)
	if err != nil {
		return nil, err
	}
	current, err := exactEntry(parent, name)
	if err != nil {
		return nil, err
	}
	if !current.IsDir() || !os.SameFile(info, current) || !info.ModTime().Equal(current.ModTime()) {
		return nil, fmt.Errorf("directory %q changed while inspecting", name)
	}
	return &directoryStamp{ID: id, Modified: info.ModTime()}, nil
}

func directoryEmpty(parent *os.Root, name string) (bool, error) {
	dir, err := openChild(parent, name, false)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	file, err := dir.Open(".")
	if err != nil {
		return false, err
	}
	defer file.Close()
	names, err := file.Readdirnames(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return len(names) == 0, nil
}

func (x extraction) recover(ctx context.Context) error {
	snapshot, success, pending, err := x.read()
	if err != nil || pending == nil {
		return err
	}
	if pending.Success.Owner.Name != x.name {
		return fmt.Errorf("restore download name %q to recover its pending extraction", pending.Success.Owner.Name)
	}
	parent, err := openParent(x.path, false)
	if err != nil {
		return fmt.Errorf("open recorded extraction parent: %w", err)
	}
	defer parent.Close()
	if err := x.finish(ctx, &snapshot.Records, parent, *pending, success.Owner == pending.Success.Owner, false, nil); err != nil {
		return fmt.Errorf("%w (stage %q, backup %q)", err, filepath.Join(filepath.Dir(x.path), pending.stage()),
			filepath.Join(filepath.Dir(x.path), pending.backup()))
	}
	return nil
}

type replacementEntries struct {
	destination *directoryStamp
	stage       *directoryStamp
	backup      *directoryStamp
}

func (x extraction) entries(parent *os.Root, p extractionIntent) (replacementEntries, error) {
	var entries replacementEntries
	for _, entry := range []struct {
		name  string
		stamp **directoryStamp
	}{
		{filepath.Base(x.path), &entries.destination},
		{p.stage(), &entries.stage},
		{p.backup(), &entries.backup},
	} {
		stamp, err := inspectDirectory(parent, entry.name)
		if err != nil {
			return entries, err
		}
		*entry.stamp = stamp
	}
	return entries, nil
}

func (x extraction) verify(parent *os.Root, p extractionIntent, expected replacementEntries) error {
	if err := x.lock.Check(); err != nil {
		return err
	}
	if err := verifyParent(x.path, parent); err != nil {
		return err
	}
	id, err := parentIdentity(parent)
	if err != nil {
		return err
	}
	if id != p.Success.Owner.Parent {
		return errors.New("extraction parent changed")
	}
	actual, err := x.entries(parent, p)
	if err != nil {
		return err
	}
	if !actual.destination.matches(expected.destination) || !actual.stage.matches(expected.stage) ||
		!actual.backup.matches(expected.backup) {
		return errors.New("extraction entries changed")
	}
	return nil
}

var errExtractionConflict = errors.New("extraction recovery conflict: inspect the destination and its recorded stage or backup before retrying")

func (x extraction) finish(ctx context.Context, records *projectstate.Records, parent *os.Root, p extractionIntent, recorded, requirePublished bool, checkpoint func(extractionPhase) error) error {
	entries, err := x.entries(parent, p)
	if err != nil {
		return errors.Join(errExtractionConflict, err)
	}
	if err := x.verify(parent, p, entries); err != nil {
		return errors.Join(errExtractionConflict, err)
	}

	published := entries.destination.matches(&p.Stage)
	switch {
	case recorded:
		// Once success is recorded, cleanup may have partially removed the
		// backup after journaling cleanup. Its identity must still match.
		if entries.stage != nil || entries.destination == nil || entries.destination.ID != p.Stage.ID ||
			(!p.Cleaning && !entries.backup.matches(p.Previous)) ||
			(p.Cleaning && entries.backup != nil && !matchesCleanup(entries.backup, p.Previous, true)) {
			return errExtractionConflict
		}
	case published:
		if p.Cleaning || entries.stage != nil || !entries.backup.matches(p.Previous) {
			return errExtractionConflict
		}
		if err := setRecord(&records.Ownership, x.key(), p.Success); err != nil {
			return err
		}
		if err := x.lock.Publish(*records); err != nil {
			return err
		}
		if err := runExtractionCheckpoint(checkpoint, extractionRecorded); err != nil {
			return err
		}
	case requirePublished:
		return errExtractionConflict
	default:
		if entries.stage != nil && !matchesCleanup(entries.stage, &p.Stage, p.Cleaning) {
			return errExtractionConflict
		}
		switch {
		case entries.backup == nil && entries.destination.matches(p.Previous):
			// The old destination was never moved, or recovery restored it.
		case !p.Cleaning && entries.destination == nil && entries.backup != nil && entries.backup.matches(p.Previous) && entries.stage != nil:
			if err := verifyTreeVolume(ctx, parent, p.backup()); err != nil {
				return err
			}
			if err := x.verify(parent, p, entries); err != nil {
				return errors.Join(errExtractionConflict, err)
			}
			if err := renameDirectory(parent, p.backup(), parent, filepath.Base(x.path)); err != nil {
				return fmt.Errorf("restore extraction backup: %w", err)
			}
			entries.destination, entries.backup = entries.backup, nil
		default:
			return errExtractionConflict
		}
	}

	if p.PreviousEmpty && entries.backup != nil {
		empty, err := directoryEmpty(parent, p.backup())
		if err != nil {
			return err
		}
		if !empty {
			return errExtractionConflict
		}
	}
	if err := x.verify(parent, p, entries); err != nil {
		return errors.Join(errExtractionConflict, err)
	}
	if !p.Cleaning && (entries.backup != nil || entries.stage != nil) {
		p.Cleaning = true
		if err := setRecord(&records.Recovery, x.key(), p); err != nil {
			return err
		}
		if err := x.lock.Publish(*records); err != nil {
			return err
		}
		if err := runExtractionCheckpoint(checkpoint, extractionCleaning); err != nil {
			return err
		}
		if err := x.verify(parent, p, entries); err != nil {
			return errors.Join(errExtractionConflict, err)
		}
	}
	if entries.backup != nil {
		if err := removeExtractionTree(ctx, parent, p.backup(), entries.backup); err != nil {
			return fmt.Errorf("clean verified extraction backup: %w", err)
		}
	}
	if entries.stage != nil {
		if err := removeExtractionTree(ctx, parent, p.stage(), entries.stage); err != nil {
			return fmt.Errorf("clean verified extraction stage: %w", err)
		}
	}
	delete(records.Recovery, x.key())
	return x.lock.Publish(*records)
}

func matchesCleanup(current, original *directoryStamp, cleaning bool) bool {
	if cleaning {
		return current != nil && original != nil && current.ID == original.ID
	}
	return current.matches(original)
}
