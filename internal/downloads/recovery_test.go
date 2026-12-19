package downloads

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const checkpointExit = 73

func TestDownloadRecoveryAfterProcessExit(t *testing.T) {
	for _, mode := range []string{"first", "owned refresh", "unowned refresh"} {
		for _, after := range []bool{false, true} {
			phase := "before"
			if after {
				phase = "after"
			}
			t.Run(mode+"/"+phase, func(t *testing.T) {
				dir := physicalTempDir(t)
				project := testProject(dir, "input", true)
				target := filepath.Join(dir, "output")
				writeFile(t, filepath.Join(dir, "input"), "original")
				fetcher := Fetcher{}
				var previous Result
				refreshed := "original"
				switch mode {
				case "owned refresh":
					// Byte-identical publications must still advance the generation.
					var err error
					previous, err = fetcher.Fetch(t.Context(), project, "archive", ExplicitPull)
					if err != nil {
						t.Fatal(err)
					}
				case "unowned refresh":
					writeFile(t, target, "original")
					refreshed = "refreshed"
					writeFile(t, filepath.Join(dir, "input"), refreshed)
				}
				command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDownloadCheckpointProcess$")
				command.Env = append(os.Environ(), "APC_DOWNLOAD_TEST_DIR="+dir, "APC_DOWNLOAD_TEST_PHASE="+phase)
				log, err := command.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != checkpointExit {
					t.Fatalf("checkpoint exit = %v, output %s", err, log)
				}
				switch {
				case after:
					checkFile(t, target, refreshed)
				case mode != "first":
					checkFile(t, target, "original")
				default:
					checkMissing(t, target)
				}

				writeFile(t, filepath.Join(dir, "input"), "retry")
				result, err := fetcher.Fetch(t.Context(), project, "archive", Startup)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case mode == "first" && !after:
					if !result.Fetched || result.Generation == "" {
						t.Fatalf("missing file was not retried: %+v", result)
					}
					checkFile(t, target, "retry")
				case after:
					if result.Fetched || result.Generation == "" || result.Generation == previous.Generation {
						t.Fatalf("published file was not recognized: %+v", result)
					}
					checkFile(t, target, refreshed)
				default:
					if result.Fetched || result.Generation != previous.Generation {
						t.Fatalf("previous publication was not retained: %+v", result)
					}
					checkFile(t, target, "original")
				}
				stages, err := filepath.Glob(filepath.Join(dir, ".apc-download-*"))
				if err != nil || len(stages) != 0 {
					t.Fatalf("staging files after recovery = %v, %v", stages, err)
				}
			})
		}
	}
}

func TestDownloadCheckpointProcess(t *testing.T) {
	dir := os.Getenv("APC_DOWNLOAD_TEST_DIR")
	if dir == "" {
		return
	}
	fetcher := Fetcher{checkpoint: func(published bool) error {
		if published == (os.Getenv("APC_DOWNLOAD_TEST_PHASE") == "after") {
			os.Exit(checkpointExit)
		}
		return nil
	}}
	if _, err := fetcher.Fetch(context.Background(), testProject(dir, "input", true), "archive", ExplicitPull); err != nil {
		t.Fatal(err)
	}
	t.Fatal("checkpoint was not reached")
}

func TestRecoveryPreservesUnexpectedContent(t *testing.T) {
	for _, scenario := range []string{"target", "stage", "parent", "alias", "edited-bytes"} {
		t.Run(scenario, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := testProject(dir, "input", true)
			target := filepath.Join(dir, "nested", "output")
			project.Downloads["archive"] = configuredDownload("input", "nested/output", true)
			writeFile(t, filepath.Join(dir, "input"), "original")
			fetcher := Fetcher{}
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "input"), "refresh!")
			interrupted := errors.New("stop before publication")
			fetcher.checkpoint = func(published bool) error {
				if published {
					t.Fatal("unexpected publication")
				}
				return interrupted
			}
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); !errors.Is(err, interrupted) {
				t.Fatalf("checkpoint = %v", err)
			}
			parent := filepath.Dir(target)
			stages, err := filepath.Glob(filepath.Join(parent, ".apc-download-*"))
			if err != nil || len(stages) != 1 {
				t.Fatalf("staging files = %v, %v", stages, err)
			}
			stage := stages[0]
			wantTarget, wantStage := "original", "refresh!"
			switch scenario {
			case "target":
				replaceIdenticalFile(t, target, wantTarget)
			case "stage":
				replaceIdenticalFile(t, stage, wantStage)
			case "parent":
				displaced := filepath.Join(dir, "displaced")
				if err := os.Rename(parent, displaced); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, target, wantTarget)
				writeFile(t, stage, wantStage)
			case "alias":
				original := filepath.Join(parent, "original")
				if err := os.Rename(target, original); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("original", target); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			case "edited-bytes":
				info, err := os.Stat(target)
				if err != nil {
					t.Fatal(err)
				}
				wantTarget = "external"
				writeFile(t, target, wantTarget)
				if err := os.Chtimes(target, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup); err == nil {
				t.Fatal("unsafe recovery succeeded")
			}
			checkFile(t, target, wantTarget)
			checkFile(t, stage, wantStage)
			if scenario == "alias" {
				link, err := os.Readlink(target)
				if err != nil || link != "original" {
					t.Fatalf("target alias changed: %q, %v", link, err)
				}
			}
		})
	}
}

func replaceIdenticalFile(t *testing.T, path, content string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".displaced"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, content)
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestUnexpectedTargetBeforePublication(t *testing.T) {
	dir := physicalTempDir(t)
	writeFile(t, filepath.Join(dir, "input"), "download")
	project := testProject(dir, "input", true)
	target := filepath.Join(dir, "output")
	f := Fetcher{checkpoint: func(published bool) error {
		if published {
			t.Fatal("an unexpected target was overwritten")
		}
		writeFile(t, target, "unexpected")
		return nil
	}}
	if _, err := f.Fetch(t.Context(), project, "archive", ExplicitPull); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("target conflict = %v", err)
	}
	checkFile(t, target, "unexpected")
}

func TestRecoveryRefusesSubstitutedPublishedFile(t *testing.T) {
	dir := physicalTempDir(t)
	project := testProject(dir, "input", true)
	target := filepath.Join(dir, "output")
	writeFile(t, filepath.Join(dir, "input"), "original")
	if _, err := (Fetcher{}).Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "input"), "refresh")
	interrupted := errors.New("stop after publication")
	fetcher := Fetcher{checkpoint: func(published bool) error {
		if published {
			return interrupted
		}
		return nil
	}}
	if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); !errors.Is(err, interrupted) {
		t.Fatalf("checkpoint = %v", err)
	}
	replaceIdenticalFile(t, target, "refresh")
	if _, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup); err == nil {
		t.Fatal("recovery adopted a substituted file")
	}
	checkFile(t, target, "refresh")
	checkFile(t, target+".displaced", "refresh")
}
