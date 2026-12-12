package cli_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/cli"
	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestNamedRestartAndRemove(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	dbID := strings.Repeat("a", 64)
	webID := strings.Repeat("b", 64)
	const pod = "pod inspect stop-fixture\n"
	const db = "container inspect stop-fixture-db\n"
	const web = "container inspect stop-fixture-web\n"
	const worker = "container inspect stop-fixture-worker\ncontainer exists stop-fixture-worker\n"
	const absentPod = pod + "pod exists stop-fixture\n"
	restartDB := "restart id=^" + dbID + "$\n"
	restartWeb := "restart id=^" + webID + "$\n"
	startWeb := "start id=^" + webID + "$\n"
	removeDB := "rm id=^" + dbID + "$ --force\n"
	removeWeb := "rm id=^" + webID + "$ --force\n"

	for _, test := range []struct {
		name, command, variant string
		args                   []string
		output, calls, wantErr string
	}{
		{
			name: "restart running and stopped", command: "restart", args: []string{"db", "web", "db"},
			output: "Service \"db\": restarted\nService \"web\": restarted\n",
			calls:  pod + db + web + restartDB + startWeb,
		},
		{
			name: "restart missing blocks the entire selection", command: "restart", args: []string{"db", "worker"},
			output: "Service \"db\": skipped\nService \"worker\": missing container\n",
			calls:  pod + db + worker, wantErr: "container is missing",
		},
		{
			name: "restart paused blocks preflight", command: "restart", args: []string{"db", "web"}, variant: "paused",
			output: "Service \"db\": skipped\nService \"web\": failed preflight\n",
			calls:  pod + db + web, wantErr: "container is paused",
		},
		{
			name: "restart fails if project pod is absent", command: "restart", variant: "missing-pod", args: []string{"db"},
			output: "Service \"db\": missing pod\n", calls: absentPod, wantErr: "apc start",
		},
		{
			name: "restart preserves completed work on disappearance", command: "restart", variant: "vanished", args: []string{"db", "web"},
			output: "Service \"db\": restarted\nService \"web\": failed to restart\n",
			calls:  pod + db + web + restartDB + restartWeb, wantErr: "container may have disappeared",
		},
		{
			name: "remove running stopped and missing", command: "remove", args: []string{"db", "worker", "web", "db"},
			output: "Service \"db\": removed\nService \"worker\": missing container\nService \"web\": removed\n",
			calls:  pod + db + worker + web + removeDB + removeWeb,
		},
		{
			name: "remove missing pod and absent container", command: "remove", variant: "missing-pod", args: []string{"worker"},
			output: "Service \"worker\": missing pod\n", calls: absentPod + worker,
		},
		{
			name: "remove name conflict when pod is absent", command: "remove", variant: "missing-pod", args: []string{"db"},
			output: "Service \"db\": failed preflight\n", calls: absentPod + db, wantErr: "ownership conflict",
		},
		{
			name: "remove rejects an ownership conflict before mutating", command: "remove", variant: "foreign", args: []string{"db", "web", "worker"},
			output: "Service \"db\": skipped\nService \"web\": failed preflight\nService \"worker\": missing container\n",
			calls:  pod + db + web + worker, wantErr: "ownership conflict",
		},
		{
			name: "remove rejects a container outside the pod", command: "remove", variant: "outside", args: []string{"db", "web"},
			output: "Service \"db\": skipped\nService \"web\": failed preflight\n",
			calls:  pod + db + web, wantErr: "membership",
		},
		{
			name: "remove reports disappearance after preflight", command: "remove", variant: "vanished", args: []string{"db", "web"},
			output: "Service \"db\": removed\nService \"web\": failed to remove\n",
			calls:  pod + db + web + removeDB + removeWeb, wantErr: "container may have disappeared",
		},
		{
			name: "remove continues after a backend failure", command: "remove", variant: "backend-error", args: []string{"web", "db"},
			output: "Service \"web\": failed to remove\nService \"db\": removed\n",
			calls:  pod + web + db + removeWeb + removeDB, wantErr: "backend failed (exit status 125)",
		},
		{
			name: "remove validates all names before Podman", command: "remove", args: []string{"db", "bad", "other"},
			wantErr: `unknown services: ["bad" "other"]`,
		},
		{
			name: "restart requires names", command: "restart", wantErr: "requires at least 1 arg",
		},
		{
			name: "remove requires names", command: "remove", wantErr: "requires at least 1 arg",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := setupLifecycleProject(t, dbID, webID, test.variant)
			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(append([]string{test.command, "--config", filepath.Join(dir, "project.toml")}, test.args...))
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(t.Context())
			if test.wantErr == "" {
				if err != nil || stderr.Len() != 0 {
					t.Errorf("%s = %v, stderr = %q", test.command, err, &stderr)
				}
			} else if err == nil || !strings.Contains(stderr.String(), test.wantErr) {
				t.Errorf("%s = %v, stderr = %q, want %q", test.command, err, &stderr, test.wantErr)
			}
			if got := stdout.String(); got != test.output {
				t.Errorf("stdout = %q, want %q", got, test.output)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || string(calls) != test.calls {
				t.Errorf("Podman calls = %q, %v, want %q", calls, err, test.calls)
			}
		})
	}
}

func TestNamedRemoveWaitsBeforePreflight(t *testing.T) {
	dir := setupLifecycleProject(t, strings.Repeat("a", 64), strings.Repeat("b", 64), "")
	err := projectstate.WithLifecycle(t.Context(), dir, func(projectstate.Lifecycle) error {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		cmd := cli.NewRootCommand("dev")
		cmd.SetArgs([]string{"remove", "--config", filepath.Join(dir, "project.toml"), "db"})
		var output bytes.Buffer
		cmd.SetOut(&output)
		cmd.SetErr(&output)
		if err := cmd.ExecuteContext(ctx); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "acquire lifecycle lock") {
			t.Errorf("remove while holding the lifecycle lock = %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || len(data) != 0 {
		t.Fatalf("Podman called while the lifecycle lock was held: %q, %v", data, err)
	}
}
