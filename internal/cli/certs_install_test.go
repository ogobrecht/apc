package cli_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCertsInstallLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a Linux browser and NSS fixture")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_DIRS", filepath.Join(home, "desktop"))
	t.Setenv("PATH", bin)
	log := filepath.Join(home, "imports")
	t.Setenv("APC_TEST_IMPORTS", log)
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
IFS= read -r line < "$9"
[ "$line" = '-----BEGIN CERTIFICATE-----' ] || exit 3
printf '%s\n' "$2" >> "$APC_TEST_IMPORTS"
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
	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\n")
	certDir := filepath.Join(dir, "certificates")
	if err := os.Mkdir(certDir, 0o700); err != nil {
		t.Fatal(err)
	}
	badLeaf := filepath.Join(certDir, "leaf-web.crt")
	writeCertFixture(t, badLeaf, []byte("unowned leaf"))
	_, _, err := runCerts(t, dir, "--install")
	if err == nil || !strings.Contains(err.Error(), "generate project certificates") {
		t.Fatalf("expected generation error, got %v", err)
	}
	assertMissingFile(t, log)
	if err := os.Remove(badLeaf); err != nil {
		t.Fatal(err)
	}

	out, diagnostics, err := runCerts(t, dir, "--install")
	if err == nil || !strings.Contains(err.Error(), "install project CA") {
		t.Fatalf("expected installation error, got %v\n%s\n%s", err, out, diagnostics)
	}
	for _, message := range []string{"current user", "Skipped Microsoft Edge:", "fresh", "uninitialized", "Installed", "NSS fixture denied import"} {
		if !strings.Contains(out+diagnostics, message) {
			t.Errorf("missing %q in reports\n%s\n%s", message, out, diagnostics)
		}
	}
	imports, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := "sql:" + filepath.Join(home, ".pki/nssdb") + "\nsql:" + filepath.Join(home, "config/mozilla/firefox/failed") + "\n"
	if string(imports) != want {
		t.Fatalf("wrong stores: %q, want %q", imports, want)
	}
	if readCertificate(t, badLeaf).IsCA {
		t.Fatal("expected a leaf certificate after partial installation")
	}

	t.Setenv("APC_TEST_RETRY", "1")
	if err := os.WriteFile(filepath.Join(bin, "microsoft-edge"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, diagnostics, err = runCerts(t, dir, "--install")
	if err != nil {
		t.Fatalf("retry after adding Edge: %v\n%s\n%s", err, out, diagnostics)
	}
	generated := strings.Index(out, "Project certificates are up to date.")
	installed := strings.Index(out, "Installed Google Chrome and Microsoft Edge NSS Shared DB")
	if generated == -1 || installed == -1 || generated >= installed {
		t.Fatalf("expected generation status before shared NSS installation:\n%s", out)
	}
	imports, err = os.ReadFile(log)
	if err != nil || string(imports) != want+want {
		t.Fatalf("retry should still import once into each store: %q, error %v", imports, err)
	}
}
