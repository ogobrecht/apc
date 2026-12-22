package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestFailedPublicationPreservesPreviousExport(t *testing.T) {
	dir := t.TempDir()
	project, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer project.Close()
	output, err := projectstate.OpenDirectory(project, true)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	path := filepath.Join(output.Name(), exportName)
	const previous = "{\"version\":1}\n"
	if err := os.WriteFile(path, []byte(previous), 0o600); err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(dir, configName)
	if err := os.WriteFile(sourcePath, []byte("version = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := os.Stat(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("replacement failed")
	rename := func(root *os.Root, staged, destination string) error {
		if root != output || filepath.Dir(staged) != "." || destination != exportName {
			t.Errorf("unexpected staged file or destination: %q, %q", staged, destination)
		}
		if data, err := root.ReadFile(staged); err != nil || string(data) != "{\n  \"version\": 1\n}\n" {
			t.Errorf("incomplete staged export: %q, %v", data, err)
		}
		return want
	}
	if err := publishJSON(t.Context(), project, output, map[string]any{"version": 1}, source, rename); !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != previous {
		t.Fatalf("previous export changed: %q, %v", data, err)
	}
	if entries, err := os.ReadDir(output.Name()); err != nil || len(entries) != 1 {
		t.Fatalf("expected the previous export only, got %v, %v", entries, err)
	}
}
