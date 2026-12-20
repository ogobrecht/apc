package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/cli"
	"github.com/ogobrecht/apc/internal/podman"
)

const logsPodman = `if [ "$1:$2" = container:logs ]; then
    shift 2
    mode=read
    if [ "$1" = --follow ]; then
        mode=follow
        shift
    fi
    if [ "$#" != 2 ] || [ "$1" != -- ]; then
        exit 125
    fi
    printf 'logs %s %s\n' "$mode" "$2" >> "$APC_FIXTURE/calls"
    case "$2" in
        web-id)
            printf 'ready\n\nfinal fragment'
            printf 'workload stderr\n' >&2
            ;;
        db-id)
            printf 'database ready\n'
            printf 'database stderr\n' >&2
            ;;
        worker-id)
            printf 'worker ready\n'
            ;;
        *) exit 125 ;;
    esac
    exit "${APC_LOGS_EXIT:-0}"
fi
`

func TestLogsSelection(t *testing.T) {
	for _, tt := range []struct {
		name      string
		services  []string
		args      []string
		exitCode  string
		wantFail  bool
		wantOut   string
		wantErr   []string
		wantCalls []string
	}{
		{
			name: "default skips missing services", services: []string{"web", "missing"},
			wantOut:   "[web] | ready\n[web] | \n[web] | final fragment\n",
			wantErr:   []string{`Skipping service "missing": container is missing`, "[web] | workload stderr\n"},
			wantCalls: []string{"logs read web-id"},
		},
		{
			name:     "mixed lengths align across streams",
			services: []string{"web", "db", "worker"},
			wantOut: "[db]     | database ready\n" +
				"[web]    | \n" +
				"[web]    | final fragment\n" +
				"[web]    | ready\n" +
				"[worker] | worker ready\n",
			wantErr:   []string{"[db]     | database stderr\n", "[web]    | workload stderr\n"},
			wantCalls: []string{"logs read db-id", "logs read web-id", "logs read worker-id"},
		},
		{
			name:     "filtered selection sets its own width",
			services: []string{"web", "db", "worker"},
			args:     []string{"web", "db"},
			wantOut: "[db]  | database ready\n" +
				"[web] | \n" +
				"[web] | final fragment\n" +
				"[web] | ready\n",
			wantErr:   []string{"[db]  | database stderr\n", "[web] | workload stderr\n"},
			wantCalls: []string{"logs read db-id", "logs read web-id"},
		},
		{
			name:     "explicit missing services prevent all output",
			services: []string{"web", "missing", "other"}, args: []string{"missing", "web", "other"},
			wantFail: true, wantErr: []string{`missing service containers: ["missing" "other"]`},
		},
		{
			name: "all default services missing", services: []string{"missing"},
			wantFail: true, wantErr: []string{`Skipping service "missing": container is missing`, "no configured service containers exist"},
		},
		{
			name: "container outside the pod prevents logging", services: []string{"web", "outside"},
			wantFail: true, wantErr: []string{`service "outside"`, "is not a member of project pod"},
		},
		{
			name: "unknown selection prevents logging", services: []string{"web"}, args: []string{"web", "unknown"},
			wantFail: true, wantErr: []string{`unknown services: ["unknown"]`},
		},
		{
			name: "short follow flag", services: []string{"web", "db"}, args: []string{"db", "-f"},
			wantOut: "[db] | database ready\n", wantErr: []string{"[db] | database stderr\n"}, wantCalls: []string{"logs follow db-id"},
		},
		{
			name: "long follow flag and failure after streaming", services: []string{"db"}, args: []string{"--follow", "db"},
			exitCode: "125", wantFail: true, wantOut: "[db] | database ready\n",
			wantErr: []string{"[db] | database stderr\n", `logs for service "db"`, "exit status 125"}, wantCalls: []string{"logs follow db-id"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := setupLogsProject(t, tt.services, logsPodman)
			t.Setenv("APC_LOGS_EXIT", tt.exitCode)

			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(append([]string{"logs", "--config", filepath.Join(dir, "project.toml")}, tt.args...))
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(t.Context())
			if (err != nil) != tt.wantFail {
				t.Errorf("error = %v, want failure = %v", err, tt.wantFail)
			}
			gotOut := stdout.String()
			if len(tt.wantCalls) > 1 {
				lines := strings.SplitAfter(gotOut, "\n")
				slices.Sort(lines)
				gotOut = strings.Join(lines, "")
			}
			if gotOut != tt.wantOut {
				t.Errorf("stdout = %q, want %q", gotOut, tt.wantOut)
			}
			for _, diagnostic := range tt.wantErr {
				if !strings.Contains(stderr.String(), diagnostic) {
					t.Errorf("stderr = %q, want %q", &stderr, diagnostic)
				}
			}
			if len(tt.wantErr) == 0 && stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", &stderr)
			}
			if strings.ContainsRune(stderr.String(), '\x1b') {
				t.Errorf("stderr contains color when redirected: %q", &stderr)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil {
				t.Fatal(err)
			}
			var logCalls []string
			for line := range strings.SplitSeq(string(calls), "\n") {
				if strings.HasPrefix(line, "logs ") {
					logCalls = append(logCalls, line)
				}
			}
			slices.Sort(logCalls)
			if !slices.Equal(logCalls, tt.wantCalls) {
				t.Errorf("Podman log calls = %q, want %q", logCalls, tt.wantCalls)
			}
		})
	}
}

func TestLogsFollowInterruptBeforeStreaming(t *testing.T) {
	for _, test := range []struct {
		name        string
		beforeLoad  bool
		wantFailure bool
	}{
		{name: "configuration load", beforeLoad: true},
		{name: "container inspection"},
		{name: "container inspection after another inspection fails", wantFailure: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := setupLogsProject(t, []string{"outside", "web"}, `if [ "$1:$2:$4" = container:inspect:log-fixture-web ]; then
    kill -INT "$PPID"
    exec /bin/sleep 30
fi
`)
			deadline, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx, stopSignals := podman.CommandContext(deadline)
			defer stopSignals()
			if test.beforeLoad {
				process, err := os.FindProcess(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				if err := process.Signal(os.Interrupt); err != nil {
					t.Fatal(err)
				}
				<-ctx.Done()
			}

			args := []string{"logs", "--follow", "--config", filepath.Join(dir, "project.toml")}
			if test.wantFailure {
				args = append(args, "outside")
			}
			args = append(args, "web")
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(args)
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(ctx)
			if !podman.Interrupted(ctx) || stdout.Len() != 0 {
				t.Fatalf("interrupted = %t, stdout = %q, error = %v", podman.Interrupted(ctx), &stdout, err)
			}
			if test.wantFailure {
				if err == nil || !strings.Contains(stderr.String(), "is not a member") {
					t.Fatalf("error = %v, stderr = %q, want membership failure", err, &stderr)
				}
			} else if err != nil || stderr.Len() != 0 {
				t.Fatalf("Ctrl+C = %v, stderr = %q, want quiet success", err, &stderr)
			}
		})
	}
}

func TestLogsFollowCancellation(t *testing.T) {
	const followPodman = `if [ "$1:$2:$3:$4" = container:logs:--follow:-- ]; then
    printf 'streaming %s\n' "$5"
    exec /bin/sleep 30
fi
`
	for _, test := range []struct {
		name                      string
		interrupted, outputFailed bool
	}{
		{name: "caller cancellation"},
		{name: "Ctrl+C", interrupted: true},
		{name: "Ctrl+C with output failure", interrupted: true, outputFailed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := setupLogsProject(t, []string{"web", "db"}, followPodman)
			deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(deadline)
			defer cancel()
			if test.interrupted {
				var stopSignals context.CancelFunc
				ctx, stopSignals = podman.CommandContext(ctx)
				defer stopSignals()
			}

			var stderr bytes.Buffer
			var lines []string
			out := logWriterFunc(func(data []byte) (int, error) {
				lines = append(lines, string(data))
				if len(lines) == 2 {
					if !test.interrupted {
						cancel()
					} else {
						process, err := os.FindProcess(os.Getpid())
						if err != nil {
							return 0, err
						}
						if err := process.Signal(os.Interrupt); err != nil {
							return 0, err
						}
						if test.outputFailed {
							<-ctx.Done()
							return 0, ctx.Err()
						}
					}
				}
				return len(data), nil
			})
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs([]string{"logs", "--follow", "--config", filepath.Join(dir, "project.toml")})
			cmd.SetOut(out)
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(ctx)
			switch {
			case test.outputFailed:
				if !errors.Is(err, context.Canceled) || !strings.Contains(stderr.String(), "write log output") {
					t.Fatalf("Ctrl+C with output failure = %v, stderr = %q", err, &stderr)
				}
			case test.interrupted:
				if err != nil || stderr.Len() != 0 {
					t.Fatalf("Ctrl+C = %v, stderr = %q, want quiet success", err, &stderr)
				}
			default:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want caller cancellation", err)
				}
				for _, name := range []string{"db", "web"} {
					if !strings.Contains(stderr.String(), fmt.Sprintf("logs for service %q:", name)) {
						t.Errorf("stderr = %q, want diagnostic for %q", &stderr, name)
					}
				}
			}
			slices.Sort(lines)
			if want := []string{"[db]  | streaming db-id\n", "[web] | streaming web-id\n"}; !slices.Equal(lines, want) {
				t.Errorf("output = %q, want %q", lines, want)
			}
		})
	}
}

func TestLogsFollowOutputFailure(t *testing.T) {
	dir := setupLogsProject(t, []string{"web"}, `if [ "$1:$2" = container:logs ]; then
    printf 'ready\n'
    exec /bin/sleep 30
fi
`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"logs", "-f", "--config", filepath.Join(dir, "project.toml")})
	cmd.SetOut(logWriterFunc(func([]byte) (int, error) { return 0, io.ErrClosedPipe }))
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	if err := cmd.ExecuteContext(ctx); !errors.Is(err, io.ErrClosedPipe) || ctx.Err() != nil {
		t.Fatalf("error = %v, context error = %v, want prompt output failure", err, ctx.Err())
	}
	if !strings.Contains(stderr.String(), `logs for service "web": write log output`) {
		t.Errorf("stderr = %q, want output diagnostic for web", &stderr)
	}
}

func TestLogsFollowFailureStopsOtherStreams(t *testing.T) {
	dir := setupLogsProject(t, []string{"web", "db"}, `if [ "$1:$2:$3:$4" = container:logs:--follow:-- ]; then
    if [ "$5" = db-id ]; then
        printf 'ready\n'
        exec /bin/sleep 30
    fi
    while [ ! -f "$APC_FIXTURE/streaming" ]; do
        /bin/sleep 0.02
    done
    printf 'lost backend\n' >&2
    exit 125
fi
`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"logs", "-f", "--config", filepath.Join(dir, "project.toml")})
	cmd.SetOut(logWriterFunc(func(data []byte) (int, error) {
		if err := os.WriteFile(filepath.Join(dir, "streaming"), nil, 0o600); err != nil {
			return 0, err
		}
		return len(data), nil
	}))
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	if err := cmd.ExecuteContext(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("error = %v, context error = %v, want prompt backend failure", err, ctx.Err())
	}
	if !strings.Contains(stderr.String(), "[web] | lost backend\n") ||
		!strings.Contains(stderr.String(), `logs for service "web"`) ||
		strings.Contains(stderr.String(), `logs for service "db"`) {
		t.Errorf("stderr = %q, want failure diagnostic only for web", &stderr)
	}
}

type logWriterFunc func([]byte) (int, error)

func (write logWriterFunc) Write(data []byte) (int, error) {
	return write(data)
}

func setupLogsProject(t *testing.T, services []string, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	const podName = "log-fixture"
	config := "version = 1\n[pod]\nname = '" + podName + "'\n"
	var members []string
	for _, name := range services {
		config += "[services." + name + "]\nimage = 'example/web'\n"
		if name == "missing" || name == "other" {
			continue
		}
		podID := "pod-id"
		if name == "outside" {
			podID = "another-pod"
		}
		members = append(members, fmt.Sprintf(`{"Id":"%s-id"}`, name))
		write(podName+"-"+name+".json", fmt.Sprintf(
			`{"Id":"%[1]s-id","Name":"%[2]s-%[1]s","Pod":"%[3]s"}`, name, podName, podID), 0o600)
	}
	write("project.toml", config, 0o600)
	write(podName+".json", fmt.Sprintf(`{"Id":"pod-id","Name":"%s","Labels":{"managed_by":"apc"},"Containers":[%s]}`,
		podName, strings.Join(members, ",")), 0o600)
	write("calls", "", 0o600)
	write("podman", strings.Replace(inspectServicesPodman, "#!/bin/sh\n", "#!/bin/sh\n"+script, 1), 0o700)
	t.Setenv("APC_FIXTURE", dir)
	t.Setenv("PATH", dir)
	return dir
}
