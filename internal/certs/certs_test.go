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
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	certDir := filepath.Join(dir, "certificates")
	root := paths{filepath.Join(certDir, "root-ca.crt"), filepath.Join(certDir, "root-ca.key")}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	legacy, err := issue(now, "APC project CA", nil, nil, x509.ECDSA, material{})
	if err != nil {
		t.Fatal(err)
	}
	// Publish the legacy pair with its ownership record, as older APC versions did.
	if err := projectstate.WithLock(ctx, dir, func(lock *projectstate.Locked) error {
		snapshot, err := lock.Initialize()
		if err != nil {
			return err
		}
		w := workflow{ctx: ctx, lock: lock, records: snapshot.Records, root: root, now: now}
		return w.publish(plan{paths: root}, "", legacy, material{})
	}); err != nil {
		t.Fatal(err)
	}

	leaves := []Leaf{{
		Service: "web", Cert: filepath.Join(certDir, "leaf-web.crt"),
		Key: filepath.Join(certDir, "leaf-web.key"), KeyAlgorithm: x509.ECDSA,
	}}
	if _, err := Maintain(ctx, dir, "demo", leaves, nil); err != nil {
		t.Fatal(err)
	}
	ca, err := Maintain(ctx, dir, "demo", leaves, func(event Event) {
		t.Errorf("unexpected certificate event on rerun: %+v", event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if ca.Subject.CommonName != "APC project CA" {
		t.Fatalf("reused CA Common Name = %q, want legacy name", ca.Subject.CommonName)
	}
	got, err := os.ReadFile(root[certRole])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, legacy[certRole]) {
		t.Fatal("rerun changed the legacy root certificate")
	}
}
