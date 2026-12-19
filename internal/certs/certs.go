// Package certs maintains the root CA and Service certificates for a project.
package certs

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/ogobrecht/apc/internal/projectstate"
)

// Leaf defines one Service's desired certificate settings.
type Leaf struct {
	Service      string
	Cert         string
	Key          string
	SANs         []string
	KeyAlgorithm x509.PublicKeyAlgorithm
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

// These indexes are also persisted as leaf output roles.
const (
	certRole = iota
	keyRole
)

type paths [2]string

func (p paths) contains(path string) bool {
	return p[certRole] == path || p[keyRole] == path
}

type plan struct {
	paths   paths
	current [2]observed
}

func (p plan) pair() material {
	cert, key := p.current[certRole].file, p.current[keyRole].file
	if cert == nil || key == nil || !key.Private {
		return material{}
	}
	return parsePair(cert.pem, key.pem)
}

type workflow struct {
	ctx     context.Context
	lock    *projectstate.Locked
	records projectstate.Records
	owners  ownership
	root    paths
	now     time.Time
	report  func(Event)
}

func (w *workflow) emit(kind EventKind, service, path string) {
	if w.report != nil {
		w.report(Event{Kind: kind, Service: service, Path: path})
	}
}

// Maintain creates or refreshes certificates under the project state lock and returns the verified public root.
// The pod name is used in the Common Name when issuing a new root.
func Maintain(ctx context.Context, dir, podName string, leaves []Leaf, report func(Event)) (*x509.Certificate, error) {
	root := paths{
		filepath.Join(dir, "certificates", "root-ca.crt"),
		filepath.Join(dir, "certificates", "root-ca.key"),
	}
	var rootCertificate *x509.Certificate
	err := projectstate.WithLock(ctx, dir, func(lock *projectstate.Locked) error {
		snapshot, err := lock.Read()
		if err != nil && !errors.Is(err, projectstate.ErrMissing) {
			return err
		}
		w := workflow{
			ctx: ctx, lock: lock, records: snapshot.Records, root: root,
			now: time.Now().UTC().Truncate(time.Second), report: report,
		}
		rootCertificate, err = w.maintain(dir, podName, leaves)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rootCertificate, nil
}

func (w *workflow) maintain(dir, podName string, leaves []Leaf) (*x509.Certificate, error) {
	pending, err := w.loadRecords()
	if err != nil {
		return nil, fmt.Errorf("read certificate records in %q: %w", filepath.Join(dir, ".apc", "state.json"), err)
	}
	if pending != nil && pending.Service == "" {
		if err := w.finish(*pending, material{}); err != nil {
			return nil, caError(err)
		}
	}

	root, err := w.observe(w.root)
	if err != nil {
		return nil, caError(err)
	}
	ca, err := w.authority(root)
	if err != nil {
		return nil, caError(err)
	}
	if pending != nil && pending.Service != "" {
		if ca.cert == nil {
			return nil, caError(errors.New("the project CA is missing during leaf recovery"))
		}
		if err := w.finish(*pending, ca); err != nil {
			return nil, fmt.Errorf("resume certificate publication for Service %q: %w", pending.Service, err)
		}
	}

	plans, err := w.preflightLeaves(leaves)
	if err != nil {
		return nil, err
	}
	if ca.cert == nil {
		snapshot, err := w.lock.Initialize()
		if err != nil {
			return nil, err
		}
		w.records = snapshot.Records
		const prefix, suffix = "APC project CA (", ")"
		// RFC 5280 limits the Common Name to 64 characters. Validated pod names are ASCII.
		const maxPodNameLength = 64 - len(prefix) - len(suffix)
		commonName := prefix + podName[:min(len(podName), maxPodNameLength)] + suffix
		data, err := issue(w.now, commonName, nil, nil, x509.ECDSA, material{})
		if err != nil {
			return nil, caError(err)
		}
		if err := w.publish(root, "", data, material{}); err != nil {
			return nil, caError(err)
		}
		ca = parsePair(data[certRole], data[keyRole])
	}
	for i, leaf := range leaves {
		dns, ips := desiredSANs(leaf.Service, leaf.SANs)
		p := plans[i]
		if w.owners.Leaves[leaf.Service] == p.paths && reusableLeaf(p.pair(), ca, dns, ips, leaf.KeyAlgorithm, w.now) {
			continue
		}
		data, err := issue(w.now, leaf.Service, dns, ips, leaf.KeyAlgorithm, ca)
		if err != nil {
			return nil, fmt.Errorf("issue certificate for Service %q: %w", leaf.Service, err)
		}
		if err := w.publish(p, leaf.Service, data, ca); err != nil {
			return nil, fmt.Errorf("publish certificates for Service %q: %w", leaf.Service, err)
		}
	}
	return ca.cert, nil
}

// preflightLeaves checks all configured outputs before issuing any new pairs.
func (w *workflow) preflightLeaves(leaves []Leaf) ([]plan, error) {
	plans := make([]plan, len(leaves))
	for i, leaf := range leaves {
		p, err := w.observe(paths{leaf.Cert, leaf.Key})
		if err != nil {
			return nil, fmt.Errorf("Service %q: %w", leaf.Service, err)
		}
		for role, current := range p.current {
			if current.file == nil {
				continue
			}
			if err := w.checkOwner(p.paths[role], leaf.Service, role, current.parent); err != nil {
				return nil, err
			}
		}
		plans[i] = p
	}
	return plans, nil
}

func (w *workflow) observe(pair paths) (plan, error) {
	p := plan{paths: pair}
	for role, path := range pair {
		current, err := observe(w.ctx, path, role == keyRole)
		if err != nil {
			return plan{}, fmt.Errorf("inspect certificate output %q: %w", path, err)
		}
		p.current[role] = current
	}
	return p, nil
}

func (w *workflow) authority(p plan) (material, error) {
	cert, key := p.current[certRole], p.current[keyRole]
	owner := w.owners.CA
	if owner == nil {
		if cert.file != nil || key.file != nil {
			return material{}, errors.New("CA material exists without a matching ownership record")
		}
		return material{}, nil
	}
	if cert.file == nil || key.file == nil {
		return material{}, errors.New("recorded CA material is missing or incomplete")
	}
	ca := p.pair()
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
