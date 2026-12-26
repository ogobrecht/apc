package cli_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestHostCustomCommand(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("APC_TEST_HOST_COMMAND", "inherited environment")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := "selected project"
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "project.toml")
	project := fmt.Sprintf(`version = 1
[pod]
name = 'demo'
[services.web]
image = 'example/web'
environment = ['TARGET=local']
[[commands]]
name = 'run-{{env.web.TARGET}}'
command = [%q, '-test.run=^TestHostCommandProcess$', '--', 'fixed value']
arguments = ['<first value>', '<second value>', '[--flag]']
`, exe)
	if err := os.WriteFile(configPath, []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("config directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"--config", configPath, "run-local", "two words", "--help", "--", "--config", "ignored", "--version", "$HOME; *", ""})
	cmd.SetIn(strings.NewReader("piped input"))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	var exitErr *exec.ExitError
	if err := cmd.Execute(); !errors.As(err, &exitErr) || exitErr.ExitCode() != 37 || cli.ExitCode(err) != 37 {
		t.Fatalf("want child exit status 37, got %v\nstdout: %s\nstderr: %s", err, &stdout, &stderr)
	}
	want := `"config directory" "inherited environment" "piped input" ["fixed value" "two words" "--help" "--" "--config" "ignored" "--version" "$HOME; *" ""]` + "\n"
	if got := stdout.String(); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got := stderr.String(); got != "child diagnostic\n" {
		t.Errorf("stderr = %q, want only the child diagnostic", got)
	}
}

func TestCustomCommandPreflightFailsBeforeExecution(t *testing.T) {
	tests := []struct {
		name        string
		target      string
		blockExport bool
		wantErr     string
	}{
		{name: "publication failure", blockExport: true, wantErr: "publish "},
		{name: "service target", target: "service = 'web'", wantErr: `service "web" is unavailable`},
		{name: "missing executable", wantErr: `run custom command "run-local"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			project := `version = 1
[pod]
name = 'demo'
[services.web]
image = 'example/web'
[clients.tool]
image = 'example/tool'
[[commands]]
name = 'run-local'
command = ['./missing']
` + tt.target + "\n"
			if err := os.WriteFile("apc.toml", []byte(project), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.blockExport {
				if err := os.MkdirAll(".apc/config.json", 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs([]string{"run-local"})
			cmd.SetErr(&stderr)
			if err := cmd.Execute(); err == nil || cli.ExitCode(err) != 1 || !strings.Contains(stderr.String(), tt.wantErr) {
				t.Fatalf("want failure with %q on stderr, got %v and %q", tt.wantErr, err, &stderr)
			}
		})
	}
}

func TestCustomCommandReportsMissingArgumentsAndUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apc.toml")
	project := `version = 1
[pod]
name = 'demo'
[services.web]
image = 'example/web'
[[commands]]
name = 'run-local'
command = ['./missing', 'fixed value']
arguments = ['<first value>', '<second value>', '[--flag]']
service = 'web'
`
	if err := os.WriteFile(path, []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"--config", path, "run-local", ""})
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	want := "Error: custom command \"run-local\" requires additional arguments: <second value>\nUsage:\n  apc run-local <first value> <second value> [--flag]\n"
	if cli.ExitCode(err) != 1 || stderr.String() != want {
		t.Fatalf("want status 1 and %q, got %v and %q", want, err, &stderr)
	}
}

func TestCustomCommandReportsReferencedExecutable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apc.toml")
	const value = "apc-missing-private-command"
	project := `version = 1
[pod]
name = 'demo'
[services.web]
image = 'example/web'
environment = ['PRIVATE_COMMAND=` + value + `']
[[commands]]
name = 'run-local'
command = ['{{env.web.PRIVATE_COMMAND}}']
`
	if err := os.WriteFile(path, []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"--config", path, "run-local"})
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	var execErr *exec.Error
	if !errors.As(err, &execErr) || execErr.Name != value || cli.ExitCode(err) != 1 {
		t.Fatalf("want failure to start the resolved executable, got %v", err)
	}
	for _, diagnostic := range []string{err.Error(), stderr.String()} {
		if !strings.Contains(diagnostic, value) {
			t.Errorf("want resolved executable in diagnostic, got %q", diagnostic)
		}
	}
}

func TestHostCommandProcess(t *testing.T) {
	if os.Getenv("APC_TEST_HOST_COMMAND") == "" {
		return
	}
	marker, err := os.ReadFile("marker")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(".apc/config.json"); err != nil {
		t.Fatal(err)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	// The configured -- separates the Go test harness flags from child arguments.
	fmt.Printf("%q %q %q %q\n", marker, os.Getenv("APC_TEST_HOST_COMMAND"), input, os.Args[3:])
	fmt.Fprintln(os.Stderr, "child diagnostic")
	os.Exit(37)
}
