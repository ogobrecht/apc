// Package certs maintains the root CA and Service certificates for a project.
package certs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/ogobrecht/apc/internal/projectstate"
)

const recordKey = "certificates"

// Leaf defines one Service's desired certificate outputs and additional SANs.
type Leaf struct {
	Service string
	Cert    string
	Key     string
	SANs    []string
}

// EventKind identifies a certificate workflow result.
type EventKind int

const (
	// Replacing warns of a pending overwrite.
	Replacing EventKind = iota
	// Created reports a newly published file.
	Created
	// Refreshed reports a replacement file.
	Refreshed
	// Retained reports a former output left in place after a path change.
	Retained
	// Reload reports a Service whose certificate pair was published.
	Reload
)

// Event reports a file or Service affected by certificate maintenance.
type Event struct {
	Kind    EventKind
	Path    string
	Service string
}

type paths [2]string

type plan struct {
	paths
	current [2]observed
}

func (p plan) pair() material {
	cert, key := p.current[0].file, p.current[1].file
	if cert == nil || key == nil || !key.Private {
		return material{}
	}
	return parsePair(cert.pem, key.pem)
}

// Maintain creates or refreshes certificates under the project state lock.
func Maintain(ctx context.Context, dir string, leaves []Leaf, report func(Event)) error {
	root := paths{
		filepath.Join(dir, "certificates", "root-ca.crt"),
		filepath.Join(dir, "certificates", "root-ca.key"),
	}
	return projectstate.WithLock(ctx, dir, func(lock *projectstate.Locked) error {
		snapshot, err := lock.Read()
		if err != nil && !errors.Is(err, projectstate.ErrMissing) {
			return err
		}
		w := workflow{
			ctx: ctx, lock: lock, records: snapshot.Records, root: root,
			now: time.Now().UTC().Truncate(time.Second), report: report,
		}
		return w.maintain(dir, leaves)
	})
}

func (w *workflow) maintain(dir string, leaves []Leaf) error {
	pending, err := w.loadRecords()
	if err != nil {
		return fmt.Errorf("read certificate records in %q: %w", filepath.Join(dir, ".apc", "state.json"), err)
	}
	if pending != nil && pending.Service == "" {
		if err := w.finish(*pending, material{}); err != nil {
			return caError(err)
		}
	}

	root, err := w.observe(w.root)
	if err != nil {
		return caError(err)
	}
	ca, err := w.authority(root)
	if err != nil {
		return caError(err)
	}
	if pending != nil && pending.Service != "" {
		if ca.cert == nil {
			return caError(errors.New("the project CA is missing during leaf recovery"))
		}
		if err := w.finish(*pending, ca); err != nil {
			return fmt.Errorf("resume certificate publication for Service %q: %w", pending.Service, err)
		}
	}

	// Preflight every configured output before publishing a new pair.
	plans := make([]plan, len(leaves))
	for i, leaf := range leaves {
		plans[i], err = w.observe(paths{leaf.Cert, leaf.Key})
		if err != nil {
			return fmt.Errorf("Service %q: %w", leaf.Service, err)
		}
		for role, path := range plans[i].paths {
			current := plans[i].current[role]
			if current.file != nil {
				if err := w.checkOwner(path, leaf.Service, role, current.parent); err != nil {
					return err
				}
			}
		}
	}
	if ca.cert == nil {
		snapshot, err := w.lock.Initialize()
		if err != nil {
			return err
		}
		w.records = snapshot.Records
		data, err := issue(w.now, "APC project CA", nil, nil, material{})
		if err != nil {
			return caError(err)
		}
		if err := w.publish(root, "", data, material{}); err != nil {
			return caError(err)
		}
		ca = parsePair(data[0], data[1])
	}
	for i, leaf := range leaves {
		dns, ips := desiredSANs(leaf.Service, leaf.SANs)
		p := plans[i]
		if w.owners.Leaves[leaf.Service] == p.paths && validLeaf(p.pair(), ca, dns, ips, w.now) {
			continue
		}
		data, err := issue(w.now, leaf.Service, dns, ips, ca)
		if err != nil {
			return fmt.Errorf("issue certificate for Service %q: %w", leaf.Service, err)
		}
		if err := w.publish(p, leaf.Service, data, ca); err != nil {
			return fmt.Errorf("publish certificates for Service %q: %w", leaf.Service, err)
		}
	}
	return nil
}

func (w *workflow) observe(pair paths) (plan, error) {
	p := plan{paths: pair}
	for i, path := range pair {
		current, err := observe(w.ctx, path, i == 1)
		if err != nil {
			return plan{}, fmt.Errorf("inspect certificate output %q: %w", path, err)
		}
		p.current[i] = current
	}
	return p, nil
}

func (w *workflow) authority(p plan) (material, error) {
	cert, key := p.current[0], p.current[1]
	if w.owners.CA == nil {
		if cert.file != nil || key.file != nil {
			return material{}, errors.New("CA material exists without a matching ownership record")
		}
		return material{}, nil
	}
	if cert.file == nil || key.file == nil {
		return material{}, errors.New("recorded CA material is missing or incomplete")
	}
	ca := p.pair()
	owner := w.owners.CA
	if !validCA(ca, w.now) {
		return material{}, errors.New("CA certificate or private key is invalid, mismatched, expired, or has unsafe key permissions")
	}
	if owner.Paths != p.paths || owner.Parents != [2]string{cert.parent, key.parent} || owner.Fingerprint != sha256.Sum256(ca.cert.Raw) {
		return material{}, errors.New("CA material does not match the project ownership record")
	}
	return ca, nil
}

func caError(err error) error {
	return fmt.Errorf("project CA: %w. Restore the original CA files and ownership record or follow the manual CA recovery procedure in docs/implementation.md", err)
}
