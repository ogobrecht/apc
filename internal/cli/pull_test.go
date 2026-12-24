package cli_test

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestPullReportsReferencedImageAndDownloadPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const private = "private-fixture-value"
	project := `version = 1
[pod]
name = 'demo'
[services.web]
image = 'example.org/{{env.web.PRIVATE}}:latest'
environment = ['PRIVATE=` + private + `', 'TARGET=unused/../normalized-private-path']
[downloads.notes]
source = './notes.txt'
target = './{{env.web.TARGET}}.txt'
`
	for name, contents := range map[string]string{
		"apc.toml":  project,
		"notes.txt": "fixture",
		"podman":    "#!/bin/sh\nprintf '%s' \"$4\" > image-argument\nprintf 'registry rejected %s\\n' \"$4\" >&2\nexit 125\n",
	} {
		if err := os.WriteFile(name, []byte(contents), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"pull"})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "registry rejected") {
		t.Fatalf("want registry failure, got %v", err)
	}
	imageRef := "example.org/" + private + ":latest"
	if !strings.Contains(stdout.String(), imageRef) || !strings.Contains(stdout.String(), "normalized-private-path.txt") {
		t.Errorf("want resolved image and download path in stdout, got %q", stdout.String())
	}
	for _, diagnostic := range []string{stderr.String(), err.Error()} {
		if !strings.Contains(diagnostic, imageRef) {
			t.Errorf("want resolved image in diagnostic, got %q", diagnostic)
		}
	}
	image, err := os.ReadFile("image-argument")
	if err != nil || string(image) != imageRef {
		t.Fatalf("image argument = %q, err = %v", image, err)
	}
	download, err := os.ReadFile("normalized-private-path.txt")
	if err != nil || string(download) != "fixture" {
		t.Fatalf("download contents = %q, err = %v", download, err)
	}
}

func TestPullProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir("project", 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	assertOutputOrder := func(output string, fragments ...string) {
		t.Helper()
		remaining := output
		for _, fragment := range fragments {
			_, rest, found := strings.Cut(remaining, fragment)
			if !found {
				t.Errorf("output = %q, want fragments in order %q", output, fragments)
				return
			}
			remaining = rest
		}
	}
	const selected = "project/selected.toml"
	const calls = "podman-calls"
	write("podman", `#!/bin/sh
printf '%s\n' "$*" >> podman-calls
if [ "$#" != 4 ] || [ "$1:$2:$3" != pull:--policy=always:-- ] || [ ! -f project/.apc/config.json ]; then
    printf 'unexpected Podman call or missing JSON export\n' >&2
    exit 125
fi
grep -Fqx "Pulling $4…" pull-stderr || {
    printf 'missing announcement at pull start\n' >&2
    exit 125
}
case "$4" in
    example.org/a:latest)
        if [ "${APC_PULL_FAIL:-}" = 1 ]; then
            printf 'fixture registry failure\n' >&2
            exit 125
        fi
        ;;
    example.org/z:1)
        status=pulled
        if [ "${APC_PULL_FAIL:-}" = 1 ]; then status=failed; fi
        grep -Fqx "Image \"example.org/a:latest\" (services: web / clients: shell): $status" pull-stdout || {
            printf 'missing first image result at second pull start\n' >&2
            exit 125
        }
        ;;
    *) exit 125 ;;
esac
`, 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("APC_PULL_FAIL", "0")
	write("apc.toml", "[unterminated", 0o600)
	write(selected, "version = 99\n[pod]\nname = 'demo'\n[services.web]\nimage = 'example.org/a:latest'\n", 0o600)
	run := func() (string, string, error) {
		stdout, err := os.Create("pull-stdout")
		if err != nil {
			t.Fatal(err)
		}
		defer stdout.Close()
		stderr, err := os.Create("pull-stderr")
		if err != nil {
			t.Fatal(err)
		}
		defer stderr.Close()
		cmd := cli.NewRootCommand("dev")
		cmd.SetArgs([]string{"pull", "--config", selected})
		cmd.SetOut(stdout)
		cmd.SetErr(stderr)
		err = cmd.ExecuteContext(t.Context())
		return read("pull-stdout"), read("pull-stderr"), err
	}
	if _, stderr, err := run(); err == nil || !strings.Contains(stderr, "validate configuration") {
		t.Fatalf("invalid config gave error %v and stderr %q", err, stderr)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("Podman called before validation, call log stat error = %v", err)
	}

	write(selected, `version = 1
[pod]
name = 'demo'
[services.web]
image = 'example.org/a:latest'
volumes = ['./missing-bind:/work']
[clients.shell]
image = 'example.org/a:latest'
[clients.tool]
image = 'example.org/z:1'
[downloads.assets]
source = './assets.zip'
target = './output/assets.zip'
extract_to = './assets'
fetch_always = true
[downloads.notes]
source = './notes.txt'
target = './output/notes.txt'
`, 0o600)
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.Create("assets/item.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("archive contents")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	write("project/assets.zip", archive.String(), 0o600)
	write("project/notes.txt", "notes", 0o600)

	stdout, stderr, err := run()
	if err != nil {
		t.Fatalf("initial pull failed: %v (%s)", err, stderr)
	}
	if want := "Pulling example.org/a:latest…\nPulling example.org/z:1…\n" +
		"Download \"assets\": starting\nDownload \"assets\": transfer complete (100%)\n" +
		"Download \"notes\": starting\nDownload \"notes\": transfer complete (100%)\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	assertOutputOrder(stdout,
		`Image "example.org/a:latest" (services: web / clients: shell): pulled`,
		`Image "example.org/z:1" (clients: tool): pulled`,
		`Download "assets": fetched, extracted`,
		`Download "notes": fetched`,
	)
	if got := read("project/assets/item.txt"); got != "archive contents" {
		t.Errorf("extracted contents = %q", got)
	}

	// A failed refresh must not extract the previous archive, even when the
	// extraction destination is missing.
	for _, path := range []string{"project/assets/item.txt", "project/assets", "project/assets.zip", "project/output/notes.txt"} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("APC_PULL_FAIL", "1")
	stdout, stderr, err = run()
	if err == nil {
		t.Fatal("pull with mixed results succeeded")
	}
	assertOutputOrder(stdout,
		`Image "example.org/a:latest" (services: web / clients: shell): failed`,
		`Image "example.org/z:1" (clients: tool): pulled`,
		`Download "assets": failed`,
		`Download "notes": fetched`,
	)
	assertOutputOrder(stderr,
		`Download "assets": starting`+"\n",
		`Download "assets": transfer failed`+"\n",
		`Download "notes": starting`+"\n",
		`Download "notes": transfer complete (100%)`+"\n",
		"fixture registry failure", `download "assets"`, "source",
	)
	if _, err := os.Stat("project/assets"); !os.IsNotExist(err) {
		t.Errorf("extraction ran after failed refresh, destination stat error = %v", err)
	}
	if got := read("project/output/notes.txt"); got != "notes" {
		t.Errorf("later download contents = %q", got)
	}

	write("project/assets.zip", archive.String(), 0o600)
	write("project/notes.txt", "source changed", 0o600)
	t.Setenv("APC_PULL_FAIL", "0")
	stdout, stderr, err = run()
	if err != nil {
		t.Fatalf("retry failed: %v (%s)", err, stderr)
	}
	assertOutputOrder(stdout, `Download "assets": fetched, extracted`, `Download "notes": already present`)
	assertOutputOrder(stderr, `Download "assets": transfer complete (100%)`+"\n", "Warning: replacing download output", "assets.zip")
	if strings.Contains(stderr, `Download "notes":`) {
		t.Errorf("reused notes reported transfer progress: %q", stderr)
	}
	if got := read("project/output/notes.txt"); got != "notes" {
		t.Errorf("download without fetch_always was refreshed: %q", got)
	}
	write(selected, strings.Replace(read(selected), "fetch_always = true", "fetch_always = false", 1), 0o600)
	if err := os.Remove("project/output/assets.zip"); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = run()
	if err != nil {
		t.Fatalf("pull with missing archive and existing extraction: %v (%s)", err, stderr)
	}
	assertOutputOrder(stdout, `Download "assets": extraction already present`)
	assertOutputOrder(stderr, "Warning: skipping missing archive", "assets.zip", "already exists")
	if _, err := os.Stat("project/output/assets.zip"); !os.IsNotExist(err) {
		t.Fatalf("archive was fetched again: %v", err)
	}
	for _, path := range []string{"project/assets/item.txt", "project/assets"} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	write("project/output/assets.zip", archive.String(), 0o600)
	stdout, stderr, err = run()
	if err != nil {
		t.Fatalf("extract existing archive: %v (%s)", err, stderr)
	}
	assertOutputOrder(stdout, `Download "assets": already present, extracted`)
	if strings.Contains(stderr, "Download ") {
		t.Errorf("extraction-only pull reported transfer progress: %q", stderr)
	}

	write(selected, strings.Replace(read(selected), "fetch_always = false", "fetch_always = true", 1), 0o600)
	write("project/assets.zip", "invalid archive", 0o600)
	stdout, stderr, err = run()
	if err == nil {
		t.Fatal("pull with an invalid archive succeeded")
	}
	assertOutputOrder(stderr, `Download "assets": transfer complete (100%)`+"\n", "extraction destination", "unrecognized archive format")
	assertOutputOrder(stdout, `Download "assets": failed`, `Download "notes": already present`)

	const pulls = "pull --policy=always -- example.org/a:latest\npull --policy=always -- example.org/z:1\n"
	if got := read(calls); got != strings.Repeat(pulls, 6) {
		t.Errorf("Podman calls = %q, want only the two distinct image pulls per invocation", got)
	}
}

func TestStartPullAnnouncement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("payload"))
	}))
	defer source.Close()
	writeLifecycleFixture(t, dir, "apc.toml", `version = 1
[pod]
name = 'demo'
[services.missing]
image = 'example.org/missing:1'
volumes = ['./missing-bind:/work']
[services.present]
image = 'example.org/present:1'
[downloads.payload]
source = '`+source.URL+`'
target = './payload'
`)
	fixture := `#!/bin/sh
case "$*" in
    'pod inspect -- demo'|'container inspect -- demo-missing'|'container inspect -- demo-present') exit 125 ;;
    'pod exists -- demo'|'container exists -- demo-missing'|'container exists -- demo-present') exit 1 ;;
    'image exists -- example.org/missing:1') exit 1 ;;
    'image exists -- example.org/present:1') exit 0 ;;
    'pull --policy=missing -- example.org/missing:1')
        grep -Fqx 'Pulling example.org/missing:1…' start-stderr
        exit $? ;;
esac
printf 'unexpected Podman call: %s\n' "$*" >&2
exit 125
`
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(fixture), 0o700); err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create("start-stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"start"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(stderr)
	err = cmd.ExecuteContext(projectstate.WithLifecycleHome(t.Context(), t.TempDir()))
	if err == nil || !strings.Contains(err.Error(), "host bind source") {
		t.Fatalf("start error = %v, want the bind check after image preparation", err)
	}
	output, err := os.ReadFile("start-stderr")
	if err != nil {
		t.Fatal(err)
	}
	announcements, _, _ := strings.Cut(string(output), "Error:")
	if want := "Pulling example.org/missing:1…\n" +
		"Download \"payload\": starting\nDownload \"payload\": transfer complete (7 bytes)\n"; announcements != want {
		t.Errorf("announcements = %q, want %q", announcements, want)
	}
}
