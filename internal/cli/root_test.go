package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestRootCommand(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		files      map[string]string
		wantOutput []string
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
			name:       "bare command prints help",
			args:       []string{},
			wantOutput: []string{"Usage:", "apc [flags]", "--version"},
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
			for _, want := range tt.wantOutput {
				if got := stdout.String(); !strings.Contains(got, want) {
					t.Errorf("stdout = %q, want it to contain %q", got, want)
				}
			}
			if stderr.Len() != 0 {
				t.Errorf("unexpected stderr: %s", &stderr)
			}
		})
	}
}
