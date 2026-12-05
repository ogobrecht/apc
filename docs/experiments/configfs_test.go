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
	for _, tc := range []struct {
		name        string
		sourceName  string
		link        func(string, string) error
		createCopy  bool
		wantSame    bool
		wantMissing bool
	}{
		{name: "same path", sourceName: "apc.json", wantSame: true},
		{name: "symlink", sourceName: "apc.toml", link: os.Symlink, wantSame: true},
		{name: "hard link", sourceName: "apc.toml", link: os.Link, wantSame: true},
		{name: "distinct files with equal bytes", sourceName: "apc.toml", createCopy: true},
		{name: "absent export", sourceName: "apc.toml", wantMissing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, tc.sourceName)
			export := filepath.Join(dir, "apc.json")
			writeFixture(t, source, config)
			if tc.link != nil {
				if err := tc.link(source, export); err != nil {
					t.Skipf("%s creation unavailable: %v", tc.name, err)
				}
			}
			if tc.createCopy {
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
			if tc.wantMissing {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing export: got %v, want os.ErrNotExist", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := os.SameFile(sourceInfo, exportInfo); got != tc.wantSame {
				t.Fatalf("os.SameFile = %t, want %t", got, tc.wantSame)
			}
			t.Logf("os.SameFile = %t", tc.wantSame)
		})
	}
}

func TestExportReplacement(t *testing.T) {
	const previous = "{\"version\":1,\"services\":{}}\n"
	const document = "{\"version\":1}\n"
	for _, tc := range []struct {
		name     string
		existing bool
	}{
		{name: "absent export"},
		{name: "existing export", existing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			export := filepath.Join(t.TempDir(), "apc.json")
			if tc.existing {
				writeFixture(t, export, previous)
			}
			if err := publish(export, document); err != nil {
				t.Fatal(err)
			}
			checkExport(t, export, document)
		})
	}
	t.Run("failed replacement", func(t *testing.T) {
		dir := t.TempDir()
		export := filepath.Join(dir, "apc.json")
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
	continuePublishing := make(chan struct{})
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
				if attempt == 0 {
					// Keep publishers active until the reader has sampled a replacement.
					<-continuePublishing
				}
			}
			results <- nil
		}()
	}

	var readErr error
	var reads, originalReads, publishedReads int
	publishersReleased := false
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
				if !publishersReleased && (readErr != nil || publishedReads > 0) {
					close(continuePublishing)
					publishersReleased = true
				}
			}
		}
	}
	t.Logf("%d reads during publication (%d original, %d complete replacements)", reads, originalReads, publishedReads)
	if readErr != nil {
		t.Errorf("reader observed a publication failure: %v", readErr)
	}
	if publishedReads == 0 {
		t.Error("reader did not observe a replacement during publication")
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
