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

type observedPair struct {
	paths   paths
	current [2]observed
}

func (p observedPair) leafMaterial() material {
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

// Maintain creates or refreshes certificates under the project state lock.
// It uses the validated pod name for the Common Name of a newly issued root.
func Maintain(ctx context.Context, dir, podName string, leaves []Leaf, report func(Event)) error {
	return projectstate.WithLock(ctx, dir, func(lock *projectstate.Locked) error {
		snapshot, err := lock.Read()
		if err != nil && !errors.Is(err, projectstate.ErrMissing) {
			return err
		}
		w := workflow{
			ctx: ctx, lock: lock, records: snapshot.Records, root: rootPaths(dir),
			now: time.Now().UTC().Truncate(time.Second), report: report,
		}
		return w.maintain(dir, podName, leaves)
	})
}

func (w *workflow) maintain(dir, podName string, leaves []Leaf) error {
	w.configuredOutputs = make(map[string]bool)
	for _, leaf := range leaves {
		w.configuredOutputs[leaf.Cert] = true
		w.configuredOutputs[leaf.Key] = true
	}
	pending, err := w.loadRecords()
	if err != nil {
		return fmt.Errorf("read certificate records in %q: %w", filepath.Join(dir, projectstate.DirectoryName, projectstate.StateFilename), err)
	}
	if pending != nil && pending.isRoot() {
		if err := w.finish(*pending, material{}); err != nil {
			return caError(err)
		}
	}

	root, err := observePair(w.ctx, w.root)
	if err != nil {
		return caError(err)
	}
	ca, err := root.authority(w.now)
	if err != nil {
		return caError(err)
	}
	if key := root.current[keyRole]; ca.cert != nil && !key.file.Private {
		if runtime.GOOS == "windows" {
			return caError(errors.New("CA private key has unsafe permissions"))
		}
		path := root.paths[keyRole]
		if err := w.tightenRootKey(root); err != nil {
			return fmt.Errorf("project CA: tighten private key permissions on %q: %w. Check the key and set its mode to 0600 (chmod 600), then retry", path, err)
		}
		w.emit(KeyPermissionsTightened, "", path)
	}
	if pending != nil && !pending.isRoot() {
		if ca.cert == nil {
			return caError(errors.New("the project CA is missing during leaf recovery"))
		}
		if err := w.finish(*pending, ca); err != nil {
			return fmt.Errorf("resume certificate publication for Service %q: %w", pending.Service, err)
		}
	}

	plans, err := w.preflightLeaves(leaves)
	if err != nil {
		return err
	}
	if ca.cert == nil {
		data, err := issueRoot(w.now, podName)
		if err != nil {
			return caError(err)
		}
		if err := w.publish(root, "", data, material{}); err != nil {
			return caError(err)
		}
		ca = parsePair(data[certRole], data[keyRole])
	}
	for i, leaf := range leaves {
		dns, ips := desiredSANs(leaf.Service, leaf.SANs)
		p := plans[i]
		previous, recorded := w.leaves[leaf.Service]
		if (!recorded || previous == p.paths) && reusableLeaf(p.leafMaterial(), ca, dns, ips, leaf.KeyAlgorithm, w.now) {
			if !recorded {
				if err := w.recordLeafPaths(leaf.Service, p.paths); err != nil {
					return err
				}
				if err := w.lock.Publish(w.records); err != nil {
					return fmt.Errorf("record reused certificate paths for Service %q: %w", leaf.Service, err)
				}
			}
			continue
		}
		data, err := issue(w.now, leaf.Service, dns, ips, leaf.KeyAlgorithm, ca)
		if err != nil {
			return fmt.Errorf("issue certificate for Service %q: %w", leaf.Service, err)
		}
		if err := w.publish(p, leaf.Service, data, ca); err != nil {
			return fmt.Errorf("publish certificates for Service %q: %w", leaf.Service, err)
		}
	}
	return nil
}

// preflightLeaves checks all configured outputs before issuing any new pairs.
func (w *workflow) preflightLeaves(leaves []Leaf) ([]observedPair, error) {
	plans := make([]observedPair, len(leaves))
	for i, leaf := range leaves {
		p, err := observePair(w.ctx, paths{leaf.Cert, leaf.Key})
		if err != nil {
			return nil, fmt.Errorf("Service %q: %w", leaf.Service, err)
		}
		plans[i] = p
	}
	return plans, nil
}

func observePair(ctx context.Context, pair paths) (observedPair, error) {
	p := observedPair{paths: pair}
	for role, path := range pair {
		current, err := observe(ctx, path, role == keyRole)
		if err != nil {
			return observedPair{}, fmt.Errorf("inspect certificate output %q: %w", path, err)
		}
		p.current[role] = current
	}
	return p, nil
}
