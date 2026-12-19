package downloads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ogobrecht/apc/internal/projectstate"
	"github.com/ogobrecht/apc/internal/safepath"
)

type ownership struct {
	Name       string `json:"name"`
	Generation string `json:"generation"`
	Parent     string `json:"parent"`
}

type intent struct {
	Owner    ownership    `json:"owner"`
	Previous *fingerprint `json:"previous,omitempty"`
	Next     fingerprint  `json:"next"`
}

func (i intent) stage() string { return ".apc-download-" + i.Owner.Generation }

func (i intent) valid() bool {
	return i.Owner.valid() && i.Next.valid() && (i.Previous == nil || i.Previous.valid())
}

func (o ownership) valid() bool {
	// crypto/rand.Text produces an opaque generation usable as a filename.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	return o.Name != "" && o.Parent != "" && len(o.Generation) >= 26 &&
		len(o.Generation) <= 128 && strings.Trim(o.Generation, alphabet) == ""
}

type fingerprint struct {
	ID       string    `json:"file_id"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	SHA256   string    `json:"sha256"`
}

func (f *fingerprint) matches(other *fingerprint) bool {
	if f == nil || other == nil {
		return f == other
	}
	return f.ID == other.ID && f.Size == other.Size && f.Modified.Equal(other.Modified) && f.SHA256 == other.SHA256
}

func (f fingerprint) valid() bool {
	digest, err := hex.DecodeString(f.SHA256)
	return f.ID != "" && f.Size >= 0 && !f.Modified.IsZero() && err == nil && len(digest) == sha256.Size
}

type entry struct {
	fingerprint
	info  os.FileInfo
	links uint64
}

func (e *entry) matches(f *fingerprint) bool {
	if e == nil {
		return f == nil
	}
	return e.fingerprint.matches(f)
}

func inspect(ctx context.Context, dir *os.Root, name string, hash bool) (*entry, error) {
	return inspectFile(ctx, dir, name, hash, safepath.ExactEntry)
}

func inspectFile(ctx context.Context, dir *os.Root, name string, hash bool, stat func(*os.Root, string) (os.FileInfo, error)) (*entry, error) {
	before, err := stat(dir, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("unsafe path %q: expected a regular file", name)
	}
	file, err := dir.OpenFile(name, os.O_RDONLY|safepath.Nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !sameEntry(before, info) {
		return nil, fmt.Errorf("file %q changed while opening", name)
	}
	id, links, err := safepath.Identify(file, info)
	if err != nil {
		return nil, err
	}
	e := &entry{
		fingerprint: fingerprint{ID: id, Size: info.Size(), Modified: info.ModTime()},
		info:        info,
		links:       links,
	}
	if hash {
		digest := sha256.New()
		if _, err := io.Copy(digest, contextReader{ctx, file}); err != nil {
			return nil, err
		}
		e.SHA256 = hex.EncodeToString(digest.Sum(nil))
	}
	current, err := stat(dir, name)
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	_, currentLinks, err := safepath.Identify(file, after)
	if err != nil {
		return nil, err
	}
	if !sameEntry(info, current) || !sameEntry(info, after) || currentLinks != links || links == 0 {
		return nil, fmt.Errorf("file %q changed while reading", name)
	}
	return e, nil
}

func sameEntry(a, b os.FileInfo) bool {
	return a.Mode().IsRegular() && a.Mode() == b.Mode() && os.SameFile(a, b) &&
		a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func readRecords(records projectstate.Records, key string) (ownership, *intent, error) {
	var owner ownership
	if raw, ok := records.Ownership[key]; ok {
		if err := json.Unmarshal(raw, &owner); err != nil || !owner.valid() {
			return ownership{}, nil, errors.New("invalid download ownership record")
		}
	}
	var pending *intent
	if raw, ok := records.Recovery[key]; ok {
		if err := json.Unmarshal(raw, &pending); err != nil || pending == nil || !pending.valid() {
			return ownership{}, nil, errors.New("invalid download recovery record")
		}
	}
	return owner, pending, nil
}

func publishIntent(lock *projectstate.Locked, records *projectstate.Records, key string, pending intent) error {
	if err := setRecord(&records.Recovery, key, pending); err != nil {
		return err
	}
	return lock.Publish(*records)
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

func resolveIntent(ctx context.Context, lock *projectstate.Locked, records *projectstate.Records, key, path string, dir *os.Root, pending intent, requirePublished bool) error {
	conflict := errors.New("download recovery preserved both entries because the target or staged file changed")
	parent, err := safepath.ParentIdentity(dir)
	if err != nil {
		return err
	}
	if parent != pending.Owner.Parent {
		return errors.New("download recovery conflict: target parent changed")
	}
	stageName := pending.stage()
	staged, err := inspect(ctx, dir, stageName, true)
	if err != nil {
		return err
	}
	if staged != nil && !staged.matches(&pending.Next) {
		return conflict
	}
	targetName := filepath.Base(path)
	target, err := inspect(ctx, dir, targetName, true)
	if err != nil {
		return err
	}

	published := target != nil && target.matches(&pending.Next)
	if requirePublished && !published {
		return conflict
	}
	switch {
	case published && staged == nil && target.links == 1:
		// Rename consumed the stage, or the first publication removed its
		// sibling link before the ownership snapshot was written.
	case published && staged != nil && pending.Previous == nil &&
		target.links == 2 && staged.links == 2 && os.SameFile(target.info, staged.info):
		// First publication created the target but has yet to remove the stage.
	case !published && target.matches(pending.Previous) &&
		(target == nil || target.links == 1) && (staged == nil || staged.links == 1):
		// Publication did not happen. The old bytes and generation still apply.
	default:
		return conflict
	}

	if err := verifyMutation(ctx, lock, path, dir, targetName, target, stageName, staged); err != nil {
		return err
	}
	if staged != nil {
		if err := dir.Remove(stageName); err != nil {
			return fmt.Errorf("remove verified download stage: %w", err)
		}
	}
	if published {
		if err := setRecord(&records.Ownership, key, pending.Owner); err != nil {
			return err
		}
	}
	delete(records.Recovery, key)
	return lock.Publish(*records)
}

func verifyMutation(ctx context.Context, lock *projectstate.Locked, path string, dir *os.Root, targetName string, target *entry, stageName string, stage *entry) error {
	if err := lock.Check(); err != nil {
		return err
	}
	if err := safepath.VerifyParent(path, dir); err != nil {
		return err
	}
	if err := verifyEntry(ctx, dir, stageName, stage); err != nil {
		return err
	}
	return verifyEntry(ctx, dir, targetName, target)
}

func verifyEntry(ctx context.Context, dir *os.Root, name string, expected *entry) error {
	current, err := inspect(ctx, dir, name, false)
	if err != nil {
		return err
	}
	if current == nil && expected == nil {
		return nil
	}
	if current == nil || expected == nil || !sameEntry(current.info, expected.info) || current.links != expected.links {
		return fmt.Errorf("file %q changed before download publication or recovery", name)
	}
	return ctx.Err()
}
