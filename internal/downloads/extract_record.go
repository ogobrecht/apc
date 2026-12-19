package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ogobrecht/apc/internal/projectstate"
	"github.com/ogobrecht/apc/internal/safepath"
)

type directoryStamp struct {
	ID       string    `json:"id"`
	Modified time.Time `json:"modified"`
	info     os.FileInfo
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
	PreviousTree  *backupTree       `json:"previous_tree,omitempty"`
	Cleaning      bool              `json:"cleaning,omitempty"`
}

func (i extractionIntent) valid() bool {
	if !i.Success.valid() || !i.Stage.valid() || i.Stage.ID != i.Success.Directory {
		return false
	}
	if i.Previous == nil {
		return !i.PreviousEmpty && i.PreviousTree == nil
	}
	return i.Previous.valid() && i.Previous.ID != i.Stage.ID &&
		(i.PreviousTree == nil || i.PreviousTree.Stamp.matches(i.Previous))
}

func (i extractionIntent) stage() string {
	return ".apc-extract-" + i.Success.Owner.Generation + "-stage"
}

func (i extractionIntent) backup() string {
	return ".apc-extract-" + i.Success.Owner.Generation + "-backup"
}

type extraction struct {
	lock         *projectstate.Locked
	path         string
	name         string
	parent       *os.Root
	previous     *directoryStamp
	previousTree *backupTree
	previousDirs []os.FileInfo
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
		if err := json.Unmarshal(raw, &pending); err != nil || pending == nil || !pending.valid() {
			return snapshot, success, nil, errors.New("invalid extraction recovery record")
		}
	}
	return snapshot, success, pending, nil
}

func inspectDirectory(parent *os.Root, name string) (*directoryStamp, error) {
	root, err := safepath.OpenChild(parent, name, false)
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
	id, _, err := safepath.Identify(file, info)
	if err != nil {
		return nil, err
	}
	current, err := safepath.ExactEntry(parent, name)
	if err != nil {
		return nil, err
	}
	if !current.IsDir() || !os.SameFile(info, current) || !info.ModTime().Equal(current.ModTime()) {
		return nil, fmt.Errorf("directory %q changed while inspecting", name)
	}
	return &directoryStamp{ID: id, Modified: info.ModTime(), info: current}, nil
}

func (x extraction) recover(ctx context.Context) error {
	snapshot, success, pending, err := x.read()
	if err != nil || pending == nil {
		return err
	}
	if pending.Success.Owner.Name != x.name {
		return fmt.Errorf("restore download name %q to recover its pending extraction", pending.Success.Owner.Name)
	}
	parent, err := safepath.OpenParent(x.path, false)
	if err != nil {
		return fmt.Errorf("open recorded extraction parent: %w", err)
	}
	defer parent.Close()
	completion := recoverExtraction
	if success.Owner == pending.Success.Owner {
		completion = resumeExtractionCleanup
	}
	if err := x.finish(ctx, &snapshot.Records, parent, *pending, completion, nil); err != nil {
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
	destination, err := inspectDirectory(parent, filepath.Base(x.path))
	if err != nil {
		return replacementEntries{}, err
	}
	stage, err := inspectDirectory(parent, p.stage())
	if err != nil {
		return replacementEntries{}, err
	}
	backup, err := inspectDirectory(parent, p.backup())
	if err != nil {
		return replacementEntries{}, err
	}
	return replacementEntries{destination: destination, stage: stage, backup: backup}, nil
}

func (x extraction) verify(parent *os.Root, p extractionIntent, expected replacementEntries) error {
	if err := x.lock.Check(); err != nil {
		return err
	}
	if err := safepath.VerifyParent(x.path, parent); err != nil {
		return err
	}
	id, err := safepath.ParentIdentity(parent)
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

type extractionCompletion int

const (
	requireExtractionPublication extractionCompletion = iota
	recoverExtraction
	resumeExtractionCleanup
)

func (x extraction) finish(ctx context.Context, records *projectstate.Records, parent *os.Root, p extractionIntent, completion extractionCompletion, checkpoint func(extractionPhase) error) error {
	entries, err := x.entries(parent, p)
	if err != nil {
		return errors.Join(errExtractionConflict, err)
	}
	if err := x.verify(parent, p, entries); err != nil {
		return errors.Join(errExtractionConflict, err)
	}

	switch {
	case completion == resumeExtractionCleanup:
		// Once success is recorded, cleanup may have partially removed the
		// backup after journaling cleanup. Its identity must still match.
		if entries.stage != nil || entries.destination == nil || entries.destination.ID != p.Stage.ID {
			return errExtractionConflict
		}
		backupRemoved := p.Cleaning && entries.backup == nil
		if !backupRemoved && !matchesCleanup(entries.backup, p.Previous, p.Cleaning) {
			return errExtractionConflict
		}
	case entries.destination.matches(&p.Stage):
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
	case completion == requireExtractionPublication:
		return errExtractionConflict
	default:
		if err := x.rollback(ctx, parent, p, &entries); err != nil {
			return err
		}
	}
	return x.cleanup(ctx, records, parent, p, entries, checkpoint)
}

func (x extraction) rollback(ctx context.Context, parent *os.Root, p extractionIntent, entries *replacementEntries) error {
	if entries.stage != nil && !matchesCleanup(entries.stage, &p.Stage, p.Cleaning) {
		return errExtractionConflict
	}
	if entries.backup == nil && entries.destination.matches(p.Previous) {
		// The old destination was never moved, or recovery restored it.
		return nil
	}
	if p.Cleaning || entries.destination != nil || entries.backup == nil ||
		!entries.backup.matches(p.Previous) || entries.stage == nil {
		return errExtractionConflict
	}
	if p.PreviousTree != nil {
		if err := verifyBackup(ctx, parent, p.backup(), p.PreviousTree); err != nil {
			return errors.Join(errExtractionConflict, err)
		}
	} else if err := verifyLegacyEmptyBackup(ctx, parent, p.backup(), p); err != nil {
		return errors.Join(errExtractionConflict, err)
	}
	if err := x.verify(parent, p, *entries); err != nil {
		return errors.Join(errExtractionConflict, err)
	}
	if err := safepath.RenameExclusive(parent, p.backup(), parent, filepath.Base(x.path)); err != nil {
		return fmt.Errorf("restore extraction backup: %w", err)
	}
	entries.destination, entries.backup = entries.backup, nil
	return nil
}

func (x extraction) cleanup(ctx context.Context, records *projectstate.Records, parent *os.Root, p extractionIntent, entries replacementEntries, checkpoint func(extractionPhase) error) error {
	if err := x.verify(parent, p, entries); err != nil {
		return errors.Join(errExtractionConflict, err)
	}
	// Only a previously journaled cleanup may have removed backup entries.
	allowPartial := p.Cleaning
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
		if err := cleanBackup(ctx, parent, p.backup(), p, allowPartial); err != nil {
			return errors.Join(errExtractionConflict, fmt.Errorf("clean extraction backup %q: %w",
				filepath.Join(filepath.Dir(x.path), p.backup()), err))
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
