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
	"path"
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
	fileSource := filepath.Join(projectDir, "marker file")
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
volumes = ["./child data:/probe/child:ro", "../sibling data:/probe/sibling:ro", "./marker file:/probe/marker file:ro", "./missing data:/probe/missing:ro"]
`,
		filepath.Join(childSource, "marker"):  "apc child " + marker,
		filepath.Join(parentSource, "marker"): "apc sibling " + marker,
		fileSource:                            "apc file " + marker,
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
	mounts := []struct {
		name, relative, source, target, markerPath string
	}{
		{"child", "./child data:/probe/child:ro", childSource, "/probe/child", "/probe/child/marker"},
		{"sibling", "../sibling data:/probe/sibling:ro", parentSource, "/probe/sibling", "/probe/sibling/marker"},
		{"file", "./marker file:/probe/marker file:ro", fileSource, "/probe/marker file", "/probe/marker file"},
		{"missing", "./missing data:/probe/missing:ro", filepath.Join(projectDir, "missing data"), "/probe/missing", "/probe/missing/marker"},
	}
	service := project.Services["probe"]
	if len(service.Volumes) != len(mounts) {
		t.Fatalf("got runtime volumes %q, want %d volumes", service.Volumes, len(mounts))
	}
	t.Logf("host=%s/%s; config=%q; Podman working directory=%q", runtime.GOOS, runtime.GOARCH, project.Path, workingDir)
	relative := make([]string, len(mounts))
	for i, mount := range mounts {
		relative[i] = mount.relative
		if want := mount.source + ":" + mount.target + ":ro"; service.Volumes[i] != want {
			t.Fatalf("resolved %q to %q, want %q", mount.relative, service.Volumes[i], want)
		}
		t.Logf("%q resolves to %q", mount.relative, service.Volumes[i])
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
		checkVolumes := func(t *testing.T, volumes []string) {
			for i, mount := range mounts {
				t.Run(mount.name, func(t *testing.T) {
					stdout, err := runMountProbe(t, workingDir, mountProbeArgs(image, volumes[i], mount.markerPath)...)
					if mount.name == "missing" {
						var exitErr *exec.ExitError
						if !errors.As(err, &exitErr) || exitErr.ExitCode() != 125 || !strings.Contains(string(exitErr.Stderr), filepath.Base(mount.source)) {
							t.Fatalf("want Podman to reject the missing bind source, got %v", err)
						}
						return
					}
					want := "apc " + mount.name + " " + marker
					if err != nil || stdout != want {
						t.Fatalf("container read %q, want %q (error: %v)", stdout, want, err)
					}
				})
			}
		}
		t.Run("native", func(t *testing.T) {
			checkVolumes(t, service.Volumes)
		})
		if guestParent := os.Getenv("APC_PODMAN_PROBE_GUEST_UNDER"); guestParent != "" {
			t.Run("guest", func(t *testing.T) {
				if !path.IsAbs(guestParent) || os.Getenv("APC_PODMAN_PROBE_KEEP_UNDER") == "" {
					t.Fatal("set APC_PODMAN_PROBE_GUEST_UNDER to the absolute guest path corresponding to APC_PODMAN_PROBE_KEEP_UNDER")
				}
				guestRoot := path.Join(guestParent, filepath.Base(root))
				guestVolumes := make([]string, len(mounts))
				for i, mount := range mounts {
					rel, err := filepath.Rel(root, mount.source)
					if err != nil {
						t.Fatal(err)
					}
					guestSource := path.Join(guestRoot, filepath.ToSlash(rel))
					guestVolumes[i] = guestSource + ":" + mount.target + ":ro"
				}
				checkVolumes(t, guestVolumes)
			})
		}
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

func mountProbeArgs(image, volume, markerPath string) []string {
	return []string{"run", "--rm", "--pull=never", "--network=none", "--volume", volume,
		"--entrypoint", "/bin/cat", image, markerPath}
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
