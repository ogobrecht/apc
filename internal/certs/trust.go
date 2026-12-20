package certs

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ogobrecht/apc/internal/projectstate"
)

// TrustResult records an installation or skip for a current-user store or browser.
type TrustResult struct {
	Store    string
	Scope    string
	Identity string
	Skip     string
	Err      error
}

type trustInstaller struct {
	ctx      context.Context
	rootFile string
	identity string
	report   func(TrustResult)
	failures int
}

// ReadRoot validates an existing project CA without changing certificate files or state.
func ReadRoot(ctx context.Context, dir string) (*x509.Certificate, error) {
	w := workflow{ctx: ctx, root: rootPaths(dir), now: time.Now().UTC().Truncate(time.Second)}
	root, err := w.observe(w.root)
	if err != nil {
		return nil, caError(err)
	}
	// Maintenance records the intent before publishing either root file and
	// clears it after both are verified. Read state after observing the files
	// so a pair seen halfway through publication cannot bypass the intent check.
	snapshot, err := projectstate.Read(dir)
	if err != nil && !errors.Is(err, projectstate.ErrMissing) {
		return nil, fmt.Errorf("check certificate publication state: %w. See the CA recovery procedure in docs/implementation.md", err)
	}
	w.records = snapshot.Records
	pending, err := w.loadPublication()
	if err != nil {
		return nil, fmt.Errorf("check certificate publication state: %w. See the CA recovery procedure in docs/implementation.md", err)
	}
	if pending != nil && pending.Service == "" {
		return nil, errors.New("project CA publication was interrupted. Run `apc certs` to resume it. See the CA recovery procedure in docs/implementation.md")
	}

	ca, err := w.authority(root)
	if err != nil {
		return nil, caError(err)
	}
	if ca.cert == nil {
		return nil, errors.New("project CA is missing. Run `apc certs` to create it")
	}
	if !root.current[keyRole].file.Private {
		return nil, fmt.Errorf("project CA private key %q has unsafe permissions. See the CA recovery procedure in docs/implementation.md", w.root[keyRole])
	}
	return ca.cert, nil
}

// InstallTrust installs only the verified public project root in supported user stores.
func InstallTrust(ctx context.Context, root *x509.Certificate, report func(TrustResult)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "apc-trust-*")
	if err != nil {
		return fmt.Errorf("stage public root: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "root-ca.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw}), 0o600); err != nil {
		return fmt.Errorf("stage public root: %w", err)
	}
	installer := trustInstaller{
		ctx: ctx, rootFile: path, identity: fmt.Sprintf("APC project CA %x", sha256.Sum256(root.Raw)), report: report,
	}
	installer.install()
	if err := ctx.Err(); err != nil {
		return err
	}
	if installer.failures > 0 {
		return fmt.Errorf("%d trust target(s) failed. Resolve the reported errors and rerun `apc certs-install-root`. See docs/implementation.md for recovery", installer.failures)
	}
	return nil
}

func (i *trustInstaller) result(store, skip string, err error) {
	if err != nil {
		i.failures++
	}
	if i.report != nil {
		i.report(TrustResult{Store: store, Scope: "current user", Identity: i.identity, Skip: skip, Err: err})
	}
}

func (i *trustInstaller) run(tool string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(i.ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", filepath.Base(tool), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func regularFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%q is not a regular file", path)
	}
	return true, nil
}

func installedFile(paths ...string) string {
	for _, path := range paths {
		if found, _ := regularFile(path); found {
			return path
		}
	}
	return ""
}
