package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
)

func TestVersion(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir(filepath.Join(dir, ".apc"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apc.toml"), []byte("[unterminated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".apc", "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"--version"})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "apc version dev" {
		t.Errorf("version output = %q, want %q", got, "apc version dev")
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %s", &stderr)
	}
}

func TestBareCommandPrintsHelp(t *testing.T) {
	t.Chdir(t.TempDir())

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); !strings.Contains(got, "Usage:") || !strings.Contains(got, "--version") {
		t.Errorf("expected APC command help, got %q", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %s", &stderr)
	}
}
