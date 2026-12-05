//go:build configfsprobe

package experiments

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplicitConfigSymlinks(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(project, "apc.toml")
	writeFixture(t, source, "version = 1\n")
	want, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, target, suffix string
	}{
		{name: "file", target: source},
		{name: "directory", target: project, suffix: "apc.toml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := filepath.Join(dir, tc.name)
			if err := os.Symlink(tc.target, link); err != nil {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			resolved, err := filepath.EvalSymlinks(filepath.Join(link, tc.suffix))
			if err != nil {
				t.Fatal(err)
			}
			if resolved != want {
				t.Fatalf("resolved to %q, want %q", resolved, want)
			}
			t.Log("resolved to the source file in the real project directory")
		})
	}
}

func TestSourceExportIdentity(t *testing.T) {
	const config = "version = 1\n"
	for _, name := range []string{"same path", "symlink", "hard link", "distinct files with equal bytes", "absent export"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "apc.toml")
			export := filepath.Join(dir, "apc.json")
			switch name {
			case "same path":
				source = export
			}
			writeFixture(t, source, config)
			switch name {
			case "symlink":
				if err := os.Symlink(source, export); err != nil {
					t.Skipf("symlink creation unavailable: %v", err)
				}
			case "hard link":
				if err := os.Link(source, export); err != nil {
					t.Skipf("hard link creation unavailable: %v", err)
				}
			case "distinct files with equal bytes":
				writeFixture(t, export, config)
			}

			opened, err := os.Open(source)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Close()
			sourceInfo, err := opened.Stat()
			if err != nil {
				t.Fatal(err)
			}
			exportInfo, err := os.Stat(export)
			if name == "absent export" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing export: got %v, want os.ErrNotExist", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantSame := name != "distinct files with equal bytes"
			if got := os.SameFile(sourceInfo, exportInfo); got != wantSame {
				t.Fatalf("os.SameFile = %t, want %t", got, wantSame)
			}
			t.Logf("os.SameFile = %t", wantSame)
		})
	}
}

func TestExportReplacement(t *testing.T) {
	dir := t.TempDir()
	export := filepath.Join(dir, "apc.json")
	for _, step := range []struct{ name, document string }{
		{"absent export", "{\"version\":1}\n"},
		{"existing export", "{\"version\":1,\"commands\":{}}\n"},
	} {
		t.Run(step.name, func(t *testing.T) {
			if err := publish(export, step.document); err != nil {
				t.Fatal(err)
			}
			checkExport(t, export, step.document)
		})
	}
	t.Run("failed replacement", func(t *testing.T) {
		const previous = "{\"version\":1,\"services\":{}}\n"
		writeFixture(t, export, previous)
		// A directory cannot replace a regular file. This forces the actual
		// rename syscall to fail with the existing export still in place.
		staged, err := os.MkdirTemp(dir, ".staged-directory-*")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(staged, export); err == nil {
			t.Error("renaming a directory over the export unexpectedly succeeded")
		} else {
			t.Logf("rename failed: %v", err)
		}
		checkExport(t, export, previous)
		t.Log("previous export survived byte for byte")
	})
}

func TestConcurrentExportPublishers(t *testing.T) {
	const publishers = 4
	const attemptsPerPublisher = 50
	export := filepath.Join(t.TempDir(), "apc.json")
	original := "{\"version\":1}\n"
	writeFixture(t, export, original)

	documents := make(map[string]bool)
	documents[original] = true
	start := make(chan struct{})
	results := make(chan error, publishers)
	for id := range publishers {
		document := fmt.Sprintf("{\"publisher\":%d,\"payload\":%q}\n", id, strings.Repeat(string(rune('a'+id)), 64<<10))
		documents[document] = true
		go func() {
			<-start
			for attempt := range attemptsPerPublisher {
				if err := publish(export, document); err != nil {
					results <- fmt.Errorf("publisher %d, attempt %d: %w", id, attempt+1, err)
					return
				}
			}
			results <- nil
		}()
	}

	var readErr error
	var reads, originalReads, publishedReads int
	close(start)
	for finished := 0; finished < publishers; {
		select {
		case err := <-results:
			finished++
			if err != nil {
				t.Error(err)
			}
		default:
			observed, err := os.ReadFile(export)
			reads++
			if readErr == nil {
				switch {
				case err != nil:
					readErr = err
				case !documents[string(observed)]:
					readErr = fmt.Errorf("read %d bytes outside the known documents", len(observed))
				case string(observed) == original:
					originalReads++
				default:
					publishedReads++
				}
			}
		}
	}
	t.Logf("%d reads during publication (%d original, %d complete replacements)", reads, originalReads, publishedReads)
	if readErr != nil {
		t.Errorf("reader observed a publication failure: %v", readErr)
	}
	final, err := os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	if string(final) == original || !documents[string(final)] {
		t.Error("final export is not a complete publisher document")
	}
}

func publish(export, document string) error {
	staged, err := os.CreateTemp(filepath.Dir(export), ".apc-json-*")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	_, writeErr := staged.WriteString(document)
	if err := errors.Join(writeErr, staged.Close()); err != nil {
		return err
	}
	return os.Rename(staged.Name(), export)
}

func writeFixture(t *testing.T, path, document string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkExport(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("export = %q, want %q", got, want)
	}
}
