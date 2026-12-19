package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/cli"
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

func runWholePod(t *testing.T, ctx context.Context, dir, command string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{command, "--config", filepath.Join(dir, "project.toml")})
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.ExecuteContext(ctx)
	return output.String(), err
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
		{command: "remove", scenario: "running-client", state: "running", client: "running", fail: true, wantOutput: "is running"},
		{command: "remove", scenario: "paused-client", state: "running", client: "paused", fail: true, wantOutput: "could not verify an inactive state"},
		{command: "remove", scenario: "late-client", state: "running", client: "exited", exact: true, fail: true, wantOutput: "is running"},
		{command: "remove", scenario: "late-launch-record", state: "running", exact: true, fail: true, wantOutput: "remains unresolved"},
		{command: "remove", scenario: "unowned", state: "running", fail: true, wantOutput: "ownership conflict"},
		{command: "restart", scenario: "unknown-member", state: "exited", fail: true, wantOutput: `unrecognized pod member "log-fixture-legacy"`},
		{command: "remove", scenario: "unknown-member", state: "running", fail: true, wantOutput: `unrecognized pod member "log-fixture-legacy"`},
		{command: "remove", scenario: "missing-infra", state: "running", fail: true, wantOutput: "inspect pod member"},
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
				writeLifecycleFixture(t, dir, "container/name", "log-fixture-tool")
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
	if err := os.Mkdir(filepath.Join(copyDir, ".apc"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"project.toml", ".apc/state.json"} {
		writeLifecycleFixture(t, copyDir, name, readClientFixture(t, dir, name))
	}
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
	for _, command := range []string{"restart", "remove"} {
		output, err := runWholePod(t, t.Context(), copyDir, command)
		if err == nil || !strings.Contains(output, `Client launch "log-fixture-tool"`) || !strings.Contains(output, "remains unresolved") {
			t.Errorf("%s with pending launch = %v, output = %q", command, err, output)
		}
	}
	if calls := readClientFixture(t, dir, "calls"); calls != "image\ncreate\n" {
		t.Errorf("Podman calls = %q", calls)
	}
}

func TestWholePodMigratesLegacyClientLaunch(t *testing.T) {
	dir := setupClientProject(t, "success")
	copyDir := copyLifecycleProject(t, dir)
	owner := os.Getenv("APC_CLIENT_OWNER")
	token := strings.Repeat("1", 32)
	podID := os.Getenv("APC_CLIENT_POD")
	record := fmt.Sprintf(`{%q:{"backend":%q,"pod_id":%q,"name":"log-fixture-tool","client":"tool"}}`, token, strings.Repeat("f", 64), podID)
	snapshot := fmt.Sprintf(`{"version":1,"project_id":%q,"recovery":{"client_launches":%s,"directory_record":{"keep":true}}}`, owner, record)
	writeLifecycleFixture(t, dir, ".apc/state.json", snapshot)

	output, err := runWholePod(t, t.Context(), dir, "restart")
	if err == nil || !strings.Contains(output, "remains unresolved") {
		t.Fatalf("restart with legacy record = %v, output = %q", err, output)
	}
	if got := clientLaunchRecords(t, dir); got != record {
		t.Errorf("migrated launch record = %q, want %q", got, record)
	}
	state := readClientFixture(t, dir, ".apc/state.json")
	var migrated struct {
		Recovery struct {
			DirectoryRecord map[string]bool `json:"directory_record"`
		} `json:"recovery"`
	}
	if err := json.Unmarshal([]byte(state), &migrated); err != nil {
		t.Fatalf("decode migrated snapshot: %v", err)
	}
	if record := migrated.Recovery.DirectoryRecord; len(record) != 1 || !record["keep"] {
		t.Fatalf("directory record changed: %s", state)
	}
	output, err = runWholePod(t, t.Context(), copyDir, "remove")
	if err == nil || !strings.Contains(output, "remains unresolved") {
		t.Errorf("remove from project copy = %v, output = %q", err, output)
	}

	// Simulate a retry after publication succeeded and clearing legacy state failed.
	writeLifecycleFixture(t, dir, ".apc/state.json", snapshot)
	output, err = runWholePod(t, t.Context(), dir, "restart")
	if err == nil || !strings.Contains(output, "remains unresolved") || clientLaunchRecords(t, dir) != record {
		t.Fatalf("restart after interrupted migration = %v, output = %q", err, output)
	}

	conflict := strings.Replace(snapshot, "log-fixture-tool", "other-tool", 1)
	writeLifecycleFixture(t, dir, ".apc/state.json", conflict)
	output, err = runWholePod(t, t.Context(), dir, "remove")
	if err == nil || !strings.Contains(output, "conflicting pending Client launch") {
		t.Errorf("remove with conflicting launch records = %v, output = %q", err, output)
	}
	if got := readClientFixture(t, dir, ".apc/state.json"); got != conflict {
		t.Error("conflicting migration changed the local snapshot")
	}
	if data, err := os.ReadFile(clientLaunchFile(t, owner)); err != nil || string(data) != record {
		t.Errorf("conflicting migration changed the shared record: %q, %v", data, err)
	}
	code, _, stderr := runFixtureClient(t, t.Context(), dir)
	if code != 1 || !strings.Contains(stderr, "conflicting pending Client launch") {
		t.Errorf("Client with conflicting legacy record = %d, stderr = %q", code, stderr)
	}

	duplicate := strings.Replace(snapshot, record, "{"+record[1:len(record)-1]+","+record[1:], 1)
	writeLifecycleFixture(t, dir, ".apc/state.json", duplicate)
	output, err = runWholePod(t, t.Context(), dir, "remove")
	if err == nil || !strings.Contains(output, "invalid legacy pending Client launch records") {
		t.Errorf("remove with duplicate legacy record = %v, output = %q", err, output)
	}
	if got := readClientFixture(t, dir, ".apc/state.json"); got != duplicate {
		t.Error("failed migration changed the malformed local snapshot")
	}
	if calls := readClientFixture(t, dir, "calls"); calls != "" {
		t.Errorf("Podman mutation or image preparation occurred despite pending records: %q", calls)
	}
}
