package cli_test

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestValidateCommand(t *testing.T) {
	const config = "version = 1\n[pod]\nname = 'demo'\n[services.web]\nimage = 'example/web'\n"
	for _, tt := range []struct {
		name      string
		args      []string
		explicit  bool
		corrupt   bool
		suffix    string
		wantError string
	}{
		{name: "discover", args: []string{"validate"}},
		{name: "with corrupt state", args: []string{"validate"}, corrupt: true},
		{name: "explicit before command", args: []string{"--config", "project.toml", "validate"}, explicit: true},
		{name: "explicit after command", args: []string{"validate", "--config", "project.toml"}, explicit: true},
		{name: "reserved command", args: []string{"validate"}, suffix: "[[commands]]\nname = 'dashboard'\ncommand = ['echo']\n", wantError: "commands[0].name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			configPath := "apc.toml"
			if tt.explicit {
				configPath = "project.toml"
				// Explicit selection must bypass the malformed discovery candidate.
				if err := os.WriteFile("apc.toml", []byte("[unterminated"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(configPath, []byte(config+tt.suffix), 0o600); err != nil {
				t.Fatal(err)
			}
			const statePath = ".apc/state.json"
			if tt.corrupt {
				if err := os.Mkdir(".apc", 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(statePath, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(tt.args)
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&stderr)
			err := cmd.Execute()
			_, exportErr := os.Stat(".apc/config.json")
			if tt.wantError != "" {
				if err == nil || !strings.Contains(stderr.String(), tt.wantError) {
					t.Fatalf("got error %v and stderr %q, want %q", err, &stderr, tt.wantError)
				}
				if !errors.Is(exportErr, os.ErrNotExist) {
					t.Fatalf("expected .apc/config.json to be absent, got %v", exportErr)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if exportErr != nil {
					t.Fatalf("expected .apc/config.json to exist, got %v", exportErr)
				}
			}
			if tt.corrupt {
				data, err := os.ReadFile(statePath)
				if err != nil || string(data) != "{" {
					t.Errorf("state changed: %q, %v", data, err)
				}
			} else if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected project state status: %v", err)
			}
			if _, err := os.Stat(".apc/state.lock"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected project lock status: %v", err)
			}
		})
	}
}
