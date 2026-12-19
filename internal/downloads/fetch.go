// Package downloads fetches and extracts project files and recovers interrupted publications.
package downloads

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/projectstate"
	"github.com/ogobrecht/apc/internal/safepath"
)

// Mode selects how an existing download target is handled.
type Mode int

const (
	// Startup fetches missing files and recovers interrupted publications.
	Startup Mode = iota
	// ExplicitPull also refreshes existing outputs marked fetch_always.
	ExplicitPull
)

// Result describes which download outputs were published during the operation.
type Result struct {
	Path    string
	Fetched bool
	// ArchiveMissing reports that an existing extraction was reused without its archive.
	ArchiveMissing bool
	// Extracted reports a fresh extraction. A recovered or skipped extraction
	// can already be present when this field is false.
	Extracted bool
	// Generation changes on each publication, including a byte-identical
	// refresh. It is empty for an existing target without matching ownership.
	// It tracks APC publications. Callers must account for edits separately.
	Generation string
}

// TransferProgress observes one attempt to read and stage a download.
type TransferProgress struct {
	Update func(received, total int64) // Total is -1 when the source size is unknown.
	Finish func(err error)             // Called before publication and extraction.
}

func (p TransferProgress) finish(ctx context.Context, err error) {
	if p.Finish == nil {
		return
	}
	if err != nil {
		// HTTP reads can return the cancellation cause instead of ctx.Err().
		err = errors.Join(err, ctx.Err())
	}
	p.Finish(err)
}

// Fetcher downloads one configured file at a time. Callbacks run synchronously
// under the project state lock and must not reenter the fetcher.
type Fetcher struct {
	Client *http.Client      // Defaults to a standard HTTP client.
	Warn   func(path string) // Called before replacing an existing output.
	// Progress starts reporting a transfer before the source is opened.
	Progress func(name string) TransferProgress
	// WarnMissingArchive is called when an existing extraction makes fetching unnecessary.
	WarnMissingArchive func(archive, destination string)

	checkpoint        func(published bool) error
	extractCheckpoint func(extractionPhase) error
}

// Fetch recovers, fetches, and extracts the named download from a validated project.
// An interrupted or failed transfer can be retried from the beginning.
func (f Fetcher) Fetch(ctx context.Context, project *config.Project, name string, mode Mode) (Result, error) {
	download, ok := project.Downloads[name]
	if !ok {
		return Result{}, fmt.Errorf("unknown download %q", name)
	}
	path := download.Target
	if !filepath.IsAbs(path) {
		path = filepath.Join(project.Directory, path)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return Result{}, fmt.Errorf("resolve download %q target: %w", name, err)
	}
	if path == filepath.Dir(path) {
		return Result{}, fmt.Errorf("download %q target %q must be a file path", name, path)
	}
	var destination string
	if download.ExtractTo != nil {
		destination, err = resolveExtractionPath(project.Directory, path, *download.ExtractTo)
		if err != nil {
			return Result{}, extractionError(name, *download.ExtractTo, err)
		}
	}
	refresh := mode == ExplicitPull && download.FetchAlways
	var result Result
	err = projectstate.WithLock(ctx, project.Directory, func(lock *projectstate.Locked) error {
		x := extraction{lock: lock, path: destination, name: name}
		reuseExtraction := false
		if destination != "" {
			if err := x.recover(ctx); err != nil {
				return extractionError(name, destination, err)
			}
			parent, previous, err := observeExtraction(destination)
			if err != nil {
				return extractionError(name, destination, err)
			}
			defer parent.Close()
			x.parent, x.previous = parent, previous
			reuseExtraction = previous != nil && !refresh
			if !reuseExtraction {
				if err := x.prepareReplacement(ctx, project); err != nil {
					return extractionError(name, destination, err)
				}
			}
		}
		checkExtraction := func() error {
			if x.parent == nil || reuseExtraction {
				return nil
			}
			if err := x.verifyReplacement(project); err != nil {
				return extractionError(name, destination, err)
			}
			return nil
		}
		fetched, err := f.fetchLocked(ctx, lock, project.Directory, name, path, download, refresh, reuseExtraction, checkExtraction)
		if err != nil {
			return fmt.Errorf("download %q target %q: %w", name, path, err)
		}
		result = fetched
		if reuseExtraction {
			if err := x.verifyBaseline(); err != nil {
				return extractionError(name, destination, err)
			}
			if result.ArchiveMissing && f.WarnMissingArchive != nil {
				f.WarnMissingArchive(path, destination)
			}
			return nil
		}
		if destination != "" {
			if err := f.extractLocked(ctx, x, &result, project); err != nil {
				return extractionError(name, destination, err)
			}
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func (f Fetcher) fetchLocked(ctx context.Context, lock *projectstate.Locked, configDir, name, path string, download config.Download, refresh, reuseExtraction bool, checkExtraction func() error) (Result, error) {
	snapshot, err := lock.Read()
	if err != nil && !errors.Is(err, projectstate.ErrMissing) {
		return Result{}, err
	}
	key := "download.target:" + path
	owner, pending, err := readRecords(snapshot.Records, key)
	if err != nil {
		return Result{}, err
	}
	targetName := filepath.Base(path)
	dir, err := safepath.OpenParent(path, false)
	if err != nil && (!errors.Is(err, os.ErrNotExist) || pending != nil) {
		return Result{}, fmt.Errorf("open target parent: %w", err)
	}
	defer func() {
		if dir != nil {
			dir.Close()
		}
	}()
	var target *entry
	if dir != nil {
		if pending != nil {
			if pending.Owner.Name != name {
				return Result{}, fmt.Errorf("restore download name %q to recover its pending publication", pending.Owner.Name)
			}
			if err := resolveIntent(ctx, lock, &snapshot.Records, key, path, dir, *pending, false); err != nil {
				return Result{}, err
			}
			owner, _, err = readRecords(snapshot.Records, key)
			if err != nil {
				return Result{}, err
			}
		}
		target, err = inspect(ctx, dir, targetName, false)
		if err != nil {
			return Result{}, err
		}
	}

	var parentID string
	if target != nil {
		if target.links != 1 {
			return Result{}, errors.New("unsafe target: file has hard links")
		}
		parentID, err = safepath.ParentIdentity(dir)
		if err != nil {
			return Result{}, err
		}
		if !refresh {
			if err := safepath.VerifyParent(path, dir); err != nil {
				return Result{}, err
			}
			result := Result{Path: path}
			if owner.Name == name && owner.Parent == parentID {
				result.Generation = owner.Generation
			}
			return result, nil
		}
		previous, err := inspect(ctx, dir, targetName, true)
		if err != nil {
			return Result{}, err
		}
		if previous == nil || !sameEntry(target.info, previous.info) || previous.links != 1 {
			return Result{}, errors.New("target changed before transfer")
		}
		target = previous
	} else if reuseExtraction {
		return Result{Path: path, ArchiveMissing: true}, nil
	}

	sourcePath, err := config.ResolveDownloadSource(configDir, download.Source)
	if err != nil {
		return Result{}, fmt.Errorf("source: %w", err)
	}
	var next intent
	stageTransfer := func() (_ os.FileInfo, _ string, err error) {
		transferCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		var progress TransferProgress
		if f.Progress != nil {
			progress = f.Progress(name)
			defer func() { progress.finish(transferCtx, err) }()
		}
		input, err := f.openSource(transferCtx, sourcePath)
		if err != nil {
			return nil, "", fmt.Errorf("open source: %w", err)
		}
		defer func() {
			if input.ReadCloser != nil {
				input.Close()
			}
		}()
		if dir == nil {
			dir, err = safepath.OpenParent(path, true)
			if err != nil {
				return nil, "", fmt.Errorf("create target parent: %w", err)
			}
		}
		if parentID == "" {
			parentID, err = safepath.ParentIdentity(dir)
			if err != nil {
				return nil, "", err
			}
		}
		next = intent{Owner: ownership{Name: name, Generation: rand.Text(), Parent: parentID}}
		if target != nil {
			next.Previous = &target.fingerprint
		}
		return writeStage(transferCtx, dir, next.stage(), &input, progress.Update)
	}
	created, digest, err := stageTransfer()
	if err != nil {
		return Result{}, err
	}
	stageName := next.stage()
	// Preserve the stage when its identity or link count cannot be verified.
	staged, err := inspect(ctx, dir, stageName, false)
	if err != nil {
		return Result{}, err
	}
	if staged == nil || staged.links != 1 || !os.SameFile(created, staged.info) {
		return Result{}, errors.New("staged download changed")
	}
	staged.SHA256 = digest
	next.Next = staged.fingerprint
	removeStage := true
	defer func() {
		if removeStage {
			removeStageIfSame(dir, stageName, created)
		}
	}()

	if err := checkExtraction(); err != nil {
		return Result{}, err
	}
	if snapshot.ID == "" {
		snapshot, err = lock.Initialize()
		if err != nil {
			return Result{}, err
		}
	}
	// Once the journal can reference the stage, recovery owns its cleanup.
	removeStage = false
	if err := publishIntent(lock, &snapshot.Records, key, next); err != nil {
		return Result{}, err
	}
	if f.checkpoint != nil {
		if err := f.checkpoint(false); err != nil {
			return Result{}, err
		}
	}
	if target != nil && f.Warn != nil {
		f.Warn(path)
	}
	if err := verifyContents(ctx, dir, stageName, staged); err != nil {
		return Result{}, err
	}
	if err := verifyContents(ctx, dir, targetName, target); err != nil {
		return Result{}, err
	}
	if err := checkExtraction(); err != nil {
		return Result{}, err
	}
	if err := verifyMutation(ctx, lock, path, dir, targetName, target, stageName, staged); err != nil {
		return Result{}, err
	}
	if target == nil {
		// Link publishes the complete file without replacing an occupant
		// that appeared after the absence check.
		err = dir.Link(stageName, targetName)
	} else {
		err = dir.Rename(stageName, targetName)
	}
	if err != nil {
		return Result{}, fmt.Errorf("publish download: %w", err)
	}
	if f.checkpoint != nil {
		if err := f.checkpoint(true); err != nil {
			return Result{}, err
		}
	}
	if err := resolveIntent(ctx, lock, &snapshot.Records, key, path, dir, next, true); err != nil {
		return Result{}, err
	}
	return Result{Path: path, Fetched: true, Generation: next.Owner.Generation}, nil
}

// writeStage closes the input after attempting the transfer. It cleans up a
// failed transfer when the stage name still points to the file it created.
func writeStage(ctx context.Context, dir *os.Root, name string, input *source, report func(received, total int64)) (os.FileInfo, string, error) {
	file, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("create download stage: %w", err)
	}
	created, statErr := file.Stat()
	complete := false
	defer func() {
		if !complete && created != nil {
			removeStageIfSame(dir, name, created)
		}
	}()
	digest, transferErr := transfer(ctx, *input, file, report)
	closeSourceErr := input.Close()
	input.ReadCloser = nil
	if err := errors.Join(statErr, transferErr, closeSourceErr, file.Close()); err != nil {
		return nil, "", fmt.Errorf("stage download: %w", err)
	}
	complete = true
	return created, digest, nil
}

func removeStageIfSame(dir *os.Root, name string, created os.FileInfo) {
	if current, err := dir.Lstat(name); err == nil && os.SameFile(created, current) {
		_ = dir.Remove(name)
	}
}

func verifyContents(ctx context.Context, dir *os.Root, name string, expected *entry) error {
	current, err := inspect(ctx, dir, name, expected != nil)
	if err != nil {
		return err
	}
	if current == nil && expected == nil {
		return nil
	}
	if current == nil || expected == nil || !current.matches(&expected.fingerprint) || current.links != expected.links {
		return fmt.Errorf("file %q changed before download publication", name)
	}
	return nil
}

func transfer(ctx context.Context, input source, file *os.File, report func(received, total int64)) (string, error) {
	digest := sha256.New()
	writers := []io.Writer{file, digest}
	if report != nil {
		report(0, input.size)
		writers = append(writers, &progressWriter{report: report, total: input.size})
	}
	count, err := io.Copy(io.MultiWriter(writers...), contextReader{ctx, input})
	if err != nil {
		return "", err
	}
	if input.size >= 0 && count != input.size {
		return "", fmt.Errorf("source length changed: received %d bytes, expected %d", count, input.size)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

type progressWriter struct {
	report   func(received, total int64)
	total    int64
	received int64
}

func (w *progressWriter) Write(data []byte) (int, error) {
	w.received += int64(len(data))
	w.report(w.received, w.total)
	return len(data), nil
}
