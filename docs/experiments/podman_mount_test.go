//go:build podmanmountprobe

package experiments

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/config"
)

func TestConfigRelativePodmanMounts(t *testing.T) {
	root, err := filepath.EvalSymlinks(mountProbeFixtureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(root, "project with spaces")
	// Give the caller and the project different parents so a caller-relative
	// resolution also fails for the ../ bind.
	workingDir := filepath.Join(root, "invocation", "caller")
	childSource := filepath.Join(projectDir, "child data")
	parentSource := filepath.Join(root, "sibling data")
	marker := rand.Text()
	for _, dir := range []string{workingDir, childSource, parentSource} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, contents := range map[string]string{
		filepath.Join(projectDir, "apc.toml"): `version = 1
[pod]
name = "mount-probe"
[services.probe]
image = "docker.io/library/busybox:1.37.0"
volumes = ["./child data:/probe/child:ro", "../sibling data:/probe/sibling:ro", "./missing data:/probe/missing:ro"]
`,
		filepath.Join(childSource, "marker"):  "apc child " + marker,
		filepath.Join(parentSource, "marker"): "apc sibling " + marker,
	} {
		if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	project, err := config.Load(t.Context(), config.Options{
		Directory: workingDir,
		Path:      filepath.Join("..", "..", filepath.Base(projectDir), "apc.toml"),
	})
	if err != nil {
		t.Fatal(err)
	}
	relative := []string{"./child data:/probe/child:ro", "../sibling data:/probe/sibling:ro", "./missing data:/probe/missing:ro"}
	sources := []string{childSource, parentSource, filepath.Join(projectDir, "missing data")}
	names := []string{"child", "sibling", "missing"}
	service := project.Services["probe"]
	if len(service.Volumes) != len(sources) {
		t.Fatalf("got runtime volumes %q, want %d volumes", service.Volumes, len(sources))
	}
	t.Logf("host=%s/%s; config=%q; Podman working directory=%q", runtime.GOOS, runtime.GOARCH, project.Path, workingDir)
	for i, source := range sources {
		if want := source + ":/probe/" + names[i] + ":ro"; service.Volumes[i] != want {
			t.Fatalf("resolved %q to %q, want %q", relative[i], service.Volumes[i], want)
		}
		t.Logf("%q resolves to %q", relative[i], service.Volumes[i])
	}
	data, err := os.ReadFile(filepath.Join(projectDir, "apc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var exported struct{ Services map[string]config.Container }
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	if got := exported.Services["probe"].Volumes; !slices.Equal(got, relative) {
		t.Fatalf("exported volumes %q, want %q", got, relative)
	}

	t.Run("Podman", func(t *testing.T) {
		image := os.Getenv("APC_PODMAN_PROBE_IMAGE")
		if image == "" {
			t.Skip("set APC_PODMAN_PROBE_IMAGE to a local BusyBox image to enable the runtime probe")
		}
		if _, err := exec.LookPath("podman"); err != nil {
			t.Fatal(err)
		}
		if _, err := runMountProbe(t, workingDir, "--version"); err != nil {
			t.Fatalf("could not obtain the Podman client version: %v", err)
		}
		if _, err := runMountProbe(t, workingDir, "version"); err != nil {
			t.Fatalf("could not obtain versions for the selected backend: %v", err)
		}
		if _, err := runMountProbe(t, workingDir, "image", "inspect", "--format", "{{.Id}} {{.Digest}}", image); err != nil {
			t.Fatalf("could not identify the local probe image: %v", err)
		}
		for i, name := range names[:2] {
			t.Run(name, func(t *testing.T) {
				stdout, err := runMountProbe(t, workingDir, mountProbeArgs(image, service.Volumes[i], name)...)
				want := "apc " + name + " " + marker
				if err != nil || stdout != want {
					t.Fatalf("container read %q, want %q (error: %v)", stdout, want, err)
				}
			})
		}
		t.Run("missing", func(t *testing.T) {
			_, err := runMountProbe(t, workingDir, mountProbeArgs(image, service.Volumes[2], "missing")...)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 125 || !strings.Contains(string(exitErr.Stderr), "missing data") {
				t.Fatalf("want Podman to reject the missing bind source, got %v", err)
			}
		})
	})
}

func mountProbeFixtureDir(t *testing.T) string {
	t.Helper()
	parent := os.Getenv("APC_PODMAN_PROBE_KEEP_UNDER")
	if parent == "" {
		return t.TempDir()
	}
	dir, err := os.MkdirTemp(parent, "apc-mount-probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("retaining fixture for guest inspection at %q", dir)
	return dir
}

func mountProbeArgs(image, volume, name string) []string {
	return []string{"run", "--rm", "--pull=never", "--network=none", "--volume", volume,
		"--entrypoint", "/bin/cat", image, "/probe/" + name + "/marker"}
}

func runMountProbe(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	t.Logf("podman %q: %v\nstdout:\n%s\nstderr:\n%s", args, err, stdout, stderr.Bytes())
	if exitErr, ok := err.(*exec.ExitError); ok {
		exitErr.Stderr = stderr.Bytes()
	}
	if ctx.Err() != nil {
		return string(stdout), ctx.Err()
	}
	return string(stdout), err
}
