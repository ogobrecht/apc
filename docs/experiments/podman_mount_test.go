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

type mountProbeCase struct {
	name, relative, source, target, markerFile string
	missing                                    bool
}

func (m mountProbeCase) volume(source string) string {
	return source + ":" + m.target + ":ro"
}

type mountProbeFixture struct {
	root, projectDir, workingDir, marker string
	mounts                               []mountProbeCase
}

func TestConfigRelativePodmanMounts(t *testing.T) {
	fixture := newMountProbeFixture(t)
	nativeVolumes := fixture.checkConfig(t)
	t.Run("Podman", func(t *testing.T) {
		fixture.checkPodman(t, nativeVolumes)
	})
}

func newMountProbeFixture(t *testing.T) mountProbeFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(mountProbeFixtureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(root, "project with spaces")
	// Give the caller and the project different parents so a caller-relative
	// resolution also fails for the ../ bind.
	workingDir := filepath.Join(root, "invocation", "caller")
	childSource := filepath.Join(projectDir, "child data")
	siblingSource := filepath.Join(root, "sibling data")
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
	for _, dir := range []string{workingDir, childData, siblingSource} {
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
		filepath.Join(childData, "marker"):     "apc child " + marker,
		filepath.Join(siblingSource, "marker"): "apc sibling " + marker,
		fileSource:                             "apc file " + marker,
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

	return mountProbeFixture{
		root:       root,
		projectDir: projectDir,
		workingDir: workingDir,
		marker:     marker,
		mounts: []mountProbeCase{
			{
				name: "child", relative: "./child data:/probe/child:ro",
				source: childSource, target: "/probe/child", markerFile: "marker",
			},
			{
				name: "sibling", relative: "../sibling data:/probe/sibling:ro",
				source: siblingSource, target: "/probe/sibling", markerFile: "marker",
			},
			{
				name: "file", relative: "./marker file:/probe/marker file:ro",
				source: fileSource, target: "/probe/marker file",
			},
			{
				name: "missing", relative: "./missing data:/probe/missing:ro",
				source: filepath.Join(projectDir, "missing data"), target: "/probe/missing",
				markerFile: "marker", missing: true,
			},
		},
	}
}

func (f mountProbeFixture) checkConfig(t *testing.T) []string {
	t.Helper()
	project, err := config.Load(t.Context(), config.Options{
		Directory: f.workingDir,
		Path:      filepath.Join("..", "..", filepath.Base(f.projectDir), "apc.toml"),
	})
	if err != nil {
		t.Fatal(err)
	}
	volumes := project.Services["probe"].Volumes
	if len(volumes) != len(f.mounts) {
		t.Fatalf("got runtime volumes %q, want %d volumes", volumes, len(f.mounts))
	}
	t.Logf("host=%s/%s; config=%q; Podman working directory=%q", runtime.GOOS, runtime.GOARCH, project.Path, f.workingDir)
	relative := make([]string, len(f.mounts))
	for i, mount := range f.mounts {
		relative[i] = mount.relative
		if want := mount.volume(mount.source); volumes[i] != want {
			t.Fatalf("resolved %q to %q, want %q", mount.relative, volumes[i], want)
		}
		t.Logf("%q resolves to %q", mount.relative, volumes[i])
	}
	data, err := os.ReadFile(filepath.Join(f.projectDir, ".apc/config.json"))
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
	return volumes
}

func (f mountProbeFixture) checkPodman(t *testing.T, nativeVolumes []string) {
	t.Helper()
	image := os.Getenv("APC_PODMAN_PROBE_IMAGE")
	machine := os.Getenv("APC_PODMAN_PROBE_MACHINE")
	if image == "" && machine == "" {
		t.Skip("set APC_PODMAN_PROBE_IMAGE for container reads or APC_PODMAN_PROBE_MACHINE for SSH reads")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	if _, err := runMountProbe(t, f.workingDir, "--version"); err != nil {
		t.Fatalf("could not obtain the Podman client version: %v", err)
	}

	guestRoot, guestSources := f.guestPaths(t, machine)
	connection, err := mountProbeConnection(machine, os.Getenv("CONTAINER_CONNECTION"))
	if err != nil {
		t.Fatal(err)
	}
	var sshUser string
	if machine != "" {
		t.Run("machine", func(t *testing.T) {
			sshUser = f.inspectMachineSSHUser(t, machine, connection)
			f.checkGuestMarkers(t, machine, sshUser, guestRoot, guestSources)
		})
	}
	if image == "" {
		t.Log("container reads disabled; set APC_PODMAN_PROBE_IMAGE to a local BusyBox image to enable them")
		return
	}
	// A failed marker read still allows container checks once the SSH user is known.
	if machine != "" && sshUser == "" {
		return
	}
	if machine != "" {
		verifyMountProbeConnection(t, f.workingDir, machine, connection, sshUser)
	}
	runBackend := func(t *testing.T, args ...string) (string, error) {
		t.Helper()
		if connection != "" {
			args = append([]string{"--connection=" + connection}, args...)
		}
		return runMountProbe(t, f.workingDir, args...)
	}
	if _, err := runBackend(t, "version"); err != nil {
		t.Fatalf("could not obtain versions for the selected backend: %v", err)
	}
	if _, err := runBackend(t, "image", "inspect", "--format", "{{.Id}} {{.Digest}}", image); err != nil {
		t.Fatalf("could not identify the local probe image: %v", err)
	}

	t.Run("native", func(t *testing.T) {
		f.checkVolumes(t, runBackend, image, nativeVolumes)
	})
	if guestSources != nil {
		t.Run("guest", func(t *testing.T) {
			guestVolumes := make([]string, len(f.mounts))
			for i, mount := range f.mounts {
				guestVolumes[i] = mount.volume(guestSources[i])
			}
			f.checkVolumes(t, runBackend, image, guestVolumes)
		})
	}
}

func (f mountProbeFixture) guestPaths(t *testing.T, machine string) (string, []string) {
	t.Helper()
	guestParent := os.Getenv("APC_PODMAN_PROBE_GUEST_UNDER")
	if guestParent == "" && machine == "" {
		return "", nil
	}
	if !path.IsAbs(guestParent) || os.Getenv("APC_PODMAN_PROBE_KEEP_UNDER") == "" {
		t.Fatal("set APC_PODMAN_PROBE_GUEST_UNDER to the absolute guest path corresponding to APC_PODMAN_PROBE_KEEP_UNDER")
	}
	guestRoot := path.Join(guestParent, filepath.Base(f.root))
	guestSources := make([]string, len(f.mounts))
	for i, mount := range f.mounts {
		relative, err := filepath.Rel(f.root, mount.source)
		if err != nil {
			t.Fatal(err)
		}
		guestSources[i] = path.Join(guestRoot, filepath.ToSlash(relative))
	}
	return guestRoot, guestSources
}

func (f mountProbeFixture) inspectMachineSSHUser(t *testing.T, machine, connection string) string {
	t.Helper()
	if _, err := runMountProbe(t, f.workingDir, "machine", "list", "--format", "{{.Name}} {{.VMType}}"); err != nil {
		t.Errorf("could not list machine providers: %v", err)
	}
	state, err := runMountProbe(t, f.workingDir, "machine", "inspect", "--format", "{{.Name}} {{.State}}", "--", machine)
	if err != nil {
		t.Fatalf("could not inspect machine %q: %v", machine, err)
	}
	if want := machine + " running"; strings.TrimSpace(state) != want {
		t.Fatalf("machine inspect reported %q, want %q", state, want)
	}
	if connection != machine {
		return "root"
	}
	output, err := runMountProbe(t, f.workingDir, "machine", "inspect", "--format", "{{.SSHConfig.RemoteUsername}}", "--", machine)
	if err != nil {
		t.Fatalf("could not inspect the rootless SSH user for machine %q: %v", machine, err)
	}
	user := strings.TrimSpace(output)
	if user == "" {
		t.Fatalf("machine %q reported an empty rootless SSH user", machine)
	}
	return user
}

func (f mountProbeFixture) checkGuestMarkers(t *testing.T, machine, user, guestRoot string, guestSources []string) {
	t.Helper()
	runSSH := func(t *testing.T, command string) (string, error) {
		t.Helper()
		return runMountProbe(t, f.workingDir, "machine", "ssh", "--username", user, "--", machine, command)
	}
	if _, err := runSSH(t, mountProbeGuestFilesystemCommand(guestRoot)); err != nil {
		t.Logf("could not identify the guest filesystem for %q: %v", guestRoot, err)
	}
	for i, mount := range f.mounts {
		if mount.missing {
			continue
		}
		t.Run(mount.name, func(t *testing.T) {
			guestMarker := path.Join(guestSources[i], mount.markerFile)
			stdout, err := runSSH(t, mountProbeGuestCommand(guestMarker))
			want := "apc " + mount.name + " " + f.marker
			if err != nil || stdout != want {
				t.Fatalf("guest read %q, want %q (error: %v)", stdout, want, err)
			}
		})
	}
}

func (f mountProbeFixture) checkVolumes(t *testing.T, runBackend func(*testing.T, ...string) (string, error), image string, volumes []string) {
	t.Helper()
	for i, mount := range f.mounts {
		t.Run(mount.name, func(t *testing.T) {
			volume := volumes[i]
			markerPath := path.Join(mount.target, mount.markerFile)
			stdout, err := runBackend(t, mountProbeArgs(image, volume, markerPath)...)
			if mount.missing {
				if !reportsMissingMountSource(err, filepath.Base(mount.source)) {
					t.Fatalf("want exit 125 with a missing-source diagnostic for %q, got %v", volume, err)
				}
				return
			}
			want := "apc " + mount.name + " " + f.marker
			if err != nil || stdout != want {
				t.Fatalf("container read %q, want %q (error: %v)", stdout, want, err)
			}
		})
	}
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
