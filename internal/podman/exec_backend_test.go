package podman

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const privateExecInfo = `{"host":{"serviceIsRemote":false,"hostname":"local","security":{"rootless":true}},
	"store":{"graphRoot":"/graph","runRoot":"/run"},"version":{"APIVersion":"5.4.2"}}`

func TestPrivateExecBackend(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("requires local rootless Linux adapter")
	}
	var privateSocket string
	cli := CLI{command: func(ctx context.Context, args ...string) *exec.Cmd {
		if slices.Equal(args, []string{"info", "--format", "json"}) {
			return startProcess(ctx, privateExecInfo)
		}
		if len(args) != 5 || !slices.Equal(args[:4], []string{"--remote=false", "system", "service", "--time=0"}) {
			t.Fatalf("unexpected Podman args %q", args)
		}
		privateSocket = strings.TrimPrefix(args[4], "unix://")
		return execBackendProcess(t, ctx, "service", privateSocket)
	}}
	code, err := cli.ExecService(t.Context(), serviceMutationTarget(), []string{"fixture"}, strings.NewReader(""), io.Discard, io.Discard)
	if code != 0 || err == nil || !strings.Contains(err.Error(), "HTTP 409") {
		t.Fatalf("ExecService = %d, %v, want the private API's response", code, err)
	}
	if _, err := os.Stat(filepath.Dir(privateSocket)); !os.IsNotExist(err) {
		t.Fatalf("private API socket directory still exists: %v", err)
	}
}

func TestMachineExecBackend(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest command fixture requires a POSIX shell")
	}
	for _, tt := range []struct {
		name, guestUID, want string
	}{
		{name: "verified", guestUID: "501", want: "HTTP 409"},
		{name: "wrong guest account", guestUID: "502", want: "verify Podman API socket"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CONTAINER_CONNECTION", "")
			t.Setenv("CONTAINER_HOST", "")
			dir := t.TempDir()
			writeGuestFixture(t, dir, "id", `
case "$1" in
-un) echo core ;;
-u) echo "$GUEST_UID" ;;
*) exit 99 ;;
esac
`)
			writeGuestFixture(t, dir, "podman", `
case "$*" in
"--remote=false info --format "*) printf '%s\n' "$STORE" ;;
"--url unix:///run/user/501/podman/podman.sock system dial-stdio")
	exec "$APC_TEST_EXE" -test.run='^TestExecBackendProcess$' -- relay "$FIXTURE_SOCKET" ;;
*) exit 99 ;;
esac
`)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			socketDir, err := os.MkdirTemp("", "apc-exec-test-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(socketDir)
			socket := filepath.Join(socketDir, "api.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: execBackendHandler(strings.Replace(remoteBackend, `"host":`, `"version":{"APIVersion":"5.4.2"},"host":`, 1))}
			go server.Serve(listener)
			t.Cleanup(func() { _ = server.Close() })

			cli := mutationTestCLI(t, "", "", "", func(ctx context.Context, args ...string) *exec.Cmd {
				want := []string{"machine", "ssh", "--username", "core", "--", "vm"}
				if len(args) != len(want)+1 || !slices.Equal(args[:len(want)], want) {
					t.Fatalf("SSH args = %q, want prefix %q", args, want)
				}
				cmd := exec.CommandContext(ctx, "sh", "-c", args[len(want)])
				cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
					"GUEST_UID="+tt.guestUID, "APC_TEST_EXE="+exe, "FIXTURE_SOCKET="+socket,
					"APC_TEST_EXEC_BACKEND=1", `STORE="guest" "/graph's root" "/run root" true`)
				return cmd
			})
			_, err = cli.ExecService(t.Context(), serviceMutationTarget(), []string{"fixture"}, strings.NewReader(""), io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ExecService = %v, want %q", err, tt.want)
			}
		})
	}
}

func execBackendProcess(t *testing.T, ctx context.Context, mode, socket string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestExecBackendProcess$", "--", mode, socket)
	cmd.Env = append(os.Environ(), "APC_TEST_EXEC_BACKEND=1")
	return cmd
}

func TestExecBackendProcess(t *testing.T) {
	if os.Getenv("APC_TEST_EXEC_BACKEND") == "" {
		return
	}
	socket := os.Args[4]
	switch os.Args[3] {
	case "service":
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal(http.Serve(listener, execBackendHandler(privateExecInfo)))
	case "relay":
		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		go func() {
			_, _ = io.Copy(conn, os.Stdin)
			_ = conn.CloseWrite()
		}()
		if _, err := io.Copy(os.Stdout, conn); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	default:
		t.Fatal("unknown fixture mode")
	}
}

func execBackendHandler(info string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v4.8.0/libpod/info":
			fmt.Fprint(w, info)
		case r.Method == http.MethodPost && r.URL.Path == "/v4.8.0/libpod/containers/"+strings.Repeat("a", 64)+"/exec":
			w.WriteHeader(http.StatusConflict)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}
