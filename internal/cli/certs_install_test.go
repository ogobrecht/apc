package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestCertificateCommandArguments(t *testing.T) {
	out, _, err := runCertificateCommand(t, "certs", "--help")
	if err != nil || strings.Contains(out, "--install") {
		t.Fatalf("unexpected certs help: %v\n%s", err, out)
	}
	if _, _, err := runCertificateCommand(t, "certs", "--install"); err == nil || !strings.Contains(err.Error(), "unknown flag: --install") {
		t.Fatalf("expected --install rejection, got %v", err)
	}
	if _, _, err := runCertificateCommand(t, "certs-install-root", "extra"); err == nil || !strings.Contains(err.Error(), "extra") {
		t.Fatalf("expected positional argument rejection, got %v", err)
	}
}

func fakeLinuxTrustTools(t *testing.T) (home, importLog string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("uses a Linux browser and NSS fixture")
	}
	home = t.TempDir()
	bin := filepath.Join(home, "bin")
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_DIRS", filepath.Join(home, "desktop"))
	t.Setenv("PATH", bin)
	importLog = filepath.Join(home, "imports")
	t.Setenv("APC_TEST_IMPORTS", importLog)
	t.Setenv("APC_TEST_RETRY", "")
	for _, name := range []string{"bin", ".pki/nssdb", "data/pki/nssdb", ".mozilla/firefox/fresh", "config/mozilla/firefox/failed"} {
		if err := os.MkdirAll(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".pki/nssdb/cert9.db", "data/pki/nssdb/cert9.db", "config/mozilla/firefox/failed/cert9.db"} {
		writeCertFixture(t, filepath.Join(home, name), nil)
	}
	writeCertFixture(t, filepath.Join(home, ".mozilla/firefox/profiles.ini"), []byte(
		"[Profile0]\nIsRelative=1\nPath=fresh\n"))
	writeCertFixture(t, filepath.Join(home, "config/mozilla/firefox/profiles.ini"), []byte(
		"[Profile0]\nIsRelative=0\nPath="+filepath.Join(home, "config/mozilla/firefox/failed")+"\n"))
	for name, script := range map[string]string{
		"google-chrome": "#!/bin/sh\nexit 0\n",
		"firefox":       "#!/bin/sh\nexit 0\n",
		"certutil": `#!/bin/sh
[ "$1" = -d ] && [ "$3" = -A ] && [ "$4" = -t ] && [ "$5" = C,, ] &&
[ "$6" = -n ] && [ "$8" = -i ] || exit 2
printf '%s\n' "$2" >> "$APC_TEST_IMPORTS"
[ "$(/bin/cat "$9")" = "$APC_TEST_PUBLIC_ROOT" ] || exit 3
if [ "${2##*/}" = failed ] && [ -z "$APC_TEST_RETRY" ]; then
    printf 'NSS fixture denied import\n' >&2
    exit 1
fi
`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home, importLog
}

func installRoot(t *testing.T, dir string) (string, string, error) {
	t.Helper()
	return runCertificateCommand(t, "certs-install-root", "--config", filepath.Join(dir, "project.toml"))
}

func TestCertsInstallRootLinux(t *testing.T) {
	home, importLog := fakeLinuxTrustTools(t)
	discovered := certProjectDir(t)
	writeCertFixture(t, filepath.Join(discovered, "apc.toml"), readCertFixture(t, filepath.Join(discovered, "project.toml")))
	t.Chdir(discovered)
	if _, _, err := runCertificateCommand(t, "certs-install-root"); err == nil || !strings.Contains(err.Error(), "Run `apc certs`") {
		t.Fatalf("expected missing CA guidance for the discovered project, got %v", err)
	}
	assertMissingFile(t, filepath.Join(discovered, "certificates"))
	assertMissingFile(t, filepath.Join(discovered, projectstate.DirectoryName, projectstate.StateFilename))
	assertMissingFile(t, filepath.Join(discovered, projectstate.DirectoryName, projectstate.LockFilename))
	assertMissingFile(t, importLog)

	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\n")
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	assertMissingFile(t, importLog)
	certDir := filepath.Join(dir, "certificates")
	badLeaf := filepath.Join(certDir, "leaf-web.crt")
	writeCertFixture(t, badLeaf, []byte("invalid leaf"))
	leafKey := filepath.Join(certDir, "leaf-web.key")
	removeCertFixture(t, leafKey)
	expectPublicRoot(t, dir)
	assertUnchanged := snapshotCertificateFiles(t, dir)

	out, diagnostics, err := installRoot(t, dir)
	if err == nil || !strings.Contains(err.Error(), "install project CA") || !strings.Contains(err.Error(), "rerun `apc certs-install-root`") {
		t.Fatalf("expected installation error, got %v\n%s\n%s", err, out, diagnostics)
	}
	assertUnchanged()
	assertMissingFile(t, leafKey)
	for _, message := range []string{"current user", "Skipped Microsoft Edge:", "fresh", "uninitialized", "Installed", "NSS fixture denied import"} {
		if !strings.Contains(out+diagnostics, message) {
			t.Errorf("missing %q in reports\n%s\n%s", message, out, diagnostics)
		}
	}
	imports := readCertFixture(t, importLog)
	want := "sql:" + filepath.Join(home, ".pki/nssdb") + "\nsql:" + filepath.Join(home, "config/mozilla/firefox/failed") + "\n"
	if string(imports) != want {
		t.Fatalf("wrong stores: %q, want %q", imports, want)
	}
	t.Setenv("APC_TEST_RETRY", "1")
	if err := os.WriteFile(filepath.Join(home, "bin", "microsoft-edge"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Discovery also works with a valid pair when publication state is absent.
	writeCertFixture(t, filepath.Join(dir, "apc.toml"), readCertFixture(t, filepath.Join(dir, "project.toml")))
	removeCertFixture(t, filepath.Join(dir, projectstate.DirectoryName, projectstate.StateFilename))
	removeCertFixture(t, filepath.Join(dir, projectstate.DirectoryName, projectstate.LockFilename))
	assertUnchanged = snapshotCertificateFiles(t, dir)
	t.Chdir(dir)
	out, diagnostics, err = runCertificateCommand(t, "certs-install-root")
	if err != nil {
		t.Fatalf("retry after adding Edge: %v\n%s\n%s", err, out, diagnostics)
	}
	if !strings.Contains(out, "Installed Google Chrome and Microsoft Edge NSS Shared DB") {
		t.Fatalf("expected shared NSS installation:\n%s", out)
	}
	assertUnchanged()
	assertMissingFile(t, leafKey)
	assertMissingFile(t, filepath.Join(dir, projectstate.DirectoryName, projectstate.LockFilename))
	imports = readCertFixture(t, importLog)
	if string(imports) != want+want {
		t.Fatalf("retry should still import once into each store: %q", imports)
	}
}

func TestCertsInstallRootRejectsInvalidInputs(t *testing.T) {
	for _, tt := range []struct {
		name, diagnostic string
		change           func(t *testing.T, dir, cert, key string)
	}{
		{"missing key", "incomplete", func(t *testing.T, _, _, key string) {
			removeCertFixture(t, key)
		}},
		{"invalid certificate", "invalid", func(t *testing.T, _, cert, _ string) {
			writeCertFixture(t, cert, []byte("invalid certificate"))
		}},
		{"mismatched key", "mismatched", func(t *testing.T, _, _, key string) {
			other := certProjectDir(t)
			if _, _, err := runCerts(t, other); err != nil {
				t.Fatal(err)
			}
			writeCertFixture(t, key, readCertFixture(t, filepath.Join(other, "certificates", "root-ca.key")))
		}},
		{"unsafe permissions", "unsafe permissions", func(t *testing.T, _, _, key string) {
			if err := os.Chmod(key, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"hard-linked root", "expected exactly one link", func(t *testing.T, dir, cert, _ string) {
			if err := os.Link(cert, filepath.Join(dir, "root-copy.crt")); err != nil {
				t.Fatal(err)
			}
		}},
		{"corrupt state", "check certificate publication state", func(t *testing.T, dir, _, _ string) {
			writeCertFixture(t, filepath.Join(dir, projectstate.DirectoryName, projectstate.StateFilename), []byte("{"))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, importLog := fakeLinuxTrustTools(t)
			dir := certProjectDir(t)
			if _, _, err := runCerts(t, dir); err != nil {
				t.Fatal(err)
			}
			certDir := filepath.Join(dir, "certificates")
			tt.change(t, dir, filepath.Join(certDir, "root-ca.crt"), filepath.Join(certDir, "root-ca.key"))
			assertUnchanged := snapshotCertificateFiles(t, dir)
			if _, _, err := installRoot(t, dir); err == nil || !strings.Contains(err.Error(), tt.diagnostic) ||
				!strings.Contains(err.Error(), "CA recovery") {
				t.Fatalf("expected %q and CA recovery guidance, got %v", tt.diagnostic, err)
			}
			assertMissingFile(t, importLog)
			assertUnchanged()
		})
	}
}

func TestCertsInstallRootDuringInterruptedPublication(t *testing.T) {
	for _, filename := range []string{"root-ca.crt", "root-ca.key", "leaf-web.crt"} {
		t.Run(filename, func(t *testing.T) {
			_, importLog := fakeLinuxTrustTools(t)
			t.Setenv("APC_TEST_RETRY", "1")
			dir := certProjectDir(t)
			writeCertConfig(t, dir, "[certificates.web]\n")
			interruptCertsAfter(t, dir, "Created ", filename)
			if filename == "leaf-web.crt" {
				stages, err := filepath.Glob(filepath.Join(dir, "certificates", ".apc-cert-*"))
				if err != nil || len(stages) != 1 {
					t.Fatalf("expected one staged leaf key, got %v, error %v", stages, err)
				}
				removeCertFixture(t, stages[0])
			}
			expectPublicRoot(t, dir)
			assertUnchanged := snapshotCertificateFiles(t, dir)

			_, _, err := installRoot(t, dir)
			if filename == "leaf-web.crt" {
				if err != nil {
					t.Fatalf("interrupted leaf publication should allow root trust installation: %v", err)
				}
				if len(readCertFixture(t, importLog)) == 0 {
					t.Fatal("expected at least one trust import")
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "project CA publication was interrupted") ||
					!strings.Contains(err.Error(), "Run `apc certs`") {
					t.Fatalf("expected interrupted root publication guidance, got %v", err)
				}
				assertMissingFile(t, importLog)
			}
			assertUnchanged()
		})
	}
}

func expectPublicRoot(t *testing.T, dir string) {
	t.Helper()
	root := readCertFixture(t, filepath.Join(dir, "certificates", "root-ca.crt"))
	t.Setenv("APC_TEST_PUBLIC_ROOT", strings.TrimSuffix(string(root), "\n"))
}

// snapshotCertificateFiles returns a check for changes to certificate files and project state.
func snapshotCertificateFiles(t *testing.T, dir string) func() {
	t.Helper()
	certDir := filepath.Join(dir, "certificates")
	type savedFile struct {
		info os.FileInfo
		data []byte
	}
	files := make(map[string]savedFile)
	entries, err := os.ReadDir(certDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		path := filepath.Join(certDir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		files[path] = savedFile{info, readCertFixture(t, path)}
	}
	stateEntries := []string{projectstate.StateFilename, projectstate.LockFilename}
	for _, name := range stateEntries {
		path := filepath.Join(dir, projectstate.DirectoryName, name)
		info, err := os.Stat(path)
		if err == nil {
			files[path] = savedFile{info, readCertFixture(t, path)}
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		for path, before := range files {
			after, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(before.info, after) || before.info.Mode() != after.Mode() ||
				!before.info.ModTime().Equal(after.ModTime()) || !bytes.Equal(before.data, readCertFixture(t, path)) {
				t.Errorf("trust installation changed %q", path)
			}
		}
		for _, name := range stateEntries {
			path := filepath.Join(dir, projectstate.DirectoryName, name)
			if _, exists := files[path]; !exists {
				assertMissingFile(t, path)
			}
		}
		after, err := os.ReadDir(certDir)
		if err != nil || len(after) != len(entries) {
			t.Errorf("certificate directory entries changed: %v, error %v", after, err)
		}
	}
}
