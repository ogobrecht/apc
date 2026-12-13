package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

const inspectServicesPodman = `#!/bin/sh
if [ "$#" != 4 ] || [ "$3" != -- ]; then
    exit 125
fi
printf '%s %s %s\n' "$1" "$2" "$4" >> "$APC_FIXTURE/calls"
case "$1:$2" in
    pod:inspect|container:inspect)
        if [ -f "$APC_FIXTURE/$4.json" ]; then
            /bin/cat "$APC_FIXTURE/$4.json"
        else
            printf 'fixture inspection failed\n' >&2
            exit 125
        fi ;;
    container:exists)
        case "$4" in
            *-broken) exit 0 ;;
            *-offline) exit 125 ;;
            *) exit 1 ;;
        esac ;;
    *) exit 125 ;;
esac
`

func TestInspectServices(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Podman fixture executable requires a POSIX shell")
	}
	capture, err := os.ReadFile("../../docs/experiments/fixtures/podman-inspect-linux-arm64-4.3.1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Pods       []json.RawMessage
		Containers []json.RawMessage
	}
	if err := json.Unmarshal(capture, &fixture); err != nil {
		t.Fatalf("load service inspection capture: %v", err)
	}
	if len(fixture.Pods) == 0 {
		t.Fatal("service inspection capture contains no pods")
	}
	containers := make(map[string]string)
	for _, raw := range fixture.Containers {
		var entry struct{ Name string }
		if err := json.Unmarshal(raw, &entry); err != nil {
			t.Fatal(err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(entry.Name, inspectPodName+"-")
		containers[name] = strings.Replace(compact.String(), `"apc.name":"service"`, `"apc.name":"`+name+`"`, 1)
	}
	podCall := "pod inspect " + inspectPodName + "\n"
	containerCall := func(op, name string) string {
		return "container " + op + " " + inspectPodName + "-" + name + "\n"
	}
	missingCalls := func(name string) string {
		return containerCall("inspect", name) + containerCall("exists", name)
	}
	wrongPod := strings.ReplaceAll(containers["wrong-pod"], "wrong-pod", "wrongpod")
	notInMemberList := strings.Replace(containers["base"],
		`"Id":"0000000000000000000000000000000000000000000000000000000000000004"`,
		`"Id":"0000000000000000000000000000000000000000000000000000000000000099"`, 1)
	for _, tt := range []struct {
		name      string
		services  []string
		args      []string
		overrides map[string]string
		want      []string
		wantErr   []string
		wantSkip  []string
		wantCalls string
	}{
		{
			name: "single named service", services: []string{"base", "alias"}, args: []string{"base"},
			want: []string{"base"}, wantCalls: podCall + containerCall("inspect", "base"),
		},
		{
			name: "explicit selection accepts an object and single-result array", services: []string{"alias", "base", "broken"}, args: []string{"base", "alias"},
			overrides: map[string]string{"alias": containers["alias"]},
			want:      []string{"base", "alias"}, wantCalls: podCall + containerCall("inspect", "base") + containerCall("inspect", "alias"),
		},
		{
			name: "unknown names before any lookup", services: []string{"base"}, args: []string{"base", "unknown", "other"},
			wantErr: []string{`unknown services: ["unknown" "other"]`},
		},
		{
			name: "all explicit missing names without partial output", services: []string{"base", "db", "web"}, args: []string{"db", "base", "web"},
			wantErr:   []string{`missing service containers: ["db" "web"]`},
			wantCalls: podCall + missingCalls("db") + containerCall("inspect", "base") + missingCalls("web"),
		},
		{
			name: "implicit selection skips missing", services: []string{"base", "db", "alias"},
			want:      []string{"alias", "base"},
			wantSkip:  []string{`Skipping service "db": container is missing`},
			wantCalls: podCall + containerCall("inspect", "alias") + containerCall("inspect", "base") + missingCalls("db"),
		},
		{
			name: "all implicit services missing", services: []string{"db", "web"},
			wantErr:   []string{"no configured service containers exist"},
			wantSkip:  []string{`Skipping service "db": container is missing`, `Skipping service "web": container is missing`},
			wantCalls: podCall + missingCalls("db") + missingCalls("web"),
		},
		{
			name: "malformed output after success", services: []string{"base", "web"}, args: []string{"base", "web"},
			overrides: map[string]string{"web": `[{"Name":`},
			wantErr:   []string{`inspect service "web": decode container inspection`},
			wantCalls: podCall + containerCall("inspect", "base") + containerCall("inspect", "web"),
		},
		{
			name: "multiple objects for one container", services: []string{"base"},
			overrides: map[string]string{"base": "[" + containers["base"] + "," + containers["base"] + "]"},
			wantErr:   []string{"expected one container inspection object, got 2"},
			wantCalls: podCall + containerCall("inspect", "base"),
		},
		{
			name: "inspection fails for an existing container after success", services: []string{"base", "broken"},
			wantErr:   []string{`inspect service "broken":`, "fixture inspection failed"},
			wantCalls: podCall + containerCall("inspect", "base") + missingCalls("broken"),
		},
		{
			name: "backend failure does not count as missing", services: []string{"db", "offline"},
			wantErr:   []string{`inspect service "offline":`, "fixture inspection failed"},
			wantSkip:  []string{`Skipping service "db": container is missing`},
			wantCalls: podCall + missingCalls("db") + missingCalls("offline"),
		},
		{
			name: "same name without matching labels", services: []string{"unlabeled"},
			wantErr:   []string{`service "unlabeled" container "apc-inspect-fixture-unlabeled" has an ownership conflict`},
			wantCalls: podCall + containerCall("inspect", "unlabeled"),
		},
		{
			name: "same name with incorrect service role", services: []string{"base"},
			overrides: map[string]string{"base": strings.Replace(containers["base"], `"apc.role":"service"`, `"apc.role":"client"`, 1)},
			wantErr:   []string{"ownership conflict", "matching APC service labels"},
			wantCalls: podCall + containerCall("inspect", "base"),
		},
		{
			name: "correct labels in the wrong pod", services: []string{"wrongpod"},
			overrides: map[string]string{"wrongpod": "[" + wrongPod + "]"},
			wantErr:   []string{`service "wrongpod"`, "membership in verified pod"},
			wantCalls: podCall + containerCall("inspect", "wrongpod"),
		},
		{
			name: "correct pod ID without matching member ID", services: []string{"base"},
			overrides: map[string]string{"base": notInMemberList},
			wantErr:   []string{`service "base"`, "membership in verified pod"},
			wantCalls: podCall + containerCall("inspect", "base"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			config := "version = 1\n[pod]\nname = '" + inspectPodName + "'\n"
			for _, name := range tt.services {
				config += "[services." + name + "]\nimage = 'example/web'\n"
			}
			write("project.toml", config, 0o600)
			if err := os.Mkdir(filepath.Join(dir, ".apc"), 0o700); err != nil {
				t.Fatal(err)
			}
			write(".apc/state.json", `{"version":1,"project_id":"0123456789abcdef0123456789abcdef"}`, 0o600)
			write(inspectPodName+".json", string(fixture.Pods[0]), 0o600)
			for _, name := range tt.services {
				if output, ok := tt.overrides[name]; ok {
					write(inspectPodName+"-"+name+".json", output, 0o600)
				} else if output := containers[name]; output != "" {
					write(inspectPodName+"-"+name+".json", "["+output+"]", 0o600)
				}
			}
			write("calls", "", 0o600)
			write("podman", inspectServicesPodman, 0o700)
			t.Setenv("PATH", dir)
			t.Setenv("APC_FIXTURE", dir)

			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(append([]string{"inspect", "--config", filepath.Join(dir, "project.toml")}, tt.args...))
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(t.Context())
			if (err != nil) != (len(tt.wantErr) > 0) {
				t.Fatalf("error = %v, want diagnostics %q", err, tt.wantErr)
			}
			for _, diagnostic := range append(tt.wantErr, tt.wantSkip...) {
				if !strings.Contains(stderr.String(), diagnostic) {
					t.Errorf("stderr = %q, want %q", &stderr, diagnostic)
				}
			}
			if len(tt.wantErr)+len(tt.wantSkip) == 0 && stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", &stderr)
			}
			if strings.Count(stderr.String(), "Skipping service ") != len(tt.wantSkip) {
				t.Errorf("stderr = %q, want %d skipped services", &stderr, len(tt.wantSkip))
			}
			var wantJSON bytes.Buffer
			if len(tt.want) != 0 {
				var objects []string
				for _, name := range tt.want {
					objects = append(objects, containers[name])
				}
				if err := json.Indent(&wantJSON, []byte("["+strings.Join(objects, ",")+"]"), "", "  "); err != nil {
					t.Fatal(err)
				}
				wantJSON.WriteByte('\n')
			}
			if stdout.String() != wantJSON.String() {
				t.Errorf("stdout = %q, want %q", &stdout, &wantJSON)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || string(calls) != tt.wantCalls {
				t.Errorf("Podman calls = %q, %v, want %q", calls, err, tt.wantCalls)
			}
		})
	}
}
