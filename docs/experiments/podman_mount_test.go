//go:build podmanmountprobe

package experiments

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
	linkMode := os.Getenv("APC_PODMAN_PROBE_SYMLINK")
	childData := childSource
	switch linkMode {
	case "":
	case "relative", "absolute":
		childData = filepath.Join(projectDir, "child target")
	default:
		t.Fatal("APC_PODMAN_PROBE_SYMLINK must be relative or absolute")
	}
	marker := rand.Text()
	for _, dir := range []string{workingDir, childData, parentSource} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if linkMode != "" {
		target := childData
		if linkMode == "relative" {
			target = filepath.Base(childData)
		}
		if err := os.Symlink(target, childSource); err != nil {
			t.Fatalf("create %s bind source symlink: %v", linkMode, err)
		}
		t.Logf("%s bind source symlink %q points to %q", linkMode, childSource, target)
	}
	for name, contents := range map[string]string{
		filepath.Join(projectDir, "apc.toml"): `version = 1
[pod]
name = "mount-probe"
[services.probe]
image = "docker.io/library/busybox:1.37.0"
volumes = ["./child data:/probe/child:ro", "../sibling data:/probe/sibling:ro", "./marker file:/probe/marker file:ro", "./missing data:/probe/missing:ro"]
`,
		filepath.Join(childData, "marker"):    "apc child " + marker,
		filepath.Join(parentSource, "marker"): "apc sibling " + marker,
		fileSource:                            "apc file " + marker,
	} {
		if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if linkMode != "" {
		data, err := os.ReadFile(filepath.Join(childSource, "marker"))
		if err != nil {
			t.Fatalf("read fixture marker through host symlink: %v", err)
		}
		if string(data) != "apc child "+marker {
			t.Fatalf("host symlink %q returned the wrong fixture marker", childSource)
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
		name, relative, source, target, markerFile string
	}{
		{"child", "./child data:/probe/child:ro", childSource, "/probe/child", "marker"},
		{"sibling", "../sibling data:/probe/sibling:ro", parentSource, "/probe/sibling", "marker"},
		{"file", "./marker file:/probe/marker file:ro", fileSource, "/probe/marker file", ""},
		{"missing", "./missing data:/probe/missing:ro", filepath.Join(projectDir, "missing data"), "/probe/missing", "marker"},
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
		machine := os.Getenv("APC_PODMAN_PROBE_MACHINE")
		if image == "" && machine == "" {
			t.Skip("set APC_PODMAN_PROBE_IMAGE for container reads or APC_PODMAN_PROBE_MACHINE for SSH reads")
		}
		if _, err := exec.LookPath("podman"); err != nil {
			t.Fatal(err)
		}
		if _, err := runMountProbe(t, workingDir, "--version"); err != nil {
			t.Fatalf("could not obtain the Podman client version: %v", err)
		}
		guestParent := os.Getenv("APC_PODMAN_PROBE_GUEST_UNDER")
		var guestRoot string
		var guestSources []string
		if guestParent != "" || machine != "" {
			if !path.IsAbs(guestParent) || os.Getenv("APC_PODMAN_PROBE_KEEP_UNDER") == "" {
				t.Fatal("set APC_PODMAN_PROBE_GUEST_UNDER to the absolute guest path corresponding to APC_PODMAN_PROBE_KEEP_UNDER")
			}
			guestRoot = path.Join(guestParent, filepath.Base(root))
			for _, mount := range mounts {
				rel, err := filepath.Rel(root, mount.source)
				if err != nil {
					t.Fatal(err)
				}
				guestSources = append(guestSources, path.Join(guestRoot, filepath.ToSlash(rel)))
			}
		}
		connection, err := mountProbeConnection(machine, os.Getenv("CONTAINER_CONNECTION"))
		if err != nil {
			t.Fatal(err)
		}
		var sshUser string
		if machine != "" {
			t.Run("machine", func(t *testing.T) {
				if _, err := runMountProbe(t, workingDir, "machine", "list", "--format", "{{.Name}} {{.VMType}}"); err != nil {
					t.Errorf("could not list machine providers: %v", err)
				}
				state, err := runMountProbe(t, workingDir, "machine", "inspect", "--format", "{{.Name}} {{.State}}", "--", machine)
				if err != nil {
					t.Fatalf("could not inspect machine %q: %v", machine, err)
				}
				if want := machine + " running"; strings.TrimSpace(state) != want {
					t.Fatalf("machine inspect reported %q, want %q", state, want)
				}
				user := "root"
				if connection == machine {
					output, err := runMountProbe(t, workingDir, "machine", "inspect", "--format", "{{.SSHConfig.RemoteUsername}}", "--", machine)
					if err != nil {
						t.Fatalf("could not inspect the rootless SSH user for machine %q: %v", machine, err)
					}
					user = strings.TrimSpace(output)
					if user == "" {
						t.Fatalf("machine %q reported an empty rootless SSH user", machine)
					}
				}
				sshUser = user
				runSSH := func(t *testing.T, command string) (string, error) {
					t.Helper()
					return runMountProbe(t, workingDir, "machine", "ssh", "--username", sshUser, "--", machine, command)
				}
				if _, err := runSSH(t, mountProbeGuestFilesystemCommand(guestRoot)); err != nil {
					t.Logf("could not identify the guest filesystem for %q: %v", guestRoot, err)
				}
				for i, mount := range mounts {
					if mount.name == "missing" {
						continue
					}
					t.Run(mount.name, func(t *testing.T) {
						guestMarker := path.Join(guestSources[i], mount.markerFile)
						stdout, err := runSSH(t, mountProbeGuestCommand(guestMarker))
						want := "apc " + mount.name + " " + marker
						if err != nil || stdout != want {
							t.Fatalf("guest read %q, want %q (error: %v)", stdout, want, err)
						}
					})
				}
			})
		}
		if image == "" {
			t.Log("container reads disabled; set APC_PODMAN_PROBE_IMAGE to a local BusyBox image to enable them")
			return
		}
		if machine != "" {
			if sshUser == "" {
				return
			}
			verifyMountProbeConnection(t, workingDir, machine, connection, sshUser)
		}
		runBackend := func(t *testing.T, args ...string) (string, error) {
			t.Helper()
			if connection != "" {
				args = append([]string{"--connection=" + connection}, args...)
			}
			return runMountProbe(t, workingDir, args...)
		}
		if _, err := runBackend(t, "version"); err != nil {
			t.Fatalf("could not obtain versions for the selected backend: %v", err)
		}
		if _, err := runBackend(t, "image", "inspect", "--format", "{{.Id}} {{.Digest}}", image); err != nil {
			t.Fatalf("could not identify the local probe image: %v", err)
		}
		checkVolumes := func(t *testing.T, volumes []string) {
			for i, mount := range mounts {
				t.Run(mount.name, func(t *testing.T) {
					markerPath := path.Join(mount.target, mount.markerFile)
					stdout, err := runBackend(t, mountProbeArgs(image, volumes[i], markerPath)...)
					if mount.name == "missing" {
						if !reportsMissingMountSource(err, filepath.Base(mount.source)) {
							t.Fatalf("want exit 125 with a missing-source diagnostic for %q, got %v", volumes[i], err)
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
		if guestSources != nil {
			t.Run("guest", func(t *testing.T) {
				guestVolumes := make([]string, len(mounts))
				for i, mount := range mounts {
					guestVolumes[i] = guestSources[i] + ":" + mount.target + ":ro"
				}
				checkVolumes(t, guestVolumes)
			})
		}
	})
}

func mountProbeConnection(machine, selected string) (string, error) {
	if machine == "" {
		return "", nil
	}
	switch selected {
	case "", machine:
		return machine, nil
	case machine + "-root":
		return selected, nil
	default:
		return "", fmt.Errorf("for machine %q, set CONTAINER_CONNECTION to %q or %q", machine, machine, machine+"-root")
	}
}

func verifyMountProbeConnection(t *testing.T, dir, machine, connection, user string) {
	t.Helper()
	output, err := runMountProbe(t, dir, "machine", "inspect", "--format", "{{.SSHConfig.Port}}", "--", machine)
	if err != nil {
		t.Fatalf("could not inspect SSH port for machine %q: %v", machine, err)
	}
	port, err := strconv.ParseUint(strings.TrimSpace(output), 10, 16)
	if err != nil || port == 0 {
		t.Fatalf("machine %q reported invalid SSH port %q", machine, output)
	}
	// Connection listings can contain private endpoints and identity paths.
	connections, _, err := captureMountProbe(t, dir, "system", "connection", "list", "--format", "json")
	if err != nil {
		t.Fatalf("could not list Podman connections: %v", err)
	}
	if err := checkMountProbeConnection(connections, connection, user, int(port)); err != nil {
		t.Fatal(err)
	}
	t.Logf("connection %q matches the SSH user and local port %d for machine %q", connection, port, machine)
}

func checkMountProbeConnection(output, selected, user string, machinePort int) error {
	var connections []struct{ Name, URI string }
	if err := json.Unmarshal([]byte(output), &connections); err != nil {
		return fmt.Errorf("could not decode Podman connections")
	}
	for _, connection := range connections {
		if connection.Name != selected {
			continue
		}
		endpoint, err := url.Parse(connection.URI)
		if err != nil || endpoint.Scheme != "ssh" {
			return fmt.Errorf("connection %q must use local SSH", selected)
		}
		host := endpoint.Hostname()
		if host != "localhost" && !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("connection %q must use local SSH", selected)
		}
		if endpoint.Port() != strconv.Itoa(machinePort) {
			return fmt.Errorf("connection %q uses SSH port %q, want machine port %d", selected, endpoint.Port(), machinePort)
		}
		if endpoint.User.Username() != user {
			return fmt.Errorf("connection %q uses a different SSH user from the machine probe", selected)
		}
		return nil
	}
	return fmt.Errorf("connection %q is not registered", selected)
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

func reportsMissingMountSource(err error, sourceName string) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 125 {
		return false
	}
	// Match the reported source basename because the remote client can
	// translate the host path before the Linux backend checks it.
	want := "/" + sourceName + ": no such file or directory"
	for line := range strings.Lines(string(exitErr.Stderr)) {
		if strings.HasSuffix(strings.TrimSpace(line), want) {
			return true
		}
	}
	return false
}

func mountProbeGuestCommand(markerPath string) string {
	return "cat " + quoteMountProbeGuestPath(markerPath)
}

func mountProbeGuestFilesystemCommand(fixturePath string) string {
	return "findmnt --noheadings --output TARGET,FSTYPE --target " + quoteMountProbeGuestPath(fixturePath)
}

func quoteMountProbeGuestPath(guestPath string) string {
	// The SSH server runs the command through the guest shell.
	return "'" + strings.ReplaceAll(guestPath, "'", `'\''`) + "'"
}

func TestMountProbeGuestCommand(t *testing.T) {
	got := mountProbeGuestCommand("/mnt/c/User's data/$fixture/marker file")
	want := `cat '/mnt/c/User'\''s data/$fixture/marker file'`
	if got != want {
		t.Fatalf("guest marker command = %q, want %q", got, want)
	}
}

func TestMountProbeGuestFilesystemCommand(t *testing.T) {
	got := mountProbeGuestFilesystemCommand("/mnt/c/User's data/$fixture")
	want := `findmnt --noheadings --output TARGET,FSTYPE --target '/mnt/c/User'\''s data/$fixture'`
	if got != want {
		t.Fatalf("guest filesystem command = %q, want %q", got, want)
	}
}

func TestMountProbeConnection(t *testing.T) {
	for _, test := range []struct {
		name, machine, selected, want string
		wantError                     bool
	}{
		{name: "standalone", selected: "elsewhere"},
		{name: "machine rootless", machine: "probe-vm", want: "probe-vm"},
		{name: "machine rootful", machine: "probe-vm", selected: "probe-vm-root", want: "probe-vm-root"},
		{name: "different machine", machine: "probe-vm", selected: "elsewhere", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			connection, err := mountProbeConnection(test.machine, test.selected)
			if connection != test.want || (err != nil) != test.wantError {
				t.Fatalf("connection = %q, error = %v; want %q, error present = %t", connection, err, test.want, test.wantError)
			}
		})
	}
}

func TestCheckMountProbeConnection(t *testing.T) {
	const connections = `[
		{"Name":"probe-vm","URI":"ssh://core@127.0.0.1:53298/run/user/501/podman/podman.sock","Identity":"/private/ssh/key"},
		{"Name":"probe-vm-root","URI":"ssh://root@[::1]:53298/run/podman/podman.sock"},
		{"Name":"other","URI":"ssh://core@127.0.0.1:53299/run/user/501/podman/podman.sock"},
		{"Name":"no-user","URI":"ssh://127.0.0.1:53298/run/user/501/podman/podman.sock"},
		{"Name":"remote","URI":"ssh://core@example.com:53298/run/user/501/podman/podman.sock"},
		{"Name":"tcp","URI":"tcp://127.0.0.1:53298"}
	]`
	for _, test := range []struct {
		name, user, want string
	}{
		{name: "probe-vm", user: "core"},
		{name: "probe-vm-root", user: "root"},
		{name: "probe-vm-root", user: "core", want: "different SSH user"},
		{name: "no-user", user: "core", want: "different SSH user"},
		{name: "other", user: "core", want: "53299"},
		{name: "remote", user: "core", want: "local SSH"},
		{name: "tcp", user: "core", want: "local SSH"},
		{name: "missing", user: "core", want: "not registered"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := checkMountProbeConnection(connections, test.name, test.user, 53298)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("connection check error = %v, want %q", err, test.want)
			}
		})
	}
}

func runMountProbe(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	stdout, stderr, err := captureMountProbe(t, dir, args...)
	t.Logf("podman %q: %v\nstdout:\n%s\nstderr:\n%s", args, err, stdout, stderr)
	if exitErr, ok := err.(*exec.ExitError); ok {
		exitErr.Stderr = stderr
	}
	return stdout, err
}

func captureMountProbe(t *testing.T, dir string, args ...string) (string, []byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return string(stdout), stderr.Bytes(), err
}
