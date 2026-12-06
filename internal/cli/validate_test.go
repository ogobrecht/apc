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

func TestValidateCommand(t *testing.T) {
	const config = "version = 1\n[pod]\nname = 'demo'\n[services.web]\nimage = 'example/web'\n"
	for _, tt := range []struct {
		name   string
		args   []string
		suffix string
		want   string
	}{
		{name: "discover", args: []string{"validate"}},
		{name: "explicit before command", args: []string{"--config", "project.toml", "validate"}},
		{name: "explicit after command", args: []string{"validate", "--config", "project.toml"}},
		{name: "reserved command", args: []string{"validate"}, suffix: "[commands.dashboard]\ncommand = ['echo']\n", want: "commands.dashboard"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			for _, name := range []string{"apc.toml", "project.toml"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(config+tt.suffix), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(tt.args)
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&stderr)
			if err := cmd.Execute(); tt.want != "" {
				if err == nil || !strings.Contains(stderr.String(), tt.want) {
					t.Fatalf("got error %v and stderr %q, want %q", err, &stderr, tt.want)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat("apc.json"); tt.want == "" && err != nil || tt.want != "" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected apc.json status: %v", err)
			}
			if _, err := os.Stat(".apc"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected project state status: %v", err)
			}
		})
	}
}
