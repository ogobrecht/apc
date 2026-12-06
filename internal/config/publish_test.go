package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFailedPublicationPreservesPreviousExport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, exportName)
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
	rename := func(staged, destination string) error {
		if filepath.Dir(staged) != dir || destination != path {
			t.Errorf("unexpected staged file or destination: %q, %q", staged, destination)
		}
		if data, err := os.ReadFile(staged); err != nil || string(data) != "{\n  \"version\": 1\n}\n" {
			t.Errorf("incomplete staged export: %q, %v", data, err)
		}
		return want
	}
	if err := publishJSON(t.Context(), path, map[string]any{"version": 1}, source, rename); !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != previous {
		t.Fatalf("previous export changed: %q, %v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("expected the source and previous export only, got %v, %v", entries, err)
	}
}
