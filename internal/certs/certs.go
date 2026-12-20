// Package certs maintains the root CA and Service certificates for a project.
package certs

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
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
	// KeyPermissionsTightened reports a project CA key whose mode was set to 0600.
	KeyPermissionsTightened
)

// Event reports a file or Service affected by certificate maintenance.
type Event struct {
	Kind    EventKind
	Path    string
	Service string
}

// These indexes identify the certificate and key in a recorded pair.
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
	ctx               context.Context
	lock              *projectstate.Locked
	records           projectstate.Records
	leaves            map[string]paths
	configuredOutputs map[string]bool
	root              paths
	now               time.Time
	report            func(Event)
}

func (w *workflow) emit(kind EventKind, service, path string) {
	if w.report != nil {
		w.report(Event{Kind: kind, Service: service, Path: path})
	}
}

func rootPaths(dir string) paths {
	return paths{
		filepath.Join(dir, "certificates", "root-ca.crt"),
		filepath.Join(dir, "certificates", "root-ca.key"),
	}
}

// Maintain creates or refreshes certificates under the project state lock and returns the verified public root.
// It uses the validated pod name for the Common Name of a newly issued root.
func Maintain(ctx context.Context, dir, podName string, leaves []Leaf, report func(Event)) (*x509.Certificate, error) {
	var rootCertificate *x509.Certificate
	err := projectstate.WithLock(ctx, dir, func(lock *projectstate.Locked) error {
		snapshot, err := lock.Read()
		if err != nil && !errors.Is(err, projectstate.ErrMissing) {
			return err
		}
		w := workflow{
			ctx: ctx, lock: lock, records: snapshot.Records, root: rootPaths(dir),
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
	w.configuredOutputs = make(map[string]bool)
	for _, leaf := range leaves {
		w.configuredOutputs[leaf.Cert] = true
		w.configuredOutputs[leaf.Key] = true
	}
	pending, err := w.loadRecords()
	if err != nil {
		return nil, fmt.Errorf("read certificate records in %q: %w", filepath.Join(dir, projectstate.StateFilename), err)
	}
	if pending != nil && pending.Service == "" {
		if err := w.finish(*pending, material{}); err != nil {
			return nil, caError(err)
		}
	}

	root, err := observePair(w.ctx, w.root)
	if err != nil {
		return nil, caError(err)
	}
	ca, err := root.authority(w.now)
	if err != nil {
		return nil, caError(err)
	}
	if key := root.current[keyRole]; ca.cert != nil && !key.file.Private {
		if runtime.GOOS == "windows" {
			return nil, caError(errors.New("CA private key has unsafe permissions"))
		}
		path := root.paths[keyRole]
		if err := w.tightenRootKey(root); err != nil {
			return nil, fmt.Errorf("project CA: tighten private key permissions on %q: %w. Check the key and set its mode to 0600 (chmod 600), then retry", path, err)
		}
		w.emit(KeyPermissionsTightened, "", path)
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
		data, err := issueRoot(w.now, podName)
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
		previous, recorded := w.leaves[leaf.Service]
		if (!recorded || previous == p.paths) && reusableLeaf(p.pair(), ca, dns, ips, leaf.KeyAlgorithm, w.now) {
			if !recorded {
				if err := w.recordLeafPaths(leaf.Service, p.paths); err != nil {
					return nil, err
				}
				if err := w.lock.Publish(w.records); err != nil {
					return nil, fmt.Errorf("record reused certificate paths for Service %q: %w", leaf.Service, err)
				}
			}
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
		p, err := observePair(w.ctx, paths{leaf.Cert, leaf.Key})
		if err != nil {
			return nil, fmt.Errorf("Service %q: %w", leaf.Service, err)
		}
		plans[i] = p
	}
	return plans, nil
}

func observePair(ctx context.Context, pair paths) (plan, error) {
	p := plan{paths: pair}
	for role, path := range pair {
		current, err := observe(ctx, path, role == keyRole)
		if err != nil {
			return plan{}, fmt.Errorf("inspect certificate output %q: %w", path, err)
		}
		p.current[role] = current
	}
	return p, nil
}

func (p plan) authority(now time.Time) (material, error) {
	cert, key := p.current[certRole], p.current[keyRole]
	if cert.file == nil && key.file == nil {
		return material{}, nil
	}
	if cert.file == nil || key.file == nil {
		return material{}, errors.New("CA certificate and private key are incomplete")
	}
	ca := parsePair(cert.file.pem, key.file.pem)
	if !validCA(ca, now) {
		return material{}, errors.New("CA certificate or private key is invalid, mismatched, or outside its validity period")
	}

	return ca, nil
}

func caError(err error) error {
	return fmt.Errorf("project CA: %w. Restore the matching files or move both root-ca.crt and root-ca.key aside before retrying; see the CA recovery procedure in docs/implementation.md", err)
}
