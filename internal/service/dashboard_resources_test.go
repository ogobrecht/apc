package service

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

func TestDashboardResources(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile("../../docs/experiments/testdata/dashboard/apc.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apc.toml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	project, err := config.Load(t.Context(), config.Options{Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	backend := &dashboardInspector{podErr: podman.ErrPodMissing,
		images: map[string]bool{"docker.io/library/nginx:alpine": true},
	}
	query := NewDashboard(backend, project)
	configured := query.Configured()
	assertDashboardRows(t, configured, ImagesView, "docker.io/curlimages/curl:8.12.1=unknown", "docker.io/library/nginx:alpine=unknown")
	assertDashboardRows(t, configured, PortsView, "127.0.0.1:18443:8443=configured")
	assertDashboardRows(t, configured, CertificatesView, "web=unknown")
	assertDashboardRows(t, configured, DownloadsView, "nginx=unknown")
	assertDashboardRows(t, configured, CommandsView, "check=Client probe")
	commandDetails := configured.Views[CommandsView].Rows[0].Details
	for field, want := range map[string]any{
		"Target":                  "Client probe",
		"Description":             "Check the demo HTTPS endpoint from inside the project pod.",
		"Entries after the first": 4,
	} {
		if got := commandDetails[field]; got != want {
			t.Errorf("command %s = %v, want %v", field, got, want)
		}
	}
	wantEntries := []string{"curl", "--cacert", "/tmp/apc-root-ca.crt", "--fail", "https://localhost:8443/"}
	if got, _ := commandDetails["Command entries"].([]string); !slices.Equal(got, wantEntries) {
		t.Errorf("command entries = %q, want %q", got, wantEntries)
	}
	if _, ok := commandDetails["Executable"]; ok {
		t.Error("command details still label the first Client command entry as the executable")
	}
	if got, _ := commandDetails["Argument labels"].([]string); !slices.Equal(got, []string{"[curl options...]"}) {
		t.Errorf("command argument labels = %q", got)
	}
	if got := configured.Views[CertificatesView].Rows[0].Details["Configured key algorithm"]; got != "ecdsa" {
		t.Errorf("default certificate key algorithm = %v, want ecdsa", got)
	}

	snapshot := query.Refresh(t.Context())
	assertDashboardRows(t, snapshot, ImagesView, "docker.io/curlimages/curl:8.12.1=missing", "docker.io/library/nginx:alpine=present")
	assertDashboardRows(t, snapshot, CertificatesView, "web=missing")
	assertDashboardRows(t, snapshot, DownloadsView, "nginx=missing")

	// An unrelated Podman failure must not prevent new filesystem observations.
	backend.podErr = errors.New("backend unavailable")
	cert := project.Certificates["web"]
	cert.KeyAlgorithm = new(config.CertificateKeyRSA)
	project.Certificates["web"] = cert
	download := project.Downloads["nginx"]
	for _, path := range []string{*cert.CertPath, *cert.KeyPath, download.Target} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot = query.Refresh(t.Context())
	assertDashboardRows(t, snapshot, CertificatesView, "web=present")
	assertDashboardRows(t, snapshot, DownloadsView, "nginx=present")
	certDetails := snapshot.Views[CertificatesView].Rows[0].Details
	if got := certDetails["Configured key algorithm"]; got != "rsa" {
		t.Errorf("configured certificate key algorithm = %v, want rsa", got)
	}
	for _, field := range []string{"Certificate status", "Private key status"} {
		if got := certDetails[field]; got != "present" {
			t.Errorf("%s = %v, want present", field, got)
		}
	}
	downloadDetails := snapshot.Views[DownloadsView].Rows[0].Details
	if got := downloadDetails["Target status"]; got != "present" {
		t.Errorf("Target status = %v, want present", got)
	}
	if _, ok := downloadDetails["Extract to status"]; ok {
		t.Error("download without an extraction path reported extraction status")
	}
	if snapshot.PodErr == nil || snapshot.Views[PortsView].Err == nil || snapshot.Views[DownloadsView].Err != nil {
		t.Fatalf("unexpected observation errors: %+v", snapshot)
	}
	if _, err := os.Lstat(filepath.Join(dir, ".apc", "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dashboard created project state: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, ".apc", "lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dashboard created the project state lock: %v", err)
	}
}

func TestDashboardDisplaysExpandedCommandDetails(t *testing.T) {
	dir := t.TempDir()
	data := `version = 1
[pod]
name = "demo"
[services.web]
image = "docker.io/library/nginx:alpine"
[clients.probe]
image = "docker.io/curlimages/curl:8.12.1"
environment = ["ENDPOINT=https://example.invalid/health"]
[[commands]]
name = "check"
client = "probe"
command = ["{{env.probe.ENDPOINT}}"]
description = "\u2028\r\nCheck the endpoint.\nUse HTTPS.\u0085\u2029"
`
	if err := os.WriteFile(filepath.Join(dir, "apc.toml"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	project, err := config.Load(t.Context(), config.Options{Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	query := NewDashboard(&dashboardInspector{}, project)
	snapshot := query.Configured()
	assertDashboardRows(t, snapshot, CommandsView, "check=Client probe")
	details := snapshot.Views[CommandsView].Rows[0].Details
	if got := details["Entries after the first"]; got != 0 {
		t.Errorf("entries after the first = %v, want 0", got)
	}
	if got, _ := details["Command entries"].([]string); !slices.Equal(got, []string{"https://example.invalid/health"}) {
		t.Errorf("expanded command entries = %q", got)
	}
	if got, want := details["Description"], "Check the endpoint.\nUse HTTPS."; got != want {
		t.Errorf("description = %q, want %q", got, want)
	}
}

func TestDashboardDownloadOutputObservations(t *testing.T) {
	dir := t.TempDir()
	data := `version = 1
[pod]
name = "downloads-demo"
[services.web]
image = "docker.io/library/nginx:alpine"
[downloads.archive]
source = "https://account:credential@example.invalid/path-token/archive.zip?token=query-token#fragment-token"
target = "archive.zip"
extract_to = "extracted"
`
	if err := os.WriteFile(filepath.Join(dir, "apc.toml"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	project, err := config.Load(t.Context(), config.Options{Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	download := project.Downloads["archive"]
	if err := os.WriteFile(download.Target, []byte("fixture archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	query := NewDashboard(&dashboardInspector{podErr: podman.ErrPodMissing}, project)
	snapshot := query.Refresh(t.Context())
	assertDashboardRows(t, snapshot, DownloadsView, "archive=incomplete")
	row := snapshot.Views[DownloadsView].Rows[0]
	if row.Details["Source"] != "https://example.invalid" || row.Details["Extract to status"] != "missing" {
		t.Error("download details should show the remote origin and the missing extraction")
	}

	if err := os.WriteFile(*download.ExtractTo, []byte("incorrect entry type"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot = query.Refresh(t.Context())
	assertDashboardRows(t, snapshot, DownloadsView, "archive=unknown")
	if snapshot.Views[DownloadsView].Err == nil {
		t.Fatal("expected an extraction observation error")
	}
}

func TestDashboardDisplaysReferencedImage(t *testing.T) {
	dir := t.TempDir()
	data := `version = 1
[pod]
name = 'demo'
[services.web]
image = 'example.org/{{env.web.TOKEN}}:latest'
environment = ['TOKEN=private-fixture-image']
`
	if err := os.WriteFile(filepath.Join(dir, "apc.toml"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	project, err := config.Load(t.Context(), config.Options{Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	const image = "example.org/private-fixture-image:latest"
	query := NewDashboard(&dashboardInspector{
		podErr: podman.ErrPodMissing,
		images: map[string]bool{image: true},
	}, project)
	assertDashboardRows(t, query.Configured(), ImagesView, image+"=unknown")
	snapshot := query.Refresh(t.Context())
	assertDashboardRows(t, snapshot, ImagesView, image+"=present")
	if got := snapshot.Views[ImagesView].Rows[0].Details["Image"]; got != image {
		t.Errorf("image detail = %q, want %q", got, image)
	}
}

func assertDashboardRows(t *testing.T, snapshot DashboardSnapshot, view DashboardView, want ...string) {
	t.Helper()
	var got []string
	for _, row := range snapshot.Views[view].Rows {
		got = append(got, row.Name+"="+row.Status)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("view %d rows = %v, want %v", view, got, want)
	}
}
