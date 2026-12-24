package cli_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestCertificateCommandArguments(t *testing.T) {
	out, _, err := runCertificateCommand(t, "certificates", "--help")
	if err != nil || !strings.Contains(out, "apc certificates") || strings.Contains(out, "--install") {
		t.Fatalf("unexpected certificates help: %v\n%s", err, out)
	}
	if _, _, err := runCertificateCommand(t, "certificates", "--install"); err == nil || !strings.Contains(err.Error(), "unknown flag: --install") {
		t.Fatalf("expected --install rejection, got %v", err)
	}
	if _, _, err := runCertificateCommand(t, "certificates", "extra"); err == nil || !strings.Contains(err.Error(), "extra") {
		t.Fatalf("expected positional argument rejection, got %v", err)
	}
}

func TestCertsGenerateAndRefresh(t *testing.T) {
	t.Setenv("PATH", "")
	dir := certProjectDir(t)
	caPath := filepath.Join(dir, "certificates", "root-ca.crt")
	leafPath := filepath.Join(dir, "certificates", "leaf-web.crt")
	if out, _, err := runCerts(t, dir); err != nil || !strings.Contains(out, "root-ca.key") {
		t.Fatalf("generate CA: %v\n%s", err, out)
	}
	ca := readCertificate(t, caPath)
	if got, want := ca.Subject.CommonName, "APC project CA (demo)"; got != want {
		t.Fatalf("CA Common Name = %q, want %q", got, want)
	}
	if !ca.IsCA || ca.CheckSignatureFrom(ca) != nil || ca.NotAfter.Sub(ca.NotBefore) != 9999*24*time.Hour {
		t.Fatal("invalid CA")
	}
	assertMissingFile(t, leafPath)

	writeCertConfig(t, dir, "[certificates.web]\nsan = ['WEB.localhost', '2001:db8::1']\n")
	if out, _, err := runCerts(t, dir); err != nil || !strings.Contains(out, "may need a reload or restart") {
		t.Fatalf("generate leaf: %v\n%s", err, out)
	}
	leaf := readCertificate(t, leafPath)
	if leaf.IsCA || leaf.NotAfter.Sub(leaf.NotBefore) != 90*24*time.Hour {
		t.Fatal("invalid leaf validity or CA status")
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for _, name := range []string{"localhost", "web", "web.localhost", "127.0.0.1", "::1", "2001:db8::1"} {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); err != nil {
			t.Errorf("verify leaf for %q: %v", name, err)
		}
	}
	for _, name := range []string{"root-ca.key", "leaf-web.key"} {
		info, err := os.Stat(filepath.Join(dir, "certificates", name))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s has permissions %o", name, info.Mode().Perm())
		}
	}

	writeCertConfig(t, dir, "[certificates.web]\nsan = ['2001:0db8::1', 'web.localhost', 'localhost']\n")
	if out, warnings, err := runCerts(t, dir); err != nil || warnings != "" || !strings.Contains(out, "up to date") {
		t.Fatalf("no-op rerun: %v\n%s\n%s", err, out, warnings)
	}
	if !leaf.Equal(readCertificate(t, leafPath)) {
		t.Fatal("equivalent SANs replaced leaf")
	}
	if !ca.Equal(readCertificate(t, caPath)) {
		t.Fatal("rerun replaced the CA")
	}

	const refreshedConfig = "[certificates.web]\nsan = ['new.localhost']\n"
	writeCertConfig(t, dir, refreshedConfig)
	if out, warnings, err := runCerts(t, dir); err != nil || !strings.Contains(out, "Refreshed") || !strings.Contains(warnings, "Warning") {
		t.Fatalf("refresh: %v\n%s\n%s", err, out, warnings)
	}
	refreshed := readCertificate(t, leafPath)
	if leaf.Equal(refreshed) || refreshed.VerifyHostname("new.localhost") != nil || refreshed.VerifyHostname("web.localhost") == nil || !ca.Equal(readCertificate(t, caPath)) {
		t.Fatal("SAN refresh did not preserve the CA and replace the old leaf")
	}

	writeCertConfigWithPodName(t, dir, "renamed", refreshedConfig)
	if out, warnings, err := runCerts(t, dir); err != nil || warnings != "" || !strings.Contains(out, "up to date") {
		t.Fatalf("rerun after pod rename: %v\n%s\n%s", err, out, warnings)
	}
	if !ca.Equal(readCertificate(t, caPath)) {
		t.Error("pod rename replaced the CA")
	}
	if !refreshed.Equal(readCertificate(t, leafPath)) {
		t.Error("pod rename replaced the leaf")
	}
}

func TestCertsRootCommonNameLength(t *testing.T) {
	const leafConfig = "[certificates.web]\n"
	maxPodName := strings.Repeat("a", 46) + "b"
	wantCommonName := "APC project CA (" + maxPodName + ")"
	for _, tt := range []struct {
		name    string
		podName string
	}{
		{"47 characters", maxPodName},
		{"48 characters", maxPodName + "c"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := certProjectDir(t)
			writeCertConfigWithPodName(t, dir, tt.podName, leafConfig)
			if out, warnings, err := runCerts(t, dir); err != nil {
				t.Fatalf("generate certificates: %v\n%s\n%s", err, out, warnings)
			}
			certDir := filepath.Join(dir, "certificates")
			rootPath := filepath.Join(certDir, "root-ca.crt")
			leafPath := filepath.Join(certDir, "leaf-web.crt")
			root := readCertificate(t, rootPath)
			leaf := readCertificate(t, leafPath)
			if got := root.Subject.CommonName; got != wantCommonName {
				t.Fatalf("CA Common Name = %q, want %q", got, wantCommonName)
			}
			roots := x509.NewCertPool()
			roots.AddCert(root)
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "localhost"}); err != nil {
				t.Fatalf("verify leaf against root: %v", err)
			}

			writeCertConfig(t, dir, leafConfig)
			if out, warnings, err := runCerts(t, dir); err != nil {
				t.Fatalf("rerun after pod rename: %v\n%s\n%s", err, out, warnings)
			}
			if !root.Equal(readCertificate(t, rootPath)) {
				t.Error("pod rename replaced the CA")
			}
			if !leaf.Equal(readCertificate(t, leafPath)) {
				t.Error("pod rename replaced the leaf")
			}
		})
	}
}

func TestCertsSwitchLeafKeyAlgorithm(t *testing.T) {
	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\nkey_algorithm = 'ecdsa'\n")
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	certDir := filepath.Join(dir, "certificates")
	caPath := filepath.Join(certDir, "root-ca.crt")
	caKeyPath := filepath.Join(certDir, "root-ca.key")
	ca := readCertificate(t, caPath)
	caKey := readCertFixture(t, caKeyPath)
	certPath, keyPath := filepath.Join(certDir, "leaf-web.crt"), filepath.Join(certDir, "leaf-web.key")
	initial := readCertificate(t, certPath)
	initialKey := readCertFixture(t, keyPath)

	writeCertConfig(t, dir, "[certificates.web]\nkey_algorithm = 'rsa'\n")
	interruptCertsAfter(t, dir, "Refreshed ", "leaf-web.crt")
	rsaLeaf := parseCertificateFixture(t, certPath)
	if rsaLeaf.Equal(initial) || rsaLeaf.PublicKeyAlgorithm != x509.RSA || !bytes.Equal(initialKey, readCertFixture(t, keyPath)) {
		t.Fatal("expected the RSA certificate and original ECDSA key at the interruption")
	}
	if out, warnings, err := runCerts(t, dir); err != nil ||
		!strings.Contains(out, "may need a reload or restart") || !strings.Contains(warnings, "Warning") {
		t.Fatalf("resume RSA refresh: %v\n%s\n%s", err, out, warnings)
	}
	if !rsaLeaf.Equal(parseCertificateFixture(t, certPath)) || rsaLeaf.CheckSignatureFrom(ca) != nil {
		t.Fatal("recovery did not complete the original RSA refresh under the existing CA")
	}
	block, rest := pem.Decode(readCertFixture(t, keyPath))
	if block == nil || block.Type != "PRIVATE KEY" || len(rest) != 0 {
		t.Fatal("expected a single unencrypted PKCS#8 PEM block")
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, ok := pair.PrivateKey.(*rsa.PrivateKey)
	if !ok || rsaKey.N.BitLen() != 3072 {
		t.Fatal("expected a matching RSA-3072 key")
	}
	if out, warnings, err := runCerts(t, dir); err != nil || warnings != "" || !strings.Contains(out, "up to date") {
		t.Fatalf("reuse RSA leaf: %v\n%s\n%s", err, out, warnings)
	}

	writeCertConfig(t, dir, "[certificates.web]\n")
	if out, warnings, err := runCerts(t, dir); err != nil ||
		!strings.Contains(out, "may need a reload or restart") || !strings.Contains(warnings, "Warning") {
		t.Fatalf("refresh back to ECDSA: %v\n%s\n%s", err, out, warnings)
	}
	block, _ = pem.Decode(readCertFixture(t, keyPath))
	ecdsaLeaf := readCertificate(t, certPath)
	if block == nil || block.Type != "EC PRIVATE KEY" || ecdsaLeaf.PublicKeyAlgorithm != x509.ECDSA ||
		ecdsaLeaf.CheckSignatureFrom(ca) != nil || !ca.Equal(readCertificate(t, caPath)) ||
		!bytes.Equal(caKey, readCertFixture(t, caKeyPath)) {
		t.Fatal("expected a new ECDSA pair and the original CA material")
	}
}

func TestCertsRenewLeafForLifetimeAndExpiry(t *testing.T) {
	const day = 24 * time.Hour
	for _, tc := range []struct {
		name          string
		validity      time.Duration
		remaining     time.Duration
		wantRefreshed bool
	}{
		{"legacy lifetime", 9998 * day, 9900 * day, true},
		{"outside renewal window", 90 * day, 31 * day, false},
		{"at renewal window", 90 * day, 30 * day, true},
		{"expired", 90 * day, -day, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := certProjectDir(t)
			writeCertConfig(t, dir, "[certificates.web]\n")
			if _, _, err := runCerts(t, dir); err != nil {
				t.Fatal(err)
			}
			caPath := filepath.Join(dir, "certificates", "root-ca.crt")
			ca := readCertificate(t, caPath)
			caPair, err := tls.LoadX509KeyPair(caPath, filepath.Join(dir, "certificates", "root-ca.key"))
			if err != nil {
				t.Fatal(err)
			}
			leafPath := filepath.Join(dir, "certificates", "leaf-web.crt")
			leaf := readCertificate(t, leafPath)
			leaf.NotAfter = time.Now().UTC().Truncate(time.Second).Add(tc.remaining)
			leaf.NotBefore = leaf.NotAfter.Add(-tc.validity)
			der, err := x509.CreateCertificate(rand.Reader, leaf, ca, leaf.PublicKey, caPair.PrivateKey)
			if err != nil {
				t.Fatal(err)
			}
			writeCertFixture(t, leafPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))

			out, warnings, err := runCerts(t, dir)
			if err != nil || strings.Contains(out, "Refreshed") != tc.wantRefreshed {
				t.Fatalf("expected refresh=%v: %v\n%s\n%s", tc.wantRefreshed, err, out, warnings)
			}
			got := readCertificate(t, leafPath)
			refreshed := !bytes.Equal(got.Raw, der)
			if refreshed != tc.wantRefreshed || got.NotAfter.Sub(got.NotBefore) != 90*day {
				t.Fatal("unexpected leaf certificate after renewal check")
			}
			if got.CheckSignatureFrom(ca) != nil || !ca.Equal(readCertificate(t, caPath)) {
				t.Fatal("renewal did not preserve the signing CA")
			}
		})
	}
}

func TestCertsServeLocalHTTPS(t *testing.T) {
	const expectedBody = "APC HTTPS"

	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\n")
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}

	certDir := filepath.Join(dir, "certificates")
	keyPair, err := tls.LoadX509KeyPair(filepath.Join(certDir, "leaf-web.crt"), filepath.Join(certDir, "leaf-web.key"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, expectedBody)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{keyPair}}
	server.StartTLS()
	t.Cleanup(server.Close)

	// An explicit root pool keeps the test independent of host trust.
	newClient := func(roots *x509.CertPool) *http.Client {
		transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport, Timeout: 5 * time.Second}
	}
	untrustedClient := newClient(x509.NewCertPool())
	response, err := untrustedClient.Get(server.URL)
	if err == nil {
		response.Body.Close()
		t.Fatal("HTTPS request succeeded before the CA was trusted")
	}
	var unknownAuthority x509.UnknownAuthorityError
	if !errors.As(err, &unknownAuthority) {
		t.Fatalf("expected unknown authority, got %v", err)
	}

	trustedRoots := x509.NewCertPool()
	trustedRoots.AddCert(readCertificate(t, filepath.Join(certDir, "root-ca.crt")))
	trustedClient := newClient(trustedRoots)
	localhostURL := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	for _, url := range []string{server.URL, localhostURL} {
		response, err := trustedClient.Get(url)
		if err != nil {
			t.Fatalf("request %s: %v", url, err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(body) != expectedBody {
			t.Fatalf("request %s: status=%d body=%q read error=%v", url, response.StatusCode, body, err)
		}
	}
}

func certProjectDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeCertConfig(t, dir, "")
	return dir
}

func writeCertConfig(t *testing.T, dir, extra string) {
	t.Helper()
	writeCertConfigWithPodName(t, dir, "demo", extra)
}

func writeCertConfigWithPodName(t *testing.T, dir, podName, extra string) {
	t.Helper()
	project := "version = 1\n[pod]\nname = '" + podName + "'\n[services.web]\nimage = 'example/web'\n"
	writeCertFixture(t, filepath.Join(dir, "project.toml"), []byte(project+extra))
}

func runCerts(t *testing.T, dir string) (string, string, error) {
	t.Helper()
	return runCertificateCommand(t, "certificates", "--config", filepath.Join(dir, "project.toml"))
}

func runCertificateCommand(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	cmd := cli.NewRootCommand("test")
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostics)
	err := cmd.Execute()
	return out.String(), diagnostics.String(), err
}

func readCertificate(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	cert := parseCertificateFixture(t, path)
	if key, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || key.Curve != elliptic.P256() {
		t.Fatal("expected a P-256 certificate")
	}
	return cert
}

func parseCertificateFixture(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, rest := pem.Decode(data)
	if block == nil || len(rest) != 0 || block.Type != "CERTIFICATE" {
		t.Fatal("invalid certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func assertMissingFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %q to be absent, got %v", path, err)
	}
}

func TestCertsCustomPathsAndReplacement(t *testing.T) {
	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\ncert_path = 'tls/web.crt'\nkey_path = 'private/web.key'\n")
	cert := filepath.Join(dir, "tls", "web.crt")
	key := filepath.Join(dir, "private", "web.key")
	if err := os.Mkdir(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCertFixture(t, key, []byte("unrelated file"))
	_, warnings, err := runCerts(t, dir)
	if err != nil || !strings.Contains(warnings, "Warning: replacing certificate output") || !strings.Contains(warnings, "web.key") {
		t.Fatalf("replace configured key: %v, stderr %q", err, warnings)
	}
	first := readCertificate(t, cert)
	originalKey := readCertFixture(t, key)

	newCert := filepath.Join(dir, "elsewhere", "web.crt")
	newKey := filepath.Join(dir, "elsewhere", "web.key")
	if err := os.Mkdir(filepath.Dir(newCert), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCertFixture(t, newCert, readCertFixture(t, cert))
	writeCertFixture(t, newKey, originalKey)
	writeCertConfig(t, dir, "[certificates.web]\ncert_path = 'elsewhere/web.crt'\nkey_path = 'elsewhere/web.key'\n")
	out, _, err := runCerts(t, dir)
	if err != nil || !strings.Contains(out, "Previous output left untouched") ||
		!strings.Contains(out, strconv.Quote(cert)) || !strings.Contains(out, strconv.Quote(key)) {
		t.Fatalf("unexpected path move result: %v\n%s", err, out)
	}
	if !first.Equal(readCertificate(t, cert)) || !bytes.Equal(originalKey, readCertFixture(t, key)) {
		t.Fatal("previous outputs changed")
	}
	if first.Equal(readCertificate(t, newCert)) {
		t.Fatal("new paths reused the old certificate")
	}
	writeCertFixture(t, newKey, []byte("invalid key"))
	if _, warnings, err := runCerts(t, dir); err != nil || !strings.Contains(warnings, "Warning") {
		t.Fatalf("repair invalid leaf: %v\n%s", err, warnings)
	}
	if err := os.Remove(newCert); err != nil {
		t.Fatal(err)
	}
	if out, _, err := runCerts(t, dir); err != nil || !strings.Contains(out, "Created") {
		t.Fatalf("repair missing leaf: %v\n%s", err, out)
	}
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
}

func TestCertsRefuseIncompleteOrInvalidCA(t *testing.T) {
	for _, tc := range []struct {
		name       string
		change     func(t *testing.T, dir, cert, key string)
		diagnostic string
	}{
		{"missing key", func(t *testing.T, _, _, key string) {
			removeCertFixture(t, key)
		}, "incomplete"},
		{"invalid key", func(t *testing.T, _, _, key string) {
			writeCertFixture(t, key, []byte("invalid key"))
		}, "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := certProjectDir(t)
			if _, _, err := runCerts(t, dir); err != nil {
				t.Fatal(err)
			}
			cert := filepath.Join(dir, "certificates", "root-ca.crt")
			key := filepath.Join(dir, "certificates", "root-ca.key")
			tc.change(t, dir, cert, key)
			writeCertConfig(t, dir, "[certificates.web]\n")
			outputs := []struct {
				path string
				data []byte
				err  error
			}{{path: cert}, {path: key}}
			for i := range outputs {
				outputs[i].data, outputs[i].err = os.ReadFile(outputs[i].path)
			}
			if _, _, err := runCerts(t, dir); err == nil || !strings.Contains(err.Error(), tc.diagnostic) ||
				!strings.Contains(err.Error(), "move both root-ca.crt and root-ca.key aside") {
				t.Fatalf("unexpected CA failure: %v", err)
			}
			for _, output := range outputs {
				if output.err != nil {
					assertMissingFile(t, output.path)
				} else if !bytes.Equal(readCertFixture(t, output.path), output.data) {
					t.Fatalf("CA failure changed %q", output.path)
				}
			}
			assertMissingFile(t, filepath.Join(dir, "certificates", "leaf-web.crt"))
		})
	}
}

func TestCertsRecreateMissingRootPairAndReuseValidPairWithoutState(t *testing.T) {
	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\n")
	certDir := filepath.Join(dir, "certificates")
	rootCert := filepath.Join(certDir, "root-ca.crt")
	rootKey := filepath.Join(certDir, "root-ca.key")
	leafPath := filepath.Join(certDir, "leaf-web.crt")
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldLeaf := readCertificate(t, rootCert), readCertificate(t, leafPath)
	removeCertFixture(t, rootCert)
	removeCertFixture(t, rootKey)
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	root, leaf := readCertificate(t, rootCert), readCertificate(t, leafPath)
	if root.Equal(oldRoot) || leaf.Equal(oldLeaf) || leaf.CheckSignatureFrom(root) != nil {
		t.Fatal("expected a replacement CA and a leaf signed by it")
	}

	removeCertFixture(t, filepath.Join(dir, ".apc/state.json"))
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	if !root.Equal(readCertificate(t, rootCert)) || !leaf.Equal(readCertificate(t, leafPath)) {
		t.Fatal("valid certificates changed after removing state")
	}
	writeCertConfig(t, dir, "[certificates.web]\ncert_path = 'certificates/new.crt'\nkey_path = 'certificates/new.key'\n")
	out, _, err := runCerts(t, dir)
	if err != nil || !strings.Contains(out, "Previous output left untouched") ||
		!strings.Contains(out, strconv.Quote(leafPath)) ||
		!strings.Contains(out, strconv.Quote(filepath.Join(certDir, "leaf-web.key"))) {
		t.Fatalf("report paths from reused leaf: %v\n%s", err, out)
	}
}

func TestCertsReportRetiredKeyWhenAnotherServiceReusesCertificatePath(t *testing.T) {
	dir := certProjectDir(t)
	const services = "[services.api]\nimage = 'example/api'\n"
	writeCertConfig(t, dir, services+"[certificates.web]\n")
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	certDir := filepath.Join(dir, "certificates")
	retiredKey := filepath.Join(certDir, "leaf-web.key")
	oldKey := readCertFixture(t, retiredKey)
	writeCertConfig(t, dir, services+
		"[certificates.api]\ncert_path = 'certificates/leaf-web.crt'\n"+
		"[certificates.web]\ncert_path = 'certificates/new.crt'\nkey_path = 'certificates/new.key'\n")
	out, _, err := runCerts(t, dir)
	if err != nil || !strings.Contains(out, "Previous output left untouched for Service \"web\" at "+strconv.Quote(retiredKey)) ||
		strings.Contains(out, "Previous output left untouched for Service \"web\" at "+strconv.Quote(filepath.Join(certDir, "leaf-web.crt"))) {
		t.Fatalf("report retired key: %v\n%s", err, out)
	}
	if !bytes.Equal(oldKey, readCertFixture(t, retiredKey)) {
		t.Fatal("retired key changed")
	}
}

func TestCertsTightensPermissionsOnlyForValidRootKey(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires Unix key permissions")
	}
	for _, valid := range []bool{true, false} {
		name := "valid pair"
		if !valid {
			name = "invalid pair"
		}
		t.Run(name, func(t *testing.T) {
			dir := certProjectDir(t)
			if _, _, err := runCerts(t, dir); err != nil {
				t.Fatal(err)
			}
			certDir := filepath.Join(dir, "certificates")
			rootPath := filepath.Join(certDir, "root-ca.crt")
			keyPath := filepath.Join(certDir, "root-ca.key")
			leafPath := filepath.Join(certDir, "leaf-web.crt")
			root := readCertificate(t, rootPath)
			if !valid {
				writeCertFixture(t, keyPath, []byte("invalid key"))
			}
			key := readCertFixture(t, keyPath)
			if err := os.Chmod(keyPath, 0o644); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(keyPath)
			if err != nil {
				t.Fatal(err)
			}
			writeCertConfig(t, dir, "[certificates.web]\n")
			out, _, err := runCerts(t, dir)
			wantMode := os.FileMode(0o600)
			if valid {
				if err != nil || !strings.Contains(out, "Tightened permissions on project CA key") || !strings.Contains(out, keyPath) {
					t.Fatalf("repair permissions: %v\n%s", err, out)
				}
				if err := readCertificate(t, leafPath).CheckSignatureFrom(root); err != nil {
					t.Fatalf("verify leaf against the original CA: %v", err)
				}
				if out, _, err := runCerts(t, dir); err != nil || !strings.Contains(out, "up to date") {
					t.Fatalf("rerun after repair: %v\n%s", err, out)
				}
			} else {
				wantMode = 0o644
				if err == nil || !strings.Contains(err.Error(), "invalid") {
					t.Fatalf("expected invalid CA error, got %v", err)
				}
				assertMissingFile(t, leafPath)
			}
			after, err := os.Stat(keyPath)
			if err != nil {
				t.Fatal(err)
			}
			if after.Mode().Perm() != wantMode {
				t.Errorf("root key mode = %04o, want %04o", after.Mode().Perm(), wantMode)
			}
			if !os.SameFile(before, after) || !bytes.Equal(key, readCertFixture(t, keyPath)) || !root.Equal(readCertificate(t, rootPath)) {
				t.Error("root CA files changed")
			}
		})
	}
}

func TestCertsRecoverInterruptedPublication(t *testing.T) {
	for _, target := range []string{"root-ca", "leaf-web"} {
		t.Run(target, func(t *testing.T) {
			dir := certProjectDir(t)
			if target == "leaf-web" {
				if _, _, err := runCerts(t, dir); err != nil {
					t.Fatal(err)
				}
				writeCertConfig(t, dir, "[certificates.web]\n")
			}
			cert := filepath.Join(dir, "certificates", target+".crt")
			key := filepath.Join(dir, "certificates", target+".key")
			interruptCertsAfter(t, dir, "Created ", target+".crt")
			first := readCertificate(t, cert)
			assertMissingFile(t, key)

			// A file introduced after interruption must survive recovery.
			writeCertFixture(t, key, []byte("unrelated file"))
			if _, _, err := runCerts(t, dir); err == nil || !strings.Contains(err.Error(), "conflicts with the recorded publication") {
				t.Fatalf("unexpected recovery conflict: %v", err)
			}
			if got := readCertFixture(t, key); string(got) != "unrelated file" {
				t.Fatal("recovery overwrote an unrelated file")
			}
			removeCertFixture(t, key)
			if out, _, err := runCerts(t, dir); err != nil || !strings.Contains(out, target+".key") {
				t.Fatalf("resume publication: %v\n%s", err, out)
			}
			if !first.Equal(readCertificate(t, cert)) {
				t.Fatal("recovery replaced the already published certificate")
			}
			if out, _, err := runCerts(t, dir); err != nil || !strings.Contains(out, "up to date") {
				t.Fatalf("no-op after recovery: %v\n%s", err, out)
			}
		})
	}
}

func TestCertsRejectUnsafeOutput(t *testing.T) {
	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\n")
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "certificates", "leaf-web.key")
	other := filepath.Join(dir, "other")
	removeCertFixture(t, key)
	writeCertFixture(t, other, []byte("unrelated file"))
	if err := os.Link(other, key); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, _, err := runCerts(t, dir); err == nil || !strings.Contains(err.Error(), "exactly one link") {
		t.Fatalf("unexpected unsafe output result: %v", err)
	}
	if got := readCertFixture(t, other); string(got) != "unrelated file" {
		t.Fatal("hard-linked file changed")
	}
	removeCertFixture(t, key)
	if err := os.Symlink(other, key); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, _, err := runCerts(t, dir); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("unexpected unsafe output result: %v", err)
	}
}

func interruptCertsAfter(t *testing.T, dir, prefix, filename string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &certificateOutput{afterWrite: func(line string) {
		if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, filename+"\"\n") {
			cancel()
		}
	}}
	cmd := cli.NewRootCommand("test")
	cmd.SetArgs([]string{"certificates", "--config", filepath.Join(dir, "project.toml")})
	cmd.SetOut(out)
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.ExecuteContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interruption, got %v\n%s", err, out)
	}
}

type certificateOutput struct {
	bytes.Buffer
	afterWrite func(string)
}

func (out *certificateOutput) Write(p []byte) (int, error) {
	n, err := out.Buffer.Write(p)
	out.afterWrite(string(p))
	return n, err
}

func readCertFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeCertFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func removeCertFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestCertsResumeInterruptedRefresh(t *testing.T) {
	dir := certProjectDir(t)
	writeCertConfig(t, dir, "[certificates.web]\n")
	if _, _, err := runCerts(t, dir); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "certificates", "leaf-web.key")
	oldKey := readCertFixture(t, key)
	writeCertConfig(t, dir, "[certificates.web]\nsan = ['refresh.localhost']\n")
	interruptCertsAfter(t, dir, "Refreshed ", "leaf-web.crt")
	cert := filepath.Join(dir, "certificates", "leaf-web.crt")
	refreshed := readCertificate(t, cert)
	if refreshed.VerifyHostname("refresh.localhost") != nil || !bytes.Equal(oldKey, readCertFixture(t, key)) {
		t.Fatal("expected a refreshed certificate and the original key at the interruption")
	}
	if out, warnings, err := runCerts(t, dir); err != nil ||
		!strings.Contains(out, "leaf-web.key") || !strings.Contains(warnings, "Warning") {
		t.Fatalf("resume refresh: %v\n%s\n%s", err, out, warnings)
	}
	if !refreshed.Equal(readCertificate(t, cert)) || bytes.Equal(oldKey, readCertFixture(t, key)) {
		t.Fatal("recovery did not complete the original refresh")
	}
}
