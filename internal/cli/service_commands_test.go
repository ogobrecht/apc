package cli_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/cli"
)

const commandPodman = `if [ "$1:$2:$3" = info:--format:json ]; then
	printf '%s\n' "$APC_BACKEND"
	exit 0
fi
`

func TestServiceCustomCommand(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("exercises the local rootless Linux adapter")
	}
	containerID, sessionID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	argv := []string{"program", "fixed value", "$HOME; *", "--help", "--", ""}
	const (
		vanishBeforeInspect = "inspect"
		vanishOnAttach      = "start"
	)
	for _, tt := range []struct {
		name, state, role, wantDiagnostic string
		vanishAt                          string
		replaced, failCleanup, cancel     bool
		wantCode                          int
		wantRoutes                        []string
	}{
		{name: "running", state: "running", role: "service", wantCode: 37, wantRoutes: []string{"info", "create", "inspect", "start", "inspect", "remove"}},
		{name: "replacement", state: "running", role: "service", replaced: true, wantCode: 1, wantDiagnostic: "could not verify that exec session belongs", wantRoutes: []string{"info", "create", "inspect", "remove"}},
		{name: "service vanishes before session verification", state: "running", role: "service", vanishAt: vanishBeforeInspect, wantCode: 1, wantDiagnostic: "verified Service or exec session is unavailable", wantRoutes: []string{"info", "create", "inspect", "remove", "inspect"}},
		{name: "service vanishes before attach", state: "running", role: "service", vanishAt: vanishOnAttach, wantCode: 1, wantDiagnostic: "verified Service or exec session is unavailable", wantRoutes: []string{"info", "create", "inspect", "start", "remove", "inspect"}},
		{name: "cleanup failure preserves status", state: "running", role: "service", failCleanup: true, wantCode: 37, wantDiagnostic: "clean up exec session", wantRoutes: []string{"info", "create", "inspect", "start", "inspect", "remove"}},
		{name: "cancellation cleans up the attached session", state: "running", role: "service", cancel: true, wantCode: 1, wantDiagnostic: "context canceled", wantRoutes: []string{"info", "create", "inspect", "start", "remove"}},
		{name: "stopped", state: "exited", role: "service", wantCode: 1, wantDiagnostic: "container is not running"},
		{name: "paused", state: "paused", role: "service", wantCode: 1, wantDiagnostic: "container is not running"},
		{name: "outside pod", state: "running", role: "client", wantCode: 1, wantDiagnostic: "is not a member"},
		{name: "missing", wantCode: 1, wantDiagnostic: "container is missing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := setupLogsProject(t, []string{"web"}, commandPodman)
			addServiceCommand(t, dir, containerID, tt.state, tt.role)
			listener := commandSocket(t)
			backend := fmt.Sprintf(`{"host":{"serviceIsRemote":false,"hostname":"fixture","security":{"rootless":true},"remoteSocket":{"path":%q}},"store":{"graphRoot":"/graph","runRoot":"/run"},"version":{"APIVersion":"5.4.2"}}`, listener.Addr().String())
			t.Setenv("APC_BACKEND", backend)
			var mu sync.Mutex
			var routes []string
			var started bool
			vanished := tt.vanishAt == vanishBeforeInspect
			record := func(route string) {
				mu.Lock()
				defer mu.Unlock()
				routes = append(routes, route)
			}
			const prefix = "/v4.8.0/libpod"
			session := prefix + "/exec/" + sessionID
			attached := make(chan struct{})
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + prefix + "/info":
					record("info")
					fmt.Fprint(w, backend)
				case "POST " + prefix + "/containers/" + containerID + "/exec":
					record("create")
					var request struct {
						Cmd                                     []string
						AttachStdin, AttachStdout, AttachStderr bool
						Tty                                     bool
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
						!slices.Equal(request.Cmd, argv) || !request.AttachStdin || !request.AttachStdout || !request.AttachStderr || request.Tty {
						t.Errorf("exec create = %+v, %v", request, err)
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"Id":%q}`, sessionID)
				case "GET " + session + "/json":
					record("inspect")
					mu.Lock()
					completed, missing := started, vanished
					mu.Unlock()
					if missing {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					actual := containerID
					if tt.replaced {
						actual = strings.Repeat("c", 64)
					}
					fmt.Fprintf(w, `{"ID":%q,"ContainerID":%q,"Running":false,"CanRemove":%t,"ExitCode":37}`, sessionID, actual, completed)
				case "POST " + session + "/start":
					record("start")
					if tt.vanishAt == vanishOnAttach {
						mu.Lock()
						vanished = true
						mu.Unlock()
						w.WriteHeader(http.StatusNotFound)
						return
					}
					mu.Lock()
					started = true
					mu.Unlock()
					serveCommandAttach(t, w, r, attached, tt.cancel)
				case "POST " + session + "/remove":
					record("remove")
					var request struct{ Force bool }
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Force {
						t.Errorf("exec cleanup = %+v, %v", request, err)
					}
					if tt.failCleanup {
						w.WriteHeader(http.StatusInternalServerError)
					} else if tt.vanishAt != "" {
						w.WriteHeader(http.StatusNotFound)
					}
				default:
					t.Errorf("unexpected API request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})}
			go server.Serve(listener)
			t.Cleanup(func() { _ = server.Close() })

			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(append([]string{"--config", filepath.Join(dir, "project.toml"), "run-web"}, argv[2:]...))
			cmd.SetIn(strings.NewReader("piped input"))
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if tt.cancel {
				reader, writer, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer reader.Close()
				defer writer.Close()
				cmd.SetIn(reader)
				go func() {
					select {
					case <-attached:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			err := cmd.ExecuteContext(ctx)
			if code := cli.ExitCode(err); code != tt.wantCode {
				t.Fatalf("exit = %d, want %d, error = %v, stderr = %q", code, tt.wantCode, err, &stderr)
			}
			wantOut, wantErr := "", ""
			if tt.wantCode == 37 {
				wantOut, wantErr = "piped input", "separate stderr\n"
			}
			if stdout.String() != wantOut || !strings.HasPrefix(stderr.String(), wantErr) ||
				tt.wantDiagnostic == "" && stderr.String() != wantErr ||
				!strings.Contains(stderr.String(), tt.wantDiagnostic) {
				t.Errorf("stdout = %q, stderr = %q", &stdout, &stderr)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(routes, tt.wantRoutes) {
				t.Errorf("requests = %q, want %q", routes, tt.wantRoutes)
			}
		})
	}
}

func addServiceCommand(t *testing.T, dir, containerID, state, role string) {
	t.Helper()
	edit := func(name string, change func(string) string) {
		t.Helper()
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(change(string(data))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	edit("project.toml", func(contents string) string {
		return contents + "[[commands]]\nname = 'run-web'\nservice = 'web'\ncommand = ['program', 'fixed value']\n"
	})
	edit("log-fixture.json", func(contents string) string {
		return strings.ReplaceAll(contents, "web-id", containerID)
	})
	if state == "" {
		if err := os.Remove(filepath.Join(dir, "log-fixture-web.json")); err != nil {
			t.Fatal(err)
		}
		return
	}
	edit("log-fixture-web.json", func(contents string) string {
		contents = strings.ReplaceAll(contents, "web-id", containerID)
		if role == "client" {
			contents = strings.Replace(contents, `"Pod":"pod-id"`, `"Pod":"another-pod"`, 1)
		}
		return fmt.Sprintf(`%s,"State":{"Status":%q}}`, strings.TrimSuffix(contents, "}"), state)
	})
}

func commandSocket(t *testing.T) net.Listener {
	t.Helper()
	dir, err := os.MkdirTemp("", "apc-test-exec-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "api.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func serveCommandAttach(t *testing.T, w http.ResponseWriter, r *http.Request, attached chan<- struct{}, cancel bool) {
	t.Helper()
	var start struct{ Tty, Detach bool }
	if err := json.NewDecoder(r.Body).Decode(&start); err != nil || start.Tty || start.Detach || r.Header.Get("Upgrade") != "tcp" {
		t.Errorf("exec attach = %+v, %v, upgrade = %q", start, err, r.Header.Get("Upgrade"))
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	conn, stream, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	fmt.Fprint(stream, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
	if err := stream.Flush(); err != nil {
		t.Error(err)
		return
	}
	close(attached)
	input, err := io.ReadAll(stream)
	if cancel {
		return
	}
	if err != nil {
		t.Error(err)
		return
	}
	frame := func(channel byte, data []byte) {
		var header [8]byte
		header[0] = channel
		binary.BigEndian.PutUint32(header[4:], uint32(len(data)))
		stream.Write(header[:])
		stream.Write(data)
	}
	frame(1, input)
	frame(2, []byte("separate stderr\n"))
	if err := stream.Flush(); err != nil {
		t.Error(err)
	}
}
