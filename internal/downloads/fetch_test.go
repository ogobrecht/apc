package downloads

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestFetchRefresh(t *testing.T) {
	dir := physicalTempDir(t)
	project := &config.Project{Directory: dir, Downloads: map[string]config.Download{
		"archive": {Source: "input", Target: "nested/output"},
	}}
	writeFile(t, filepath.Join(dir, "input"), "original")
	fetcher := Fetcher{}
	result, err := fetcher.Fetch(context.Background(), project, "archive", ExplicitPull)
	if err != nil || !result.Fetched || result.Generation == "" {
		t.Fatalf("first fetch = %+v, %v", result, err)
	}
	checkFile(t, result.Path, "original")
	writeFile(t, filepath.Join(dir, "input"), "refresh")
	download := project.Downloads["archive"]
	download.FetchAlways = true
	project.Downloads["archive"] = download
	skipped, err := fetcher.Fetch(context.Background(), project, "archive", Startup)
	if err != nil || skipped.Fetched || skipped.Generation != result.Generation {
		t.Fatalf("startup = %+v, %v", skipped, err)
	}
	checkFile(t, result.Path, "original")
	writeFile(t, result.Path, "edited")
	refreshed, err := fetcher.Fetch(context.Background(), project, "archive", ExplicitPull)
	if err != nil || !refreshed.Fetched || refreshed.Generation == result.Generation {
		t.Fatalf("refresh = %+v, %v", refreshed, err)
	}
	checkFile(t, result.Path, "refresh")
	project.Downloads["renamed"] = download
	delete(project.Downloads, "archive")
	writeFile(t, filepath.Join(dir, "input"), "renamed refresh")
	if _, err := fetcher.Fetch(context.Background(), project, "renamed", ExplicitPull); err != nil {
		t.Fatal(err)
	}
	checkFile(t, result.Path, "renamed refresh")
}

func TestSkipDoesNotClaimExistingTarget(t *testing.T) {
	dir := physicalTempDir(t)
	target := filepath.Join(dir, "output")
	writeFile(t, target, "developer file")
	project := &config.Project{Directory: dir, Downloads: map[string]config.Download{
		"archive": {Source: "missing", Target: target},
	}}
	result, err := (Fetcher{}).Fetch(context.Background(), project, "archive", ExplicitPull)
	if err != nil || result.Fetched || result.Generation != "" {
		t.Fatalf("skip = %+v, %v", result, err)
	}
	if _, err := projectstate.Read(dir); !errors.Is(err, projectstate.ErrMissing) {
		t.Fatalf("reading target initialized state: %v", err)
	}
	checkFile(t, target, "developer file")
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("read %q = %q, %v, want %q", path, got, err, want)
	}
}

func testProject(dir, source string, refresh bool) *config.Project {
	return &config.Project{Directory: dir, Downloads: map[string]config.Download{
		"archive": configuredDownload(source, "output", refresh),
	}}
}

func configuredDownload(source, target string, refresh bool) config.Download {
	return config.Download{Source: source, Target: target, FetchAlways: refresh}
}

func TestUnsafeTargetPaths(t *testing.T) {
	for _, scenario := range []string{"symlink", "parent-symlink", "hardlink"} {
		t.Run(scenario, func(t *testing.T) {
			dir := physicalTempDir(t)
			target := filepath.Join(dir, "output")
			writeFile(t, filepath.Join(dir, "input"), "original")
			fetcher := Fetcher{}
			project := testProject(dir, "input", true)
			if scenario == "parent-symlink" {
				project.Downloads["archive"] = configuredDownload("input", "nested/output", true)
				target = filepath.Join(dir, "nested", "output")
			}
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "symlink":
				if err := os.Rename(target, filepath.Join(dir, "moved")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("moved", target); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			case "parent-symlink":
				if err := os.Rename(filepath.Dir(target), filepath.Join(dir, "moved")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("moved", filepath.Dir(target)); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			case "hardlink":
				if err := os.Link(target, filepath.Join(dir, "alias")); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, filepath.Join(dir, "input"), "refresh")
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err == nil {
				t.Fatal("unsafe target was accepted")
			}
			checkFile(t, target, "original")
		})
	}
}

func TestFetchFromLoadedProject(t *testing.T) {
	dir := physicalTempDir(t)
	writeFile(t, filepath.Join(dir, "apc.toml"), `version = 1

[pod]
name = "downloads-test"

[services.app]
image = "example/app"

[downloads.archive]
source = "input"
target = "files/output"
`)
	writeFile(t, filepath.Join(dir, "input"), "original")
	project, err := config.Load(t.Context(), config.Options{Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	result, err := (Fetcher{}).Fetch(t.Context(), project, "archive", ExplicitPull)
	if err != nil || !result.Fetched {
		t.Fatalf("fetch from validated config = %+v, %v", result, err)
	}
	checkFile(t, filepath.Join(dir, "files", "output"), "original")
}

func TestFetchHoldsProjectStateLockDuringTransfer(t *testing.T) {
	dir := physicalTempDir(t)
	writeFile(t, filepath.Join(dir, "input"), "original")
	project := testProject(dir, "input", true)
	var contention error
	fetcher := Fetcher{Progress: onTransferBytes(func(_, _ int64) {
		if contention != nil {
			return
		}
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
		defer cancel()
		contention = projectstate.WithLock(ctx, dir, func(*projectstate.Locked) error {
			return errors.New("second writer acquired the lock during transfer")
		})
	})}
	if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(contention, context.DeadlineExceeded) {
		t.Fatalf("second writer = %v", contention)
	}
}
