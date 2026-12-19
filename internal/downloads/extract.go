package downloads

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/safepath"
)

type extractionPhase int

const (
	extractionStaged extractionPhase = iota
	extractionJournaled
	extractionBackedUp
	extractionPublished
	extractionRecorded
	extractionCleaning
)

func runExtractionCheckpoint(checkpoint func(extractionPhase) error, phase extractionPhase) error {
	if checkpoint == nil {
		return nil
	}
	return checkpoint(phase)
}

func resolveExtractionPath(configDir, target, destination string) (string, error) {
	if !filepath.IsAbs(destination) {
		destination = filepath.Join(configDir, destination)
	}
	destination, err := filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	if containsPath(destination, configDir) || containsPath(destination, target) || containsPath(target, destination) {
		return "", fmt.Errorf("unsafe extraction destination %q: overlaps the project directory or archive", destination)
	}
	return destination, nil
}

func containsPath(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// observeExtraction retains the parent for the whole operation. Create a
// missing parent before the transfer so it cannot be adopted afterward.
func observeExtraction(path string) (*os.Root, *directoryStamp, error) {
	parent, err := safepath.OpenParent(path, false)
	missing := errors.Is(err, os.ErrNotExist)
	if missing {
		parent, err = safepath.OpenParent(path, true)
	}
	if err != nil {
		return nil, nil, err
	}
	directory, err := inspectDirectory(parent, filepath.Base(path))
	if err == nil && missing && directory != nil {
		err = errors.New("directory appeared during preparation")
	}
	if err != nil {
		parent.Close()
		return nil, nil, err
	}
	return parent, directory, nil
}

func (x extraction) verifyBaseline() error {
	if err := safepath.VerifyParent(x.path, x.parent); err != nil {
		return err
	}
	name := filepath.Base(x.path)
	current, err := inspectDirectory(x.parent, name)
	if err != nil {
		return err
	}
	if !current.matches(x.previous) {
		return errors.New("extraction destination changed during preparation")
	}
	return nil
}

func (x extraction) verifyReplacement(project *config.Project) error {
	if x.previous != nil {
		if err := protectLocalSources(project, x.path, x.previousDirs); err != nil {
			return err
		}
	}
	return x.verifyBaseline()
}

func (x *extraction) prepareReplacement(ctx context.Context, project *config.Project) error {
	if err := x.verifyBaseline(); err != nil {
		return err
	}
	if x.previous == nil {
		return nil
	}
	tree, err := snapshotBackup(ctx, x.parent, filepath.Base(x.path))
	if err != nil {
		return err
	}
	if !tree.Stamp.matches(x.previous) {
		return errors.New("extraction destination changed during preparation")
	}
	x.previousTree = tree
	x.previousDirs = tree.appendDirectoryInfos(nil)
	return x.verifyReplacement(project)
}

func (f Fetcher) extractLocked(ctx context.Context, x extraction, result *Result, project *config.Project) error {
	if err := x.verifyBaseline(); err != nil {
		return err
	}
	snapshot, _, _, err := x.read()
	if err != nil {
		return err
	}
	archiveParent, err := safepath.OpenParent(result.Path, false)
	if err != nil {
		return err
	}
	defer archiveParent.Close()
	archiveName := filepath.Base(result.Path)
	archive, err := inspect(ctx, archiveParent, archiveName, true)
	if err != nil {
		return err
	}
	if archive == nil || archive.links != 1 {
		return errors.New("archive is missing or has hard links")
	}
	if err := safepath.VerifyParent(result.Path, archiveParent); err != nil {
		return err
	}

	parent := x.parent
	parentID, err := safepath.ParentIdentity(parent)
	if err != nil {
		return err
	}
	destination := filepath.Base(x.path)
	previous := x.previous

	next := extractionIntent{
		Success: extractionSuccess{
			Owner:             ownership{Name: x.name, Parent: parentID, Generation: rand.Text()},
			ArchivePath:       result.Path,
			ArchiveGeneration: result.Generation,
			Archive:           archive.fingerprint,
		},
		Previous:      previous,
		PreviousEmpty: x.previousTree != nil && len(x.previousTree.Children) == 0,
		PreviousTree:  x.previousTree,
	}
	staged, err := stageExtraction(ctx, parent, next.stage(), destination, archiveParent, archiveName, archive)
	if err != nil {
		return fmt.Errorf("stage archive: %w", err)
	}
	next.Stage = *staged
	next.Success.Directory = staged.ID
	removeStage := true
	defer func() {
		if removeStage {
			_ = removeExtractionTree(context.WithoutCancel(ctx), parent, next.stage(), staged)
		}
	}()
	if err := runExtractionCheckpoint(f.extractCheckpoint, extractionStaged); err != nil {
		return err
	}
	if err := safepath.VerifyParent(result.Path, archiveParent); err != nil {
		return err
	}
	if err := verifyContents(ctx, archiveParent, archiveName, archive); err != nil {
		return err
	}

	if snapshot.ID == "" {
		snapshot, err = x.lock.Initialize()
		if err != nil {
			return err
		}
	}
	entries := replacementEntries{destination: previous, stage: staged}
	if err := x.verify(parent, next, entries); err != nil {
		return err
	}
	if err := setRecord(&snapshot.Recovery, x.key(), next); err != nil {
		return err
	}
	// Once the journal can reference the stage, recovery owns its cleanup.
	removeStage = false
	if err := x.lock.Publish(snapshot.Records); err != nil {
		return err
	}
	if err := runExtractionCheckpoint(f.extractCheckpoint, extractionJournaled); err != nil {
		return err
	}
	if previous != nil {
		if f.Warn != nil {
			f.Warn(x.path)
		}
		if err := x.verifyReplacement(project); err != nil {
			return err
		}
		if _, err := verifyBackup(ctx, parent, destination, next, false); err != nil {
			return err
		}
		if err := x.verify(parent, next, entries); err != nil {
			return err
		}
		if err := safepath.RenameExclusive(parent, destination, parent, next.backup()); err != nil {
			return fmt.Errorf("back up extraction destination: %w", err)
		}
		entries.destination, entries.backup = nil, previous
		if err := runExtractionCheckpoint(f.extractCheckpoint, extractionBackedUp); err != nil {
			return err
		}
	}
	if err := x.verify(parent, next, entries); err != nil {
		return err
	}
	if err := safepath.RenameExclusive(parent, next.stage(), parent, destination); err != nil {
		return fmt.Errorf("publish extraction: %w", err)
	}
	if err := runExtractionCheckpoint(f.extractCheckpoint, extractionPublished); err != nil {
		return err
	}
	if err := x.finish(ctx, &snapshot.Records, parent, next, requireExtractionPublication, f.extractCheckpoint); err != nil {
		return err
	}
	result.Extracted = true
	return nil
}

func stageExtraction(ctx context.Context, parent *os.Root, stageName, wrapper string, archiveParent *os.Root, archiveName string, expected *entry) (*directoryStamp, error) {
	archive, err := archiveParent.OpenFile(archiveName, os.O_RDONLY|safepath.Nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer archive.Close()
	info, err := archive.Stat()
	if err != nil {
		return nil, err
	}
	if !sameEntry(expected.info, info) {
		return nil, errors.New("archive changed before extraction")
	}
	workName := stageName + "-work"
	if err := parent.Mkdir(workName, 0o700); err != nil {
		return nil, err
	}
	work, err := safepath.OpenChild(parent, workName, false)
	if err != nil {
		return nil, err
	}
	created, err := safepath.ParentIdentity(work)
	if err != nil {
		work.Close()
		return nil, err
	}
	defer func() {
		work.Close()
		if current, err := inspectDirectory(parent, workName); err == nil && current != nil && current.ID == created {
			_ = removeExtractionTree(context.WithoutCancel(ctx), parent, workName, current)
		}
	}()
	if err := expandArchive(ctx, archive, info.Size(), work); err != nil {
		return nil, err
	}
	names, err := fs.ReadDir(work.FS(), ".")
	if err != nil {
		return nil, err
	}
	from, name := parent, workName
	if len(names) == 1 && names[0].Name() == wrapper && names[0].IsDir() {
		from, name = work, wrapper
	} else {
		if err := work.Chmod(".", 0o755); err != nil {
			return nil, err
		}
		work.Close()
	}
	payload, err := inspectDirectory(from, name)
	if err != nil {
		return nil, err
	}
	if payload == nil || (from == parent && payload.ID != created) {
		return nil, errors.New("extraction work directory changed")
	}
	if err := safepath.RenameExclusive(from, name, parent, stageName); err != nil {
		return nil, err
	}
	current, err := inspectDirectory(parent, stageName)
	if err != nil {
		return nil, err
	}
	if !current.matches(payload) {
		return nil, errors.New("staged extraction changed")
	}
	return current, nil
}

func removeExtractionTree(ctx context.Context, parent *os.Root, name string, expected *directoryStamp) error {
	if err := verifyTreeVolume(ctx, parent, name); err != nil {
		return err
	}
	current, err := inspectDirectory(parent, name)
	if err != nil {
		return err
	}
	if !current.matches(expected) {
		return fmt.Errorf("directory %q changed before cleanup", name)
	}
	return parent.RemoveAll(name)
}

// verifyTreeVolume refuses to walk or remove directories mounted from
// elsewhere. WalkDir does not follow symlinks in a managed tree.
func verifyTreeVolume(ctx context.Context, parent *os.Root, name string) error {
	volume, err := volumeAt(parent, ".")
	if err != nil {
		return err
	}
	root, err := safepath.OpenChild(parent, name, false)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil || !entry.IsDir() {
			return err
		}
		value, err := volumeAt(root, path)
		if err != nil {
			return err
		}
		if value != volume {
			return fmt.Errorf("extraction directory %q crosses a filesystem mount", filepath.Join(name, path))
		}
		return nil
	})
}

func volumeAt(root *os.Root, path string) (string, error) {
	file, err := root.OpenFile(path, os.O_RDONLY|safepath.Nonblock, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path %q changed: expected a directory", path)
	}
	return directoryVolume(file, info)
}

func extractionError(name, path string, err error) error {
	return fmt.Errorf("download %q extraction destination %q: %w", name, path, err)
}
