package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

const inspectPodName = "apc-inspect-fixture"

const inspectPodmanScript = `#!/bin/sh
printf '%s\n' "$2" >> "$APC_FIXTURE/calls"
if [ "$#" != 4 ] || [ "$1" != pod ] || [ "$3" != -- ] || [ "$4" != ` + inspectPodName + ` ]; then
    printf 'unexpected Podman arguments: %s\n' "$*" >&2
    exit 125
fi
case "$2:$APC_BACKEND" in
    inspect:) /bin/cat "$APC_FIXTURE/pod.json"; printf 'fixture warning\n' >&2 ;;
    inspect:missing) exit 125 ;;
    exists:missing) exit 1 ;;
    inspect:present) printf 'fixture inspection failed\n' >&2; exit 125 ;;
    exists:present) exit 0 ;;
    inspect:unavailable) printf 'fixture backend unavailable\n' >&2; exit 125 ;;
    exists:unavailable) printf 'fixture existence check failed\n' >&2; exit 125 ;;
    *) exit 125 ;;
esac
`

func TestInspectPod(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	const projectID = "0123456789abcdef0123456789abcdef"
	const config = "version = 1\n[pod]\nname = '" + inspectPodName + "'\n[services.web]\nimage = 'example/web'\n"
	const state = `{"version":1,"project_id":"` + projectID + `"}`
	const inspectCall = "inspect\n"
	const inspectAndExistsCalls = "inspect\nexists\n"
	capture, err := os.ReadFile("../../docs/experiments/fixtures/podman-inspect-linux-arm64-4.3.1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Pods []json.RawMessage
	}
	if err := json.Unmarshal(capture, &fixture); err != nil {
		t.Fatalf("load pod inspection capture: %v", err)
	}
	if len(fixture.Pods) == 0 {
		t.Fatal("pod inspection capture contains no pods")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, fixture.Pods[0]); err != nil {
		t.Fatal(err)
	}
	object := compact.String()
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, []byte(object), "", "  "); err != nil {
		t.Fatal(err)
	}
	wantJSON := formatted.String() + "\n"

	for _, tt := range []struct {
		name      string
		config    string
		state     string
		output    string
		backend   string
		extraArgs []string
		wantJSON  string
		wantError string
		wantCalls string
	}{
		{name: "verified Podman capture", config: config, state: state, output: object, wantJSON: wantJSON, wantCalls: inspectCall},
		{name: "single result array", config: config, state: state, output: "[" + object + "]", wantJSON: wantJSON, wantCalls: inspectCall},
		{name: "invalid configuration", config: strings.Replace(config, "version = 1", "version = 99", 1), state: state, output: object, wantError: "validate configuration"},
		{name: "invalid flag", config: config, state: state, extraArgs: []string{"--unknown"}, wantError: "unknown flag"},
		{name: "missing pod", config: config, backend: "missing", wantError: `pod "` + inspectPodName + `" is missing`, wantCalls: inspectAndExistsCalls},
		{name: "inspection fails for an existing pod", config: config, state: state, backend: "present", wantError: "fixture inspection failed", wantCalls: inspectAndExistsCalls},
		{name: "backend failure", config: config, state: state, backend: "unavailable", wantError: "fixture backend unavailable", wantCalls: inspectAndExistsCalls},
		{
			name:      "conflicting project ID",
			config:    config,
			state:     state,
			output:    strings.Replace(object, projectID, strings.Repeat("a", 32), 1),
			wantError: "ownership conflict",
			wantCalls: inspectCall,
		},
		{
			name:      "missing APC label",
			config:    config,
			state:     state,
			output:    strings.Replace(object, `,"managed_by":"apc"`, "", 1),
			wantError: "ownership conflict",
			wantCalls: inspectCall,
		},
		{
			name:      "different pod name",
			config:    config,
			state:     state,
			output:    strings.Replace(object, `"Name":"`+inspectPodName+`"`, `"Name":"other"`, 1),
			wantError: "ownership conflict",
			wantCalls: inspectCall,
		},
		{name: "missing state", config: config, output: object, wantError: "project state is missing", wantCalls: inspectCall},
		{name: "corrupt state", config: config, state: "{", output: object, wantError: "state.json", wantCalls: inspectCall},
		{name: "malformed inspection", config: config, state: state, output: object + "{", wantError: "decode pod inspection", wantCalls: inspectCall},
		{name: "multiple results", config: config, state: state, output: "[" + object + "," + object + "]", wantError: "expected one", wantCalls: inspectCall},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			write("project.toml", tt.config, 0o600)
			statePath := filepath.Join(".apc", "state.json")
			if tt.state != "" {
				if err := os.Mkdir(filepath.Join(dir, ".apc"), 0o700); err != nil {
					t.Fatal(err)
				}
				write(statePath, tt.state, 0o600)
			}
			write("pod.json", tt.output, 0o600)
			write("calls", "", 0o600)
			write("podman", inspectPodmanScript, 0o700)
			t.Setenv("PATH", dir)
			t.Setenv("APC_FIXTURE", dir)
			t.Setenv("APC_BACKEND", tt.backend)

			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			args := []string{"inspect", "unknown-service", "--pod", "--config", filepath.Join(dir, "project.toml")}
			cmd.SetArgs(append(args, tt.extraArgs...))
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(t.Context())
			if tt.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
				if stderr.Len() != 0 {
					t.Errorf("stderr = %q, want empty", &stderr)
				}
			} else if err == nil || !strings.Contains(stderr.String(), tt.wantError) {
				t.Errorf("error = %v, stderr = %q, want %q", err, &stderr, tt.wantError)
			}
			if stdout.String() != tt.wantJSON {
				t.Errorf("stdout = %q, want %q", &stdout, tt.wantJSON)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || string(calls) != tt.wantCalls {
				t.Errorf("Podman calls = %q, %v, want %q", calls, err, tt.wantCalls)
			}
			if tt.state == "" {
				if _, err := os.Stat(filepath.Join(dir, ".apc")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("expected no state directory, got %v", err)
				}
			} else {
				entries, err := os.ReadDir(filepath.Join(dir, ".apc"))
				if err != nil || len(entries) != 1 || entries[0].Name() != "state.json" {
					t.Errorf("unexpected state directory contents: %v, %v", entries, err)
				}
				snapshot, err := os.ReadFile(filepath.Join(dir, statePath))
				if err != nil || string(snapshot) != tt.state {
					t.Errorf("state changed: %q, %v", snapshot, err)
				}
			}
		})
	}
}
