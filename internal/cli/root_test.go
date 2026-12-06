package cli_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestRootCommand(t *testing.T) {
	const project = "version = 1\n[pod]\nname = 'demo'\n[services.web]\nimage = 'example/web'\n"
	const custom = project + "[commands.greet]\ncommand = ['echo', 'hello']\n"
	const customHeading = "Configured Commands:"
	builtInHelp := []string{"Usage:", "apc [flags]", "Available Commands:", "  completion ", "  help ", "  validate ", "--config", "--version"}
	tests := []struct {
		name       string
		args       []string
		files      map[string]string
		wantOutput []string
		wantStderr string
		wantExport string
		rootHelp   bool
	}{
		{
			name: "version with malformed config and corrupt state",
			args: []string{"--version"},
			files: map[string]string{
				"apc.toml":                          "[unterminated",
				filepath.Join(".apc", "state.json"): "{",
			},
			wantOutput: []string{"apc version dev\n"},
		},
		{
			name:       "version leaves valid config unpublished",
			args:       []string{"--version", "--config", "apc.toml"},
			files:      map[string]string{"apc.toml": custom},
			wantOutput: []string{"apc version dev\n"},
		},
		{
			name: "bare command lists discovered custom commands",
			args: []string{},
			files: map[string]string{
				"apc.toml": custom + "[commands.another]\ncommand = ['echo']\n",
			},
			wantOutput: []string{customHeading + "\n  another\n  greet\n"},
			wantExport: "apc.json",
			rootHelp:   true,
		},
		{
			name: "root help selects explicit configuration",
			args: []string{"--help", "--config", "selected/project.toml"},
			files: map[string]string{
				"apc.toml":              project + "[commands.discovered]\ncommand = ['echo']\n",
				"selected/project.toml": custom,
			},
			wantOutput: []string{customHeading + "\n  greet\n"},
			wantExport: "selected/apc.json",
			rootHelp:   true,
		},
		{
			name:       "root help with no custom commands",
			args:       []string{"--help"},
			files:      map[string]string{"apc.toml": project},
			wantExport: "apc.json",
			rootHelp:   true,
		},
		{
			name:       "discovery failure",
			args:       []string{},
			wantStderr: "no apc.toml found",
			rootHelp:   true,
		},
		{
			name:       "read failure",
			args:       []string{"--config", "directory", "--help"},
			files:      map[string]string{"directory/keep": ""},
			wantStderr: "expected a regular file",
			rootHelp:   true,
		},
		{
			name:       "parse failure",
			args:       []string{"--help"},
			files:      map[string]string{"apc.toml": "[unterminated"},
			wantStderr: "invalid TOML",
			rootHelp:   true,
		},
		{
			name:       "validation failure",
			args:       []string{"--help"},
			files:      map[string]string{"apc.toml": custom + "[commands.dashboard]\ncommand = ['echo']\n"},
			wantStderr: "commands.dashboard",
			rootHelp:   true,
		},
		{
			name:       "export failure",
			args:       []string{"--help"},
			files:      map[string]string{"apc.toml": custom, "apc.json/keep": ""},
			wantStderr: "publish ",
			rootHelp:   true,
		},
		{
			name:       "empty explicit path",
			args:       []string{"--help", "--config="},
			files:      map[string]string{"apc.toml": custom},
			wantStderr: "--config requires a file path",
			rootHelp:   true,
		},
		{
			name:       "subcommand help bypasses loading",
			args:       []string{"validate", "--help"},
			files:      map[string]string{"apc.toml": custom},
			wantOutput: []string{"Usage:", "apc validate"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			for path, content := range tt.files {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(tt.args)
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)

			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if tt.rootHelp {
				for _, want := range builtInHelp {
					if !strings.Contains(stdout.String(), want) {
						t.Errorf("stdout = %q, want built-in help to contain %q", &stdout, want)
					}
				}
			}
			for _, want := range tt.wantOutput {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout = %q, want it to contain %q", &stdout, want)
				}
			}
			if tt.wantStderr != "" {
				if !strings.Contains(stderr.String(), "Cannot list configured custom commands:") || !strings.Contains(stderr.String(), tt.wantStderr) {
					t.Errorf("stderr = %q, want an explanation containing %q", &stderr, tt.wantStderr)
				}
			} else if stderr.Len() != 0 {
				t.Errorf("unexpected stderr: %s", &stderr)
			}
			if len(tt.wantOutput) == 0 && strings.Contains(stdout.String(), customHeading) {
				t.Errorf("unexpected custom command list in stdout: %s", &stdout)
			}
			if tt.wantExport != "" {
				info, err := os.Stat(tt.wantExport)
				if err != nil || !info.Mode().IsRegular() {
					t.Errorf("expected published regular file %s, got %v (%v)", tt.wantExport, info, err)
				}
			}
			if tt.wantExport != "apc.json" {
				info, err := os.Stat("apc.json")
				_, exportBlocked := tt.files["apc.json/keep"]
				if exportBlocked {
					if err != nil || !info.IsDir() {
						t.Errorf("expected export directory to remain, got %v (%v)", info, err)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected default export status: %v", err)
				}
			}
		})
	}
}
