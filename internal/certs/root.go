package certs

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// ReadRoot validates an existing project CA without changing certificate files or state.
func ReadRoot(ctx context.Context, dir string) (*x509.Certificate, error) {
	now := time.Now().UTC().Truncate(time.Second)
	root, err := observePair(ctx, rootPaths(dir))
	if err != nil {
		return nil, caError(err)
	}
	// Maintenance records the intent before publishing either root file and
	// clears it after both are verified. Read state after observing the files
	// so a pair seen halfway through publication cannot bypass the intent check.
	pending, err := readPublication(dir, root.paths)
	if err != nil {
		return nil, fmt.Errorf("check certificate publication state: %w. See the CA recovery procedure in docs/implementation.md", err)
	}
	if pending != nil && pending.isRoot() {
		return nil, errors.New("project CA publication was interrupted. Run `apc certs` to resume it. See the CA recovery procedure in docs/implementation.md")
	}

	ca, err := root.authority(now)
	if err != nil {
		return nil, caError(err)
	}
	if ca.cert == nil {
		return nil, errors.New("project CA is missing. Run `apc certs` to create it")
	}
	if !root.current[keyRole].file.Private {
		return nil, fmt.Errorf("project CA private key %q has unsafe permissions. See the CA recovery procedure in docs/implementation.md", root.paths[keyRole])
	}
	return ca.cert, nil
}

func rootPaths(dir string) paths {
	return paths{
		filepath.Join(dir, "certificates", "root-ca.crt"),
		filepath.Join(dir, "certificates", "root-ca.key"),
	}
}

func (p observedPair) authority(now time.Time) (material, error) {
	cert, key := p.current[certRole].file, p.current[keyRole].file
	if cert == nil && key == nil {
		return material{}, nil
	}
	if cert == nil || key == nil {
		return material{}, errors.New("CA certificate and private key are incomplete")
	}
	ca := parsePair(cert.pem, key.pem)
	if !validCA(ca, now) {
		return material{}, errors.New("CA certificate or private key is invalid, mismatched, or outside its validity period")
	}
	return ca, nil
}

func caError(err error) error {
	return fmt.Errorf("project CA: %w. Restore the matching files or move both root-ca.crt and root-ca.key aside before retrying; see the CA recovery procedure in docs/implementation.md", err)
}
