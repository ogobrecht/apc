package cli_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestStopProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	dbID := strings.Repeat("a", 64)
	webID := strings.Repeat("b", 64)
	const podCall = "pod inspect stop-fixture\n"
	const dbCall = "container inspect stop-fixture-db\n"
	const webCall = "container inspect stop-fixture-web\n"
	const workerCalls = "container inspect stop-fixture-worker\ncontainer exists stop-fixture-worker\n"
	const dbStopped = "Service \"db\": stopped\n"
	const webStopped = "Service \"web\": stopped\n"
	const dbSkipped = "Service \"db\": skipped\n"
	const webFailed = "Service \"web\": failed preflight\n"
	stopDB := "stop id=^" + dbID + "$\n"
	stopWeb := "stop id=^" + webID + "$\n"

	for _, test := range []struct {
		name, variant string
		args          []string
		output, calls string
		diagnostic    string
	}{
		{
			name:   "all configured services",
			output: dbStopped + "Service \"web\": already stopped\n" + "Service \"worker\": missing container\n",
			calls:  podCall + dbCall + webCall + workerCalls + stopDB,
		},
		{
			name: "named selection is deduplicated", variant: "running",
			args: []string{"web", "web"}, output: webStopped, calls: podCall + webCall + stopWeb,
		},
		{
			name: "explicit missing container", args: []string{"worker"},
			output: "Service \"worker\": missing container\n", calls: podCall + workerCalls,
		},
		{
			name: "active service follows no-op results", args: []string{"worker", "web", "db"},
			output: "Service \"worker\": missing container\nService \"web\": already stopped\n" + dbStopped,
			calls:  podCall + workerCalls + webCall + dbCall + stopDB,
		},
		{
			name: "unknown names before any Podman call", args: []string{"db", "bad", "other"},
			diagnostic: `unknown services: ["bad" "other"]`,
		},
		{
			name: "missing pod succeeds without project identity", variant: "missing-pod", args: []string{"db", "web"},
			output: "Service \"db\": missing pod\nService \"web\": missing pod\n", calls: podCall + "pod exists stop-fixture\n",
		},
		{
			name: "existing pod requires project identity", variant: "missing-identity", args: []string{"db"},
			output: dbSkipped, calls: podCall, diagnostic: "project state is missing",
		},
		{
			name: "foreign pod", variant: "foreign-pod", args: []string{"db"},
			output: dbSkipped, calls: podCall, diagnostic: "ownership conflict",
		},
		{
			name: "last selected service has wrong ownership", variant: "foreign", args: []string{"db", "web"},
			output: dbSkipped + webFailed, calls: podCall + dbCall + webCall, diagnostic: "ownership conflict",
		},
		{
			name: "preflight continues after an ownership conflict", variant: "foreign", args: []string{"web", "worker", "db"},
			output: webFailed + "Service \"worker\": missing container\n" + dbSkipped,
			calls:  podCall + webCall + workerCalls + dbCall, diagnostic: "ownership conflict",
		},
		{
			name: "last selected service is outside pod", variant: "outside", args: []string{"db", "web"},
			output: dbSkipped + webFailed, calls: podCall + dbCall + webCall, diagnostic: "membership",
		},
		{
			name: "last selected service has unknown state", variant: "bad-state", args: []string{"db", "web"},
			output: dbSkipped + webFailed, calls: podCall + dbCall + webCall, diagnostic: "could not verify",
		},
		{
			name: "paused service blocks preflight", variant: "paused", args: []string{"db", "web"},
			output: dbSkipped + webFailed, calls: podCall + dbCall + webCall, diagnostic: "container is paused",
		},
		{
			name: "vanished selection preserves completed work", variant: "vanished", args: []string{"db", "web"},
			output: dbStopped + "Service \"web\": failed to stop\n", calls: podCall + dbCall + webCall + stopDB + stopWeb,
			diagnostic: "the container may have disappeared",
		},
		{
			name: "backend failure reported per service", variant: "backend-error", args: []string{"web", "db"},
			output: "Service \"web\": failed to stop\n" + dbStopped, calls: podCall + webCall + dbCall + stopWeb + stopDB,
			diagnostic: `service "web": podman stop container: backend failed (exit status 125)`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := setupLifecycleProject(t, dbID, webID, test.variant)
			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(append([]string{"stop", "--config", filepath.Join(dir, "project.toml")}, test.args...))
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(t.Context())
			if test.diagnostic == "" {
				if err != nil || stderr.Len() != 0 {
					t.Errorf("stop = %v, stderr = %q", err, &stderr)
				}
			} else if err == nil || !strings.Contains(stderr.String(), test.diagnostic) {
				t.Errorf("stop = %v, stderr = %q, want %q", err, &stderr, test.diagnostic)
			}
			if got := stdout.String(); got != test.output {
				t.Errorf("stdout = %q, want %q", got, test.output)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || string(calls) != test.calls {
				t.Errorf("Podman calls = %q, %v, want %q", calls, err, test.calls)
			}
			if test.variant == "missing-pod" || test.variant == "missing-identity" {
				if _, err := os.Stat(filepath.Join(dir, ".apc", "state.json")); !os.IsNotExist(err) {
					t.Errorf("stop published project identity or state check failed: %v", err)
				}
			}
		})
	}
}

func setupLifecycleProject(t *testing.T, dbID, webID, variant string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	const projectID = "0123456789abcdef0123456789abcdef"
	podID := strings.Repeat("c", 64)
	write("project.toml", `version = 1
[pod]
name = 'stop-fixture'
[services.db]
image = 'fixture/db'
[services.web]
image = 'fixture/web'
[services.worker]
image = 'fixture/worker'
`, 0o600)
	if variant != "missing-identity" && variant != "missing-pod" {
		if err := os.Mkdir(filepath.Join(dir, ".apc"), 0o700); err != nil {
			t.Fatal(err)
		}
		write(".apc/state.json", `{"version":1,"project_id":"`+projectID+`"}`, 0o600)
	}
	if variant != "missing-pod" {
		owner := projectID
		if variant == "foreign-pod" {
			owner = "foreign-project"
		}
		write("stop-fixture.json", fmt.Sprintf(
			`{"Id":%q,"Name":"stop-fixture","Labels":{"managed_by":"apc","apc.project_id":%q},"Containers":[{"Id":%q},{"Id":%q}]}`,
			podID, owner, dbID, webID), 0o600)
	}
	container := func(name, id, pod, role, status string) {
		write("stop-fixture-"+name+".json", fmt.Sprintf(
			`{"Id":%q,"Name":"stop-fixture-%s","Pod":%q,"Config":{"Labels":{"managed_by":"apc","apc.project_id":%q,"apc.role":%q,"apc.name":%q}},"State":{"Status":%q}}`,
			id, name, pod, projectID, role, name, status), 0o600)
	}
	container("db", dbID, podID, "service", "running")
	role, webPod, webState := "service", podID, "exited"
	switch variant {
	case "foreign":
		role = "client"
	case "outside":
		webPod = strings.Repeat("d", 64)
	case "bad-state":
		webState = "unknown"
	case "paused":
		webState = "paused"
	case "running", "vanished", "backend-error":
		webState = "running"
	}
	container("web", webID, webPod, role, webState)

	write("calls", "", 0o600)
	write("podman", strings.Replace(inspectServicesPodman, "#!/bin/sh\n", "#!/bin/sh\n"+`
case "$*" in
    "pod exists -- stop-fixture")
        printf 'pod exists stop-fixture\n' >> "$APC_FIXTURE/calls"
        exit 1 ;;
    "info --format json")
        printf '{"host":{"serviceIsRemote":false}}\n'
        exit 0 ;;
    "--remote=false container stop --filter "*|"--remote=false container start --filter "*|"--remote=false container restart --filter "*|"--remote=false container rm --filter "*)
        if [ "$3" = rm ]; then
            [ "$#" = 6 ] && [ "$6" = --force ] || exit 125
            printf '%s %s %s\n' "$3" "$5" "$6" >> "$APC_FIXTURE/calls"
        else
            [ "$#" = 5 ] || exit 125
            printf '%s %s\n' "$3" "$5" >> "$APC_FIXTURE/calls"
        fi
        case "$5" in
            "id=^${DB_ID}\$") printf '%s\n' "$DB_ID" ;;
            "id=^${WEB_ID}\$")
                case "$VARIANT" in
                    vanished) exit 0 ;;
                    backend-error) exit 125 ;;
                    *) printf '%s\n' "$WEB_ID" ;;
                esac ;;
            *) exit 125 ;;
        esac
        exit 0 ;;
esac
`, 1), 0o700)
	t.Setenv("APC_FIXTURE", dir)
	t.Setenv("DB_ID", dbID)
	t.Setenv("WEB_ID", webID)
	t.Setenv("VARIANT", variant)
	t.Setenv("PATH", dir)
	return dir
}
