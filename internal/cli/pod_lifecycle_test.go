package cli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/cli"
	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestWholePodMissing(t *testing.T) {
	dir := setupClientProject(t, "missing pod")
	run := func(command string) (string, error) {
		return runWholePod(t, t.Context(), dir, command)
	}
	if output, err := run("restart"); err == nil || !strings.Contains(output, "apc start") {
		t.Errorf("restart missing pod = %v, output = %q", err, output)
	}
	if output, err := run("remove"); err != nil {
		t.Errorf("remove missing pod = %v, output = %q", err, output)
	}
}

func TestRemovePrintsPodNameWithReferencedValue(t *testing.T) {
	dir := setupClientProject(t, "success")
	podName := os.Getenv("APC_CLIENT_POD_NAME")
	writeLifecycleFixture(t, dir, "project.toml", fmt.Sprintf(`version = 1
[pod]
name = '%s'
[services.web]
image = 'example/{{env.web.APP}}'
environment = ['APP=client']
`, podName))
	createPodMember(t, dir, "infra", os.Getenv("APC_CLIENT_INFRA"), "running")

	var output bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"remove", "--config", filepath.Join(dir, "project.toml")})
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	ctx := projectstate.WithLifecycleHome(t.Context(), os.Getenv("APC_TEST_LIFECYCLE_HOME"))
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("remove: %v, output = %q", err, output.String())
	}
	if want := fmt.Sprintf("Pod %q: removed\n", podName); output.String() != want {
		t.Errorf("output = %q, want %q", output.String(), want)
	}
}

func runWholePod(t *testing.T, ctx context.Context, dir, command string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{command, "--config", filepath.Join(dir, "project.toml")})
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.ExecuteContext(projectstate.WithLifecycleHome(ctx, os.Getenv("APC_TEST_LIFECYCLE_HOME")))
	return strings.ReplaceAll(output.String(), os.Getenv("APC_CLIENT_POD_NAME"), "log-fixture"), err
}

func writeLifecycleFixture(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWholePodPreflightAndMutation(t *testing.T) {
	for _, tt := range []struct {
		command, scenario, state, client, wantOutput, wantCall string
		exact, fail                                            bool
	}{
		{command: "restart", scenario: "success", state: "exited", exact: true, wantOutput: "restarted", wantCall: "pod-restart"},
		{command: "remove", scenario: "success", state: "running", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "remove", scenario: "success", state: "running", client: "exited", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "restart", scenario: "inactive-client", state: "exited", client: "created", fail: true, wantOutput: `inactive Client "log-fixture-tool"`},
		{command: "restart", scenario: "running-client", state: "running", client: "running", fail: true, wantOutput: "is running"},
		{command: "remove", scenario: "running-client", state: "running", client: "running", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "remove", scenario: "paused-client", state: "running", client: "paused", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "remove", scenario: "late-client", state: "running", client: "exited", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "remove", scenario: "late-launch-record", state: "running", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "remove", scenario: "unowned", state: "running", fail: true, wantOutput: "managed_by=apc label"},
		{command: "restart", scenario: "unknown-member", state: "exited", exact: true, wantOutput: "restarted", wantCall: "pod-restart"},
		{command: "remove", scenario: "unknown-member", state: "running", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "remove", scenario: "missing-infra", state: "running", exact: true, wantOutput: "removed", wantCall: "pod-rm"},
		{command: "remove", scenario: "replaced-final", state: "running", exact: true, fail: true, wantOutput: "changed during preflight"},
		{command: "restart", scenario: "partial-restart", state: "exited", exact: true, fail: true, wantOutput: "changed state from exited to running", wantCall: "pod-restart"},
		{command: "remove", scenario: "partial-remove", state: "running", exact: true, fail: true, wantOutput: "is now absent", wantCall: "pod-rm"},
	} {
		t.Run(tt.command+"/"+tt.scenario+"/"+tt.client, func(t *testing.T) {
			dir := setupClientProject(t, tt.scenario)
			podID := os.Getenv("APC_CLIENT_POD")
			createPodMember(t, dir, "infra", os.Getenv("APC_CLIENT_INFRA"), tt.state)
			createPodMember(t, dir, "service", strings.Repeat("e", 64), tt.state)
			if tt.client != "" {
				createPodMember(t, dir, "container", os.Getenv("APC_CLIENT_ID"), tt.client)
				writeLifecycleFixture(t, dir, "container/name", os.Getenv("APC_CLIENT_POD_NAME")+"-tool")
				writeLifecycleFixture(t, dir, "container/pod", podID)
				writeLifecycleFixture(t, dir, "container/token", strings.Repeat("1", 32))
			}
			writeLifecycleFixture(t, dir, "named-volume", "preserve this data")
			output, err := runWholePod(t, t.Context(), dir, tt.command)
			if (err != nil) != tt.fail || !strings.Contains(output, tt.wantOutput) {
				t.Fatalf("%s = %v, output = %q", tt.command, err, output)
			}
			if tt.fail && tt.wantCall != "" && !strings.Contains(output, "backend failed (exit status 125)") {
				t.Errorf("missing backend error in %q", output)
			}
			if tt.scenario == "partial-remove" && !strings.Contains(output, "changed state from running to stopped") {
				t.Errorf("missing verified pod state change in %q", output)
			}
			calls := readClientFixture(t, dir, "calls")
			if strings.Contains(calls, "exact-pod\n") != tt.exact {
				t.Errorf("full-ID preflight calls = %q", calls)
			}
			for _, mutation := range []string{"pod-restart", "pod-rm"} {
				want := 0
				if mutation == tt.wantCall {
					want = 1
				}
				if got := strings.Count(calls, mutation+"\n"); got != want {
					t.Errorf("%s calls = %d, want %d", mutation, got, want)
				}
			}
			if tt.wantCall == "pod-restart" && !tt.fail && readClientFixture(t, dir, "service/state") != "running" {
				t.Error("restart left a stopped Service")
			}
			if tt.wantCall == "pod-rm" && !tt.fail {
				for _, member := range []string{"infra", "service", "container"} {
					if _, err := os.Stat(filepath.Join(dir, member)); !os.IsNotExist(err) {
						t.Errorf("%s remains after remove: %v", member, err)
					}
				}
			}
			if got := readClientFixture(t, dir, "named-volume"); got != "preserve this data" {
				t.Errorf("named volume contents = %q", got)
			}
		})
	}
}

func createPodMember(t *testing.T, dir, member, id, state string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(dir, member), 0o700); err != nil {
		t.Fatal(err)
	}
	writeLifecycleFixture(t, dir, member+"/id", id)
	writeLifecycleFixture(t, dir, member+"/state", state)
}

func copyLifecycleProject(t *testing.T, dir string) string {
	t.Helper()
	copyDir := t.TempDir()
	writeLifecycleFixture(t, copyDir, "project.toml", readClientFixture(t, dir, "project.toml"))
	return copyDir
}

func TestWholePodWaitsForClientLaunchAcrossCopies(t *testing.T) {
	dir := setupClientProject(t, "delayed create")
	copyDir := copyLifecycleProject(t, dir)
	clientCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	defer func() {
		cancel()
		<-done
	}()
	finished := make(chan int, 1)
	go func() {
		defer close(done)
		code, _, _ := runFixtureClient(t, clientCtx, dir)
		finished <- code
	}()
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		select {
		case code := <-finished:
			t.Fatalf("Client exited before entering create: %d", code)
		case <-deadline:
			t.Fatal("Client did not enter create")
		case <-time.After(5 * time.Millisecond):
		}
	}
	for _, command := range []string{"restart", "remove"} {
		ctx, cancelWait := context.WithTimeout(t.Context(), 100*time.Millisecond)
		output, err := runWholePod(t, ctx, copyDir, command)
		cancelWait()
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(output, "acquire lifecycle lock") {
			t.Errorf("%s under held lock = %v, output = %q", command, err, output)
		}
	}
	cancel()
	if code := <-finished; code != 1 {
		t.Fatalf("canceled Client exit = %d", code)
	}
	output, err := runWholePod(t, t.Context(), copyDir, "restart")
	if err == nil || !strings.Contains(output, `Client launch "log-fixture-tool"`) || !strings.Contains(output, "remains unresolved") {
		t.Errorf("restart with pending launch = %v, output = %q", err, output)
	}
	before := clientLaunchRecords(t)
	if output, err := runWholePod(t, t.Context(), copyDir, "remove"); err != nil || !strings.Contains(output, "removed") {
		t.Errorf("remove with pending launch = %v, output = %q", err, output)
	}
	if before == "" || clientLaunchRecords(t) != before {
		t.Error("remove changed pending launch records")
	}
	if calls := readClientFixture(t, dir, "calls"); calls != "image\ncreate\nexact-pod\npod-rm\n" {
		t.Errorf("Podman calls = %q", calls)
	}
}

func TestWholePodRestartChecksPendingLaunchesForSelectedStore(t *testing.T) {
	dir := setupClientProject(t, "success")
	createPodMember(t, dir, "infra", os.Getenv("APC_CLIENT_INFRA"), "exited")
	createPodMember(t, dir, "service", strings.Repeat("e", 64), "exited")
	token := strings.Repeat("1", 32)
	podID := os.Getenv("APC_CLIENT_POD")
	backend := fmt.Sprintf("%x", sha256.Sum256([]byte(`local "fixture" "/graph" "/run" true`)))
	launchFile := os.Getenv("APC_CLIENT_LAUNCH_FILE")
	podName := os.Getenv("APC_CLIENT_POD_NAME")
	record := fmt.Sprintf(`{%q:{"backend":%q,"pod_id":%q,"name":%q,"client":"tool"}}`, token, backend, podID, podName+"-tool")
	if err := os.MkdirAll(filepath.Dir(launchFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeLifecycleFixture(t, filepath.Dir(launchFile), filepath.Base(launchFile), record)
	output, err := runWholePod(t, t.Context(), dir, "restart")
	if err == nil || !strings.Contains(output, "remains unresolved") {
		t.Fatalf("restart with pending launch = %v, output = %q", err, output)
	}
	otherStore := strings.Replace(record, backend, strings.Repeat("f", 64), 1)
	writeLifecycleFixture(t, filepath.Dir(launchFile), filepath.Base(launchFile), otherStore)
	output, err = runWholePod(t, t.Context(), dir, "restart")
	if err != nil || !strings.Contains(output, "restarted") || clientLaunchRecords(t) != otherStore {
		t.Fatalf("restart with another store's pending launch = %v, output = %q", err, output)
	}
}
