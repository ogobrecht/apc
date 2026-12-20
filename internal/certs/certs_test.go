package certs

import (
	"bytes"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestMaintainReusesLegacyRoot(t *testing.T) {
	const legacyCommonName = "APC project CA"

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	certDir := filepath.Join(dir, "certificates")
	root := paths{filepath.Join(certDir, "root-ca.crt"), filepath.Join(certDir, "root-ca.key")}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	legacy, err := issue(now, legacyCommonName, nil, nil, x509.ECDSA, material{})
	if err != nil {
		t.Fatal(err)
	}
	// Publish a legacy pair to verify reuse under the current CA policy.
	if err := projectstate.WithLock(ctx, dir, func(lock *projectstate.Locked) error {
		w := workflow{ctx: ctx, lock: lock, root: root, now: now}
		return w.publish(observedPair{paths: root}, "", legacy, material{})
	}); err != nil {
		t.Fatalf("publish legacy CA: %v", err)
	}

	leaves := []Leaf{{
		Service:      "web",
		Cert:         filepath.Join(certDir, "leaf-web.crt"),
		Key:          filepath.Join(certDir, "leaf-web.key"),
		KeyAlgorithm: x509.ECDSA,
	}}
	if err := Maintain(ctx, dir, "demo", leaves, nil); err != nil {
		t.Fatalf("issue leaf under the legacy CA: %v", err)
	}
	if err := Maintain(ctx, dir, "demo", leaves, func(event Event) {
		t.Errorf("unexpected certificate event on rerun: %+v", event)
	}); err != nil {
		t.Fatalf("rerun certificate maintenance: %v", err)
	}
	ca, err := ReadRoot(ctx, dir)
	if err != nil {
		t.Fatalf("read reused CA: %v", err)
	}
	if got := ca.Subject.CommonName; got != legacyCommonName {
		t.Errorf("reused CA Common Name = %q, want %q", got, legacyCommonName)
	}
	for role, path := range root {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, legacy[role]) {
			t.Errorf("certificate maintenance changed legacy CA file %q", path)
		}
	}
}
