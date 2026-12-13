package certs

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/ogobrecht/apc/internal/safepath"
)

func (w *workflow) publish(p plan, service string, data [2][]byte, ca material) error {
	pending := publication{Service: service}
	for role, path := range p.paths {
		if err := w.lock.Check(); err != nil {
			return err
		}
		next, err := w.stageOutput(path, role == 1, p.current[role], data[role])
		if err != nil {
			return fmt.Errorf("stage certificate output %q: %w", path, err)
		}
		pending.Files[role] = next
	}
	if err := w.checkPublication(pending); err != nil {
		return err
	}
	if err := setRecord(&w.records.Recovery, pending); err != nil {
		return err
	}
	if err := w.lock.Publish(w.records); err != nil {
		return err
	}
	return w.finish(pending, ca)
}

func (w *workflow) stageOutput(path string, key bool, before observed, data []byte) (update, error) {
	dir, err := safepath.OpenParent(path, true)
	if err != nil {
		return update{}, err
	}
	defer dir.Close()
	parent, err := safepath.ParentIdentity(dir)
	if err != nil {
		return update{}, err
	}
	if before.parent != "" && before.parent != parent {
		return update{}, errors.New("output parent changed since preflight")
	}
	next := update{Path: path, Parent: parent, Stage: ".apc-cert-" + rand.Text()}
	if before.file != nil {
		next.Old = &before.file.stamp
	}
	current, err := inspect(w.ctx, dir, filepath.Base(path), key)
	if err != nil {
		return update{}, err
	}
	if !matches(current, next.Old) {
		return update{}, errors.New("output changed since preflight")
	}
	if err := stage(dir, next.Stage, data, key); err != nil {
		return update{}, err
	}
	staged, err := inspect(w.ctx, dir, next.Stage, key)
	if err != nil {
		return update{}, err
	}
	if staged == nil || staged.Digest != sha256.Sum256(data) || (key && !staged.Private) {
		return update{}, errors.New("staged output could not be verified")
	}
	next.New = staged.stamp
	return next, safepath.VerifyParent(path, dir)
}

func (w *workflow) finish(p publication, ca material) error {
	// Check both outputs before resuming either mutation. Process interruption
	// can leave one of the files at its destination and the other staged.
	pair, err := w.publicationPair(p, false)
	if err != nil {
		return err
	}
	if p.Service == "" {
		if !validCA(pair, w.now) {
			return errors.New("staged CA certificate and key are invalid or mismatched")
		}
	} else if pair.cert == nil || pair.cert.CheckSignatureFrom(ca.cert) != nil {
		return errors.New("staged leaf certificate and key are invalid, mismatched, or signed by another CA")
	}
	for role, next := range p.Files {
		if err := w.commitOutput(p.Service, next, role == 1); err != nil {
			return fmt.Errorf("publish certificate output %q: %w", next.Path, err)
		}
	}
	if _, err := w.publicationPair(p, true); err != nil {
		return err
	}
	return w.complete(p, pair)
}

func (w *workflow) publicationPair(p publication, published bool) (material, error) {
	var data [2][]byte
	for role, next := range p.Files {
		dir, err := openOutput(next)
		if err != nil {
			return material{}, fmt.Errorf("open certificate output %q: %w", next.Path, err)
		}
		content, current, err := w.checkOutput(dir, next, role == 1)
		dir.Close()
		if err != nil {
			return material{}, fmt.Errorf("verify certificate output %q: %w", next.Path, err)
		}
		if published && !current {
			return material{}, fmt.Errorf("certificate output %q was not published", next.Path)
		}
		data[role] = content.pem
	}
	return parsePair(data[0], data[1]), nil
}

func openOutput(next update) (*os.Root, error) {
	dir, err := safepath.OpenParent(next.Path, false)
	if err != nil {
		return nil, err
	}
	id, err := safepath.ParentIdentity(dir)
	if err != nil || id != next.Parent {
		dir.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("output parent changed since staging")
	}
	return dir, nil
}

// checkOutput identifies the verified new file and whether it has already moved.
func (w *workflow) checkOutput(dir *os.Root, next update, key bool) (*fileContent, bool, error) {
	current, err := inspect(w.ctx, dir, filepath.Base(next.Path), key)
	if err != nil {
		return nil, false, err
	}
	staged, err := inspect(w.ctx, dir, next.Stage, key)
	if err != nil {
		return nil, false, err
	}
	if matches(current, &next.New) && staged == nil {
		return current, true, nil
	}
	if matches(current, next.Old) && matches(staged, &next.New) {
		return staged, false, nil
	}
	return nil, false, errors.New("output or stage conflicts with the recorded publication. Restore the expected files before retrying")
}

func (w *workflow) commitOutput(service string, next update, key bool) error {
	dir, err := openOutput(next)
	if err != nil {
		return err
	}
	defer dir.Close()
	_, published, err := w.checkOutput(dir, next, key)
	if err != nil || published {
		return err
	}
	if next.Old != nil {
		w.emit(Replacing, service, next.Path)
	}
	if err := w.lock.Check(); err != nil {
		return err
	}
	_, published, err = w.checkOutput(dir, next, key)
	if err != nil || published {
		return err
	}
	if err := safepath.VerifyParent(next.Path, dir); err != nil {
		return err
	}
	name := filepath.Base(next.Path)
	if next.Old == nil {
		if err := safepath.RenameExclusive(dir, next.Stage, dir, name); err != nil {
			return err
		}
		w.emit(Created, service, next.Path)
	} else {
		if err := dir.Rename(next.Stage, name); err != nil {
			return err
		}
		w.emit(Refreshed, service, next.Path)
	}
	return nil
}

func (w *workflow) complete(p publication, pair material) error {
	outputs := paths{p.Files[0].Path, p.Files[1].Path}
	previous := w.owners.Leaves[p.Service]
	if p.Service == "" {
		w.owners.CA = &caOwner{
			Paths: outputs, Parents: [2]string{p.Files[0].Parent, p.Files[1].Parent},
			Fingerprint: sha256.Sum256(pair.cert.Raw),
		}
	} else {
		if w.owners.Leaves == nil {
			w.owners.Leaves = make(map[string]paths)
		}
		if w.owners.Outputs == nil {
			w.owners.Outputs = make(map[string]leafOwner)
		}
		for role, file := range p.Files {
			old := w.owners.Outputs[file.Path]
			oldPair := w.owners.Leaves[old.Service]
			if old.Service != p.Service && slices.Contains(oldPair[:], file.Path) {
				delete(w.owners.Leaves, old.Service)
			}
			w.owners.Outputs[file.Path] = leafOwner{p.Service, role, file.Parent}
		}
		w.owners.Leaves[p.Service] = outputs
	}
	if err := setRecord(&w.records.Ownership, w.owners); err != nil {
		return err
	}
	delete(w.records.Recovery, recordKey)
	if err := w.lock.Publish(w.records); err != nil {
		return err
	}
	if p.Service != "" {
		for _, path := range previous {
			if path != "" && !slices.Contains(outputs[:], path) {
				w.emit(Retained, p.Service, path)
			}
		}
		w.emit(Reload, p.Service, "")
	}
	return nil
}
