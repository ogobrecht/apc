package certs

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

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
