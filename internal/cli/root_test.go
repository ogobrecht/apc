package cli_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestRootCommand(t *testing.T) {
	const project = "version = 1\n[pod]\nname = 'demo'\n[services.web]\nimage = 'example/web'\n"
	const custom = project + "[[commands]]\nname = 'greet'\ncommand = ['echo', 'hello']\n"
	const described = custom + "description = \"\\n  \\nSay hello.\\n\\nPass a name to greet someone.\\n\"\n"
	const customHeading = "Configured Commands:"
	const customHelpError = "Cannot list configured custom commands:"
	builtInHelp := []string{"Usage:", "apc [flags]", "Available Commands:", "  certificates ", "  completion ", "  dashboard ", "  help ", "  validate ", "--config", "--version"}
	tests := []struct {
		name            string
		args            []string
		files           map[string]string
		wantOutput      []string
		wantExactOutput string
		wantRootHelp    bool
		wantCommandList string
		wantStderr      string
		wantExport      string
	}{
		{
			name: "version with malformed config and corrupt state",
			args: []string{"--version"},
			files: map[string]string{
				"apc.toml":        "[unterminated",
				".apc/state.json": "{",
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
				"apc.toml": custom + "[[commands]]\nname = '7_'\ncommand = ['echo']\n",
			},
			wantRootHelp:    true,
			wantCommandList: "\n  7_\n  greet\n",
			wantExport:      ".apc/config.json",
		},
		{
			name: "root help selects explicit configuration",
			args: []string{"--help", "--config", "selected/project.toml"},
			files: map[string]string{
				"apc.toml":              project + "[[commands]]\nname = 'discovered'\ncommand = ['echo']\n",
				"selected/project.toml": custom,
			},
			wantRootHelp:    true,
			wantCommandList: "\n  greet\n",
			wantExport:      "selected/.apc/config.json",
		},
		{
			name: "root help works with corrupt state",
			args: []string{"--help"},
			files: map[string]string{
				"apc.toml":        custom,
				".apc/state.json": "{",
			},
			wantRootHelp:    true,
			wantCommandList: "\n  greet\n",
			wantExport:      ".apc/config.json",
		},
		{
			name: "root help aligns summaries using the longest custom command name",
			args: []string{"--help"},
			files: map[string]string{
				"apc.toml": described + "[[commands]]\nname = 'another'\ncommand = ['echo']\ndescription = 'Say something else.'\n" +
					"[[commands]]\nname = 'longer-command'\ncommand = ['echo']\n",
			},
			wantRootHelp:    true,
			wantCommandList: "\n  another        Say something else.\n  greet          Say hello.\n  longer-command\n",
			wantExport:      ".apc/config.json",
		},
		{
			name: "root help appends argument labels with or without a description",
			args: []string{"--help"},
			files: map[string]string{
				"apc.toml": custom + "description = 'Say hello'\narguments = ['<guest name>', '[multiple...]', '[--flag]']\n" +
					"[[commands]]\nname = 'farewell'\ncommand = ['echo']\narguments = ['[guest name]']\n",
			},
			wantRootHelp:    true,
			wantCommandList: "\n  farewell [guest name]\n  greet    Say hello: <guest name> [multiple...] [--flag]\n",
			wantExport:      ".apc/config.json",
		},
		{
			name: "custom command help uses the expanded name and description in the selected config",
			args: []string{"help", "greet-alex", "--config", "selected/project.toml"},
			files: map[string]string{
				"apc.toml": "[unterminated",
				"selected/project.toml": project + "environment = ['USER=alex']\n[[commands]]\nname = 'greet-{{env.web.USER}}'\ncommand = ['echo']\n" +
					"description = \"\"\"\n\nSay hello to {{env.web.USER}}.\n\nPass a name to greet someone else.\n\n\"\"\"\narguments = ['<guest name>', '[--flag]']\n",
			},
			wantExactOutput: "Say hello to alex.\n\nPass a name to greet someone else.\n\nUsage:\n  apc greet-alex <guest name> [--flag]\n",
			wantExport:      "selected/.apc/config.json",
		},
		{
			name:            "undescribed custom command help shows usage",
			args:            []string{"help", "greet"},
			files:           map[string]string{"apc.toml": custom},
			wantExactOutput: "Usage:\n  apc greet [args...]\n",
			wantExport:      ".apc/config.json",
		},
		{
			name:            "blank custom command description shows usage",
			args:            []string{"help", "greet"},
			files:           map[string]string{"apc.toml": custom + "description = '  '\narguments = []\n"},
			wantExactOutput: "Usage:\n  apc greet [args...]\n",
			wantExport:      ".apc/config.json",
		},
		{
			name:         "custom command help falls back when configuration fails",
			args:         []string{"help", "greet"},
			files:        map[string]string{"apc.toml": "[unterminated"},
			wantRootHelp: true,
			wantStderr:   "invalid TOML",
		},
		{
			name:            "unknown help topic keeps root help",
			args:            []string{"help", "unknown"},
			files:           map[string]string{"apc.toml": custom},
			wantRootHelp:    true,
			wantCommandList: "\n  greet\n",
			wantExport:      ".apc/config.json",
		},
		{
			name:       "built-in help topic bypasses configuration",
			args:       []string{"help", "validate"},
			files:      map[string]string{"apc.toml": described},
			wantOutput: []string{"Usage:", "apc validate"},
		},
		{
			name:         "root help with no custom commands",
			args:         []string{"--help"},
			files:        map[string]string{"apc.toml": project},
			wantExport:   ".apc/config.json",
			wantRootHelp: true,
		},
		{
			name:       "dashboard help bypasses configuration",
			args:       []string{"dashboard", "--help"},
			files:      map[string]string{"apc.toml": "[unterminated"},
			wantOutput: []string{"apc dashboard", "--config"},
		},
		{
			name:         "discovery failure",
			args:         []string{},
			wantStderr:   "no apc.toml found",
			wantRootHelp: true,
		},
		{
			name:         "read failure",
			args:         []string{"--config", "directory", "--help"},
			files:        map[string]string{"directory/keep": ""},
			wantStderr:   "expected a regular file",
			wantRootHelp: true,
		},
		{
			name:         "parse failure",
			args:         []string{"--help"},
			files:        map[string]string{"apc.toml": "[unterminated"},
			wantStderr:   "invalid TOML",
			wantRootHelp: true,
		},
		{
			name:         "validation failure",
			args:         []string{"--help"},
			files:        map[string]string{"apc.toml": custom + "[[commands]]\nname = 'dashboard'\ncommand = ['echo']\n"},
			wantStderr:   "commands[1].name: reserved command name",
			wantRootHelp: true,
		},
		{
			name: "certificates command name is reserved",
			args: []string{"--help"},
			files: map[string]string{
				"apc.toml": project + "[[commands]]\nname = 'certificates'\ncommand = ['echo']\n",
			},
			wantStderr:   "commands[0].name: reserved command name",
			wantRootHelp: true,
		},
		{
			name: "former certificate command names are available to custom commands",
			args: []string{"--help"},
			files: map[string]string{
				"apc.toml": project + "[[commands]]\nname = 'certs'\ncommand = ['echo']\n[[commands]]\nname = 'certs-install-root'\ncommand = ['echo']\n",
			},
			wantRootHelp:    true,
			wantCommandList: "\n  certs\n  certs-install-root\n",
			wantExport:      ".apc/config.json",
		},
		{
			name:         "export failure",
			args:         []string{"--help"},
			files:        map[string]string{"apc.toml": custom, ".apc/config.json/keep": ""},
			wantStderr:   "publish ",
			wantRootHelp: true,
		},
		{
			name:         "empty explicit path",
			args:         []string{"--help", "--config="},
			files:        map[string]string{"apc.toml": custom},
			wantStderr:   "--config requires a file path",
			wantRootHelp: true,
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
			output := stdout.String()
			if tt.wantExactOutput != "" && output != tt.wantExactOutput {
				t.Errorf("stdout = %q, want %q", output, tt.wantExactOutput)
			}
			wantOutput := tt.wantOutput
			if tt.wantRootHelp {
				wantOutput = slices.Concat(builtInHelp, wantOutput)
			}
			for _, want := range wantOutput {
				if !strings.Contains(output, want) {
					t.Errorf("stdout = %q, want it to contain %q", output, want)
				}
			}
			_, commandList, hasCommandList := strings.Cut(output, customHeading)
			if hasCommandList != (tt.wantCommandList != "") || commandList != tt.wantCommandList {
				t.Errorf("stdout = %q, want configured command list %q", output, tt.wantCommandList)
			}

			diagnostic := stderr.String()
			if tt.wantStderr != "" {
				if !strings.Contains(diagnostic, customHelpError) || !strings.Contains(diagnostic, tt.wantStderr) {
					t.Errorf("stderr = %q, want an explanation containing %q and %q", diagnostic, customHelpError, tt.wantStderr)
				}
			} else if diagnostic != "" {
				t.Errorf("unexpected stderr: %s", diagnostic)
			}
			if tt.wantExport != "" {
				info, err := os.Stat(tt.wantExport)
				if err != nil || !info.Mode().IsRegular() {
					t.Errorf("expected published regular file %s, got %v (%v)", tt.wantExport, info, err)
				}
			}
			if tt.wantExport != ".apc/config.json" {
				info, err := os.Stat(".apc/config.json")
				_, exportBlocked := tt.files[".apc/config.json/keep"]
				if exportBlocked {
					if err != nil || !info.IsDir() {
						t.Errorf("expected export directory to remain, got %v (%v)", info, err)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected default export status: %v", err)
				}
			}
			const statePath = ".apc/state.json"
			if want, exists := tt.files[statePath]; exists {
				data, err := os.ReadFile(statePath)
				if err != nil || string(data) != want {
					t.Errorf("state changed: %q, %v", data, err)
				}
			} else if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected project state status: %v", err)
			}
			if _, err := os.Stat(filepath.Join("selected", statePath)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected selected project state status: %v", err)
			}
		})
	}
}
