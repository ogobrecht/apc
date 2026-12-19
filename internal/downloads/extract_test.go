package downloads

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/projectstate"
	"github.com/ogobrecht/apc/internal/safepath"
)

func extractionProject(dir string, refresh bool) *config.Project {
	project := testProject(dir, "input", refresh)
	download := project.Downloads["archive"]
	destination := "tree"
	download.ExtractTo = &destination
	project.Downloads["archive"] = download
	return project
}

func writeZIP(t *testing.T, path, name, contents string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	entry, err := writer.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte(contents)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtractionFromExistingArchive(t *testing.T) {
	dir := physicalTempDir(t)
	project := extractionProject(dir, false)
	writeZIP(t, filepath.Join(dir, "output"), "tree/nested/file", "first")
	result, err := (Fetcher{}).Fetch(t.Context(), project, "archive", ExplicitPull)
	if err != nil || result.Fetched || !result.Extracted {
		t.Fatalf("fetch using existing archive = %+v, %v", result, err)
	}
	checkFile(t, filepath.Join(dir, "tree", "nested", "file"), "first")
	state, err := projectstate.Read(dir)
	if err != nil || len(state.Ownership) != 1 {
		t.Fatalf("expected ownership of extraction only, got %+v, %v", state, err)
	}
	again, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup)
	if err != nil || again.Fetched || again.Extracted {
		t.Fatalf("startup with the same archive = %+v, %v", again, err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "tree")); err != nil {
		t.Fatal(err)
	}
	recreated, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup)
	if err != nil || recreated.Fetched || !recreated.Extracted {
		t.Fatalf("recreate missing extraction = %+v, %v", recreated, err)
	}
	checkFile(t, filepath.Join(dir, "tree", "nested", "file"), "first")
}

func TestExistingExtractionSkipsMissingArchiveUnlessPulledWithRefresh(t *testing.T) {
	dir := physicalTempDir(t)
	project := extractionProject(dir, false)
	dest := filepath.Join(dir, "tree")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dest, "file")
	writeFile(t, file, "local edit")
	archive := filepath.Join(dir, "output")
	warnings := 0
	fetcher := Fetcher{WarnMissingArchive: func(gotArchive, gotDestination string) {
		warnings++
		if gotArchive != archive || gotDestination != dest {
			t.Fatalf("warning paths = %q, %q", gotArchive, gotDestination)
		}
	}}
	for _, mode := range []Mode{Startup, ExplicitPull} {
		result, err := fetcher.Fetch(t.Context(), project, "archive", mode)
		if err != nil || result.Fetched || result.Extracted || !result.ArchiveMissing {
			t.Fatalf("reused extraction = %+v, %v", result, err)
		}
	}
	download := project.Downloads["archive"]
	download.FetchAlways = true
	project.Downloads["archive"] = download
	result, err := fetcher.Fetch(t.Context(), project, "archive", Startup)
	if err != nil || !result.ArchiveMissing || warnings != 3 {
		t.Fatalf("startup with fetch_always = %+v, %v, %d warnings", result, err, warnings)
	}
	checkMissing(t, archive)
	checkFile(t, file, "local edit")
	if _, err := projectstate.Read(dir); !errors.Is(err, projectstate.ErrMissing) {
		t.Fatalf("reusing the destination initialized state: %v", err)
	}

	writeZIP(t, filepath.Join(dir, "input"), "tree/refreshed", "new archive")
	result, err = fetcher.Fetch(t.Context(), project, "archive", ExplicitPull)
	if err != nil || !result.Fetched || !result.Extracted || result.ArchiveMissing || warnings != 3 {
		t.Fatalf("refresh with missing archive = %+v, %v, %d warnings", result, err, warnings)
	}
	checkMissing(t, file)
	checkFile(t, filepath.Join(dest, "refreshed"), "new archive")
}

func TestExplicitRefreshReplacesExistingUnrecordedOutputs(t *testing.T) {
	dir := physicalTempDir(t)
	project := extractionProject(dir, true)
	dest := filepath.Join(dir, "tree")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dest, "old")
	writeFile(t, file, "local edit")
	archive := filepath.Join(dir, "output")
	writeFile(t, archive, "invalid old archive")
	writeZIP(t, filepath.Join(dir, "input"), "tree/new", "fresh")
	var replaced []string
	fetcher := Fetcher{Warn: func(path string) { replaced = append(replaced, path) }}
	result, err := fetcher.Fetch(t.Context(), project, "archive", Startup)
	if err != nil || result.Fetched || result.Extracted || result.ArchiveMissing {
		t.Fatalf("startup = %+v, %v", result, err)
	}
	checkFile(t, archive, "invalid old archive")
	checkFile(t, file, "local edit")
	result, err = fetcher.Fetch(t.Context(), project, "archive", ExplicitPull)
	if err != nil || !result.Fetched || !result.Extracted {
		t.Fatalf("refresh = %+v, %v", result, err)
	}
	if len(replaced) != 2 || replaced[0] != archive || replaced[1] != dest {
		t.Fatalf("replacement warnings = %v", replaced)
	}
	checkMissing(t, file)
	checkFile(t, filepath.Join(dest, "new"), "fresh")
}

func writeTarGzip(t *testing.T, path string, headers ...tar.Header) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zipped := gzip.NewWriter(file)
	writer := tar.NewWriter(zipped)
	for _, header := range headers {
		if err := writer.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := writer.Write([]byte(strings.Repeat("x", int(header.Size)))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtractionDetectsTarGzipAndPreservesNonmatchingWrapper(t *testing.T) {
	dir := physicalTempDir(t)
	project := extractionProject(dir, false)
	download := project.Downloads["archive"]
	path := "nested/tree"
	download.ExtractTo = &path
	project.Downloads["archive"] = download
	writeTarGzip(t, filepath.Join(dir, "input"),
		tar.Header{Name: "./", Mode: 0o755, Typeflag: tar.TypeDir},
		tar.Header{Name: "./other/file", Mode: 0o644, Size: 3},
		tar.Header{Name: "./other/", Mode: 0o755, Typeflag: tar.TypeDir})
	result, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup)
	if err != nil || !result.Fetched || !result.Extracted {
		t.Fatalf("tar fetch and extraction = %+v, %v", result, err)
	}
	checkFile(t, filepath.Join(dir, "nested", "tree", "other", "file"), "xxx")
}

func TestExtractionRejectsUnsafeArchivesAndRetries(t *testing.T) {
	tests := []struct {
		name string
		bad  func(*testing.T, string)
	}{
		{"traversal", func(t *testing.T, path string) { writeZIP(t, path, "../escaped", "bad") }},
		{"absolute path", func(t *testing.T, path string) { writeZIP(t, path, "/escaped", "bad") }},
		{"Windows path", func(t *testing.T, path string) { writeZIP(t, path, `C:\escaped`, "bad") }},
		{"symlink", func(t *testing.T, path string) {
			writeTarGzip(t, path, tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../outside"})
		}},
		{"hard link", func(t *testing.T, path string) {
			writeTarGzip(t, path, tar.Header{Name: "link", Typeflag: tar.TypeLink, Linkname: "file"})
		}},
		{"device", func(t *testing.T, path string) {
			writeTarGzip(t, path, tar.Header{Name: "device", Typeflag: tar.TypeChar})
		}},
		{"corrupt gzip trailer", func(t *testing.T, path string) {
			writeTarGzip(t, path, tar.Header{Name: "tree/file", Size: 3})
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data[len(data)-8] ^= 0xff
			writeFile(t, path, string(data))
		}},
		{"unknown content", func(t *testing.T, path string) { writeFile(t, path, "broken archive") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			source := filepath.Join(dir, "input")
			target := filepath.Join(dir, "output")
			file := filepath.Join(dir, "tree", "file")
			fetcher := Fetcher{}
			writeZIP(t, source, "tree/file", "original")
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
				t.Fatal(err)
			}
			tc.bad(t, source)
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err == nil {
				t.Fatal("unsafe archive was accepted")
			}
			checkFile(t, file, "original")
			checkMissing(t, filepath.Join(dir, "escaped"))
			checkExtractionSiblings(t, dir, 0)
			writeZIP(t, source, "tree/file", "explicit retry")
			if result, err := fetcher.Fetch(t.Context(), project, "archive", Startup); err != nil || result.Fetched || result.Extracted {
				t.Fatalf("startup with existing extraction = %+v, %v", result, err)
			}
			checkFile(t, file, "original")
			result, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull)
			if err != nil || !result.Fetched || !result.Extracted {
				t.Fatalf("explicit retry = %+v, %v", result, err)
			}
			checkFile(t, file, "explicit retry")
			// Removing the destination lets startup extract the repaired archive.
			if err := os.RemoveAll(filepath.Dir(file)); err != nil {
				t.Fatal(err)
			}
			writeZIP(t, target, "tree/file", "startup retry")
			result, err = fetcher.Fetch(t.Context(), project, "archive", Startup)
			if err != nil || result.Fetched || !result.Extracted {
				t.Fatalf("startup retry = %+v, %v", result, err)
			}
			checkFile(t, file, "startup retry")
		})
	}
}

func TestExtractionRefreshGenerationForIdenticalArchive(t *testing.T) {
	dir := physicalTempDir(t)
	project := extractionProject(dir, true)
	source := filepath.Join(dir, "input")
	file := filepath.Join(dir, "tree", "file")
	fetcher := Fetcher{}
	writeZIP(t, source, "tree/file", "source")
	first, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, file, "local edit")
	second, err := fetcher.Fetch(t.Context(), project, "archive", Startup)
	if err != nil || second.Extracted || second.Generation != first.Generation {
		t.Fatalf("startup = %+v, %v", second, err)
	}
	checkFile(t, file, "local edit")
	third, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull)
	if err != nil || !third.Extracted || third.Generation == first.Generation {
		t.Fatalf("explicit refresh = %+v, %v", third, err)
	}
	checkFile(t, file, "source")
}

func TestExtractionRejectsUnsafeDestination(t *testing.T) {
	for _, scenario := range []string{"file", "symlink", "parent symlink"} {
		t.Run(scenario, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			writeZIP(t, filepath.Join(dir, "input"), "tree/file", "archive")
			dest := filepath.Join(dir, "tree")
			original := dest
			if scenario == "file" {
				writeFile(t, dest, "unexpected")
			} else {
				outside := filepath.Join(dir, "outside")
				if err := os.Mkdir(outside, 0o700); err != nil {
					t.Fatal(err)
				}
				original = filepath.Join(outside, "file")
				writeFile(t, original, "unexpected")
				if err := os.Symlink(outside, dest); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				if scenario == "parent symlink" {
					download := project.Downloads["archive"]
					path := "tree/nested"
					download.ExtractTo = &path
					project.Downloads["archive"] = download
				}
			}
			for _, mode := range []Mode{Startup, ExplicitPull} {
				if _, err := (Fetcher{}).Fetch(t.Context(), project, "archive", mode); err == nil || !strings.Contains(err.Error(), "extraction destination") {
					t.Fatalf("unsafe destination error = %v", err)
				}
			}
			checkFile(t, original, "unexpected")
			checkMissing(t, filepath.Join(dir, "output"))
			checkExtractionSiblings(t, dir, 0)
		})
	}
}

func TestExtractionRecoveryAfterProcessExit(t *testing.T) {
	for _, phase := range []extractionPhase{extractionStaged, extractionJournaled, extractionBackedUp, extractionPublished, extractionRecorded, extractionCleaning} {
		t.Run(strconv.Itoa(int(phase)), func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			source := filepath.Join(dir, "input")
			archive := filepath.Join(dir, "output")
			dest := filepath.Join(dir, "tree")
			file := filepath.Join(dest, "nested", "file")
			fetcher := Fetcher{}
			writeZIP(t, source, "tree/nested/file", "original")
			if _, err := fetcher.Fetch(t.Context(), project, "archive", Startup); err != nil {
				t.Fatal(err)
			}
			writeZIP(t, source, "tree/nested/file", "refresh")
			command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestExtractionCheckpointProcess$")
			command.Env = append(os.Environ(), "APC_EXTRACT_TEST_DIR="+dir, "APC_EXTRACT_TEST_PHASE="+strconv.Itoa(int(phase)))
			log, err := command.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != checkpointExit {
				t.Fatalf("checkpoint exit = %v, output %s", err, log)
			}
			switch phase {
			case extractionStaged, extractionJournaled:
				checkFile(t, file, "original")
			case extractionBackedUp:
				checkMissing(t, dest)
			default:
				checkFile(t, file, "refresh")
			}
			if phase == extractionCleaning {
				backup := extractionSibling(t, dir, "backup")
				if err := os.Remove(filepath.Join(backup, "nested", "file")); err != nil {
					t.Fatal(err)
				}
			}

			// Startup recovers a pending publication, then reuses the destination.
			if phase < extractionPublished {
				writeFile(t, archive, "broken archive")
			}
			result, err := fetcher.Fetch(t.Context(), project, "archive", Startup)
			if err != nil || result.Fetched || result.Extracted {
				t.Fatalf("recovery = %+v, %v", result, err)
			}
			if phase < extractionPublished {
				checkFile(t, file, "original")
			} else {
				checkFile(t, file, "refresh")
			}
			remaining := 0
			if phase == extractionStaged {
				remaining = 1 // The exit happened before the stage was recorded.
			}
			checkExtractionSiblings(t, dir, remaining)
			state, err := projectstate.Read(dir)
			if err != nil || len(state.Recovery) != 0 {
				t.Fatalf("recovery journal = %+v, %v", state.Recovery, err)
			}
		})
	}
}

func TestExtractionCheckpointProcess(t *testing.T) {
	dir := os.Getenv("APC_EXTRACT_TEST_DIR")
	if dir == "" {
		return
	}
	fetcher := Fetcher{extractCheckpoint: func(phase extractionPhase) error {
		if strconv.Itoa(int(phase)) == os.Getenv("APC_EXTRACT_TEST_PHASE") {
			os.Exit(checkpointExit)
		}
		return nil
	}}
	if _, err := fetcher.Fetch(t.Context(), extractionProject(dir, true), "archive", ExplicitPull); err != nil {
		t.Fatal(err)
	}
	t.Fatal("extraction missed the checkpoint")
}

func TestExtractionRecoveryBeforeFirstPublication(t *testing.T) {
	dir := physicalTempDir(t)
	project := extractionProject(dir, false)
	writeZIP(t, filepath.Join(dir, "input"), "tree/file", "first")

	interrupted := errors.New("stop before first extraction publication")
	fetcher := Fetcher{extractCheckpoint: func(phase extractionPhase) error {
		if phase == extractionJournaled {
			return interrupted
		}
		return nil
	}}
	if _, err := fetcher.Fetch(t.Context(), project, "archive", Startup); !errors.Is(err, interrupted) {
		t.Fatalf("interrupted extraction = %v", err)
	}
	destination := filepath.Join(dir, "tree")
	checkMissing(t, destination)
	checkExtractionSiblings(t, dir, 1)

	result, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup)
	if err != nil || result.Fetched || !result.Extracted {
		t.Fatalf("retry after interrupted first extraction = %+v, %v", result, err)
	}
	checkFile(t, filepath.Join(destination, "file"), "first")
	checkExtractionSiblings(t, dir, 0)
}

func checkMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%q should be absent, got %v", path, err)
	}
}

func checkExtractionSiblings(t *testing.T, dir string, want int) {
	t.Helper()
	siblings, err := filepath.Glob(filepath.Join(dir, ".apc-extract-*"))
	if err != nil || len(siblings) != want {
		t.Fatalf("extraction siblings = %v, %v, want %d", siblings, err, want)
	}
}

func TestExtractionRecoveryPreservesConflictingEntries(t *testing.T) {
	for _, scenario := range []string{"occupied destination", "substituted backup", "substituted stage", "substituted parent", "substituted publication", "changed unowned empty directory"} {
		t.Run(scenario, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			download := project.Downloads["archive"]
			configured := "nested/tree"
			download.ExtractTo = &configured
			project.Downloads["archive"] = download
			source := filepath.Join(dir, "input")
			parent := filepath.Join(dir, "nested")
			dest := filepath.Join(parent, "tree")
			fetcher := Fetcher{}
			writeZIP(t, source, "tree/file", "original")
			if scenario == "changed unowned empty directory" {
				if err := os.MkdirAll(dest, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
				t.Fatal(err)
			}
			writeZIP(t, source, "tree/file", "refresh")
			stop := extractionBackedUp
			if scenario == "substituted publication" {
				stop = extractionPublished
			}
			if scenario == "changed unowned empty directory" {
				stop = extractionJournaled
			}
			interrupt := errors.New("stop extraction")
			fetcher.extractCheckpoint = func(phase extractionPhase) error {
				if phase == stop {
					return interrupt
				}
				return nil
			}
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); !errors.Is(err, interrupt) {
				t.Fatalf("interrupted extraction = %v", err)
			}

			selected := dest
			switch scenario {
			case "substituted backup":
				selected = extractionSibling(t, parent, "backup")
			case "substituted stage":
				selected = extractionSibling(t, parent, "stage")
			case "substituted parent":
				selected = parent
			}
			switch scenario {
			case "occupied destination":
				if err := os.Mkdir(selected, 0o700); err != nil {
					t.Fatal(err)
				}
			case "changed unowned empty directory":
				// Add a file to the directory that had passed the first-use check.
			default:
				if err := os.Rename(selected, selected+".displaced"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(selected, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, filepath.Join(selected, "unexpected"), "preserve")
			if _, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup); !errors.Is(err, errExtractionConflict) {
				t.Fatalf("recovery conflict = %v", err)
			}
			checkFile(t, filepath.Join(selected, "unexpected"), "preserve")

			if scenario == "changed unowned empty directory" {
				return
			}
			backupParent := parent
			if scenario == "substituted parent" {
				backupParent = parent + ".displaced"
			}
			backup := extractionSibling(t, backupParent, "backup")
			if scenario == "substituted backup" {
				backup += ".displaced"
			}
			checkFile(t, filepath.Join(backup, "file"), "original")
			state, err := projectstate.Read(dir)
			if err != nil || len(state.Recovery) != 1 {
				t.Fatalf("conflicting journal = %+v, %v", state.Recovery, err)
			}
		})
	}
}

func extractionSibling(t *testing.T, parent, suffix string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(parent, ".apc-extract-*-"+suffix))
	if err != nil || len(matches) != 1 {
		t.Fatalf("extraction %s paths = %v, %v", suffix, matches, err)
	}
	return matches[0]
}

func TestExtractionRenameDoesNotReplaceEmptyOccupant(t *testing.T) {
	dir := physicalTempDir(t)
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	for _, name := range []string{"stage", "occupied"} {
		if err := parent.Mkdir(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	before, err := parent.Stat("occupied")
	if err != nil {
		t.Fatal(err)
	}
	if err := safepath.RenameExclusive(parent, "stage", parent, "occupied"); err == nil {
		t.Fatal("rename clobbered an empty directory")
	}
	after, err := parent.Stat("occupied")
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("empty occupant changed: %v", err)
	}
	if _, err := parent.Stat("stage"); err != nil {
		t.Fatal(err)
	}
}

func TestStartupReusesExtractionAfterArchiveRecovery(t *testing.T) {
	for _, published := range []bool{false, true} {
		t.Run(strconv.FormatBool(published), func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			source := filepath.Join(dir, "input")
			file := filepath.Join(dir, "tree", "file")
			writeZIP(t, source, "tree/file", "original")
			first, err := (Fetcher{}).Fetch(t.Context(), project, "archive", ExplicitPull)
			if err != nil {
				t.Fatal(err)
			}
			writeZIP(t, source, "tree/file", "refresh")
			interrupt := errors.New("stop archive refresh")
			fetcher := Fetcher{checkpoint: func(after bool) error {
				if after == published {
					return interrupt
				}
				return nil
			}}
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); !errors.Is(err, interrupt) {
				t.Fatalf("interrupted archive refresh = %v", err)
			}
			checkFile(t, file, "original")
			writeFile(t, source, "startup must use the existing archive")
			next, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup)
			if err != nil || next.Fetched || next.Extracted || (next.Generation != first.Generation) != published {
				t.Fatalf("startup after interrupted archive refresh = %+v, %v", next, err)
			}
			checkFile(t, file, "original")
		})
	}
}

func TestRefreshPreservesConfiguredLocalSources(t *testing.T) {
	for _, scenario := range []string{"same download", "another download", "aliased source", "source through extraction symlink"} {
		t.Run(scenario, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			destination := filepath.Join(dir, "tree")
			if err := os.Mkdir(destination, 0o700); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(destination, "source.zip")
			configured := source
			switch scenario {
			case "aliased source":
				alias := filepath.Join(dir, "alias")
				if err := os.Symlink(destination, alias); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				configured = filepath.Join(alias, "source.zip")
			case "source through extraction symlink":
				source = filepath.Join(dir, "input")
				link := filepath.Join(destination, "link")
				if err := os.Symlink(source, link); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				configured = filepath.Join(dir, "alias")
				if err := os.Symlink(link, configured); err != nil {
					t.Fatal(err)
				}
			}
			writeZIP(t, source, "tree/new", "source archive")
			if scenario == "same download" {
				download := project.Downloads["archive"]
				download.Source = filepath.Join("tree", "source.zip")
				project.Downloads["archive"] = download
			} else {
				if scenario != "source through extraction symlink" {
					writeZIP(t, filepath.Join(dir, "input"), "tree/new", "refresh archive")
				}
				project.Downloads["other"] = configuredDownload(configured, "other.zip", false)
			}
			original, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(dir, "output")
			writeFile(t, archive, "original archive")
			_, err = (Fetcher{}).Fetch(t.Context(), project, "archive", ExplicitPull)
			if err == nil || !strings.Contains(err.Error(), configured) || !strings.Contains(err.Error(), destination) {
				t.Errorf("source conflict = %v", err)
			}
			checkFile(t, archive, "original archive")
			checkFile(t, configured, string(original))
			checkMissing(t, filepath.Join(destination, "new"))
		})
	}
}

func TestRefreshPreservesDestinationChangesDuringTransfer(t *testing.T) {
	for _, scenario := range []string{"destination replaced", "destination appeared", "parent replaced", "missing parent populated"} {
		t.Run(scenario, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			download := project.Downloads["archive"]
			configured := filepath.Join("nested", "tree")
			download.ExtractTo = &configured
			project.Downloads["archive"] = download
			destination := filepath.Join(dir, configured)
			parent := filepath.Dir(destination)
			old := destination
			switch scenario {
			case "destination replaced", "parent replaced":
				if err := os.MkdirAll(destination, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(destination, "original"), "keep original")
			case "destination appeared":
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			archive := filepath.Join(dir, "output")
			writeFile(t, archive, "original archive")
			writeZIP(t, filepath.Join(dir, "input"), "tree/new", "refresh")
			changed := false
			fetcher := Fetcher{Progress: onTransferBytes(func(_, _ int64) {
				if changed {
					return
				}
				changed = true
				switch scenario {
				case "destination replaced":
					old = destination + ".displaced"
					if err := os.Rename(destination, old); err != nil {
						t.Fatal(err)
					}
				case "parent replaced":
					if err := os.Rename(parent, parent+".displaced"); err != nil {
						t.Fatal(err)
					}
					old = filepath.Join(parent+".displaced", "tree")
				}
				if err := os.MkdirAll(destination, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(destination, "unexpected"), "keep occupant")
			})}
			_, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull)
			if !changed || err == nil || !strings.Contains(err.Error(), destination) {
				t.Fatalf("destination conflict = %v, progress called = %v", err, changed)
			}
			checkFile(t, filepath.Join(destination, "unexpected"), "keep occupant")
			if old != destination {
				checkFile(t, filepath.Join(old, "original"), "keep original")
			}
			checkFile(t, archive, "original archive")
		})
	}
}

func TestExtractionRecoveryPreservesUnexpectedBackupDescendants(t *testing.T) {
	tests := []struct {
		name      string
		stop      extractionPhase
		retryMode Mode
	}{
		{name: "published", stop: extractionPublished, retryMode: Startup},
		{name: "cleaning", stop: extractionCleaning, retryMode: Startup},
		{name: "legacy", stop: extractionPublished, retryMode: Startup},
		{name: "legacy before publication", stop: extractionBackedUp, retryMode: ExplicitPull},
		{name: "edited bytes", stop: extractionPublished, retryMode: Startup},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := extractionProject(dir, true)
			source := filepath.Join(dir, "input")
			destination := filepath.Join(dir, "tree")
			writeZIP(t, source, "tree/nested/original", "original")
			if _, err := (Fetcher{}).Fetch(t.Context(), project, "archive", Startup); err != nil {
				t.Fatal(err)
			}
			writeZIP(t, source, "tree/refreshed", "refresh")
			interrupted := errors.New("stop extraction")
			fetcher := Fetcher{extractCheckpoint: func(phase extractionPhase) error {
				if phase == tt.stop {
					return interrupted
				}
				return nil
			}}
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); !errors.Is(err, interrupted) {
				t.Fatalf("interrupted extraction = %v", err)
			}
			backup := extractionSibling(t, dir, "backup")
			original := filepath.Join(backup, "nested", "original")
			path, contents := filepath.Join(backup, "nested", "unexpected"), "keep addition"
			archive := filepath.Join(dir, "output")
			publishedArchive, err := os.ReadFile(archive)
			if err != nil {
				t.Fatal(err)
			}
			switch tt.name {
			case "legacy", "legacy before publication":
				// Strip the manifest to simulate an older journal.
				err := projectstate.WithLock(t.Context(), dir, func(lock *projectstate.Locked) error {
					x := extraction{lock: lock, path: destination}
					snapshot, err := lock.Read()
					if err != nil {
						return err
					}
					var pending map[string]json.RawMessage
					if err := json.Unmarshal(snapshot.Recovery[x.key()], &pending); err != nil {
						return err
					}
					delete(pending, "previous_tree")
					if err := setRecord(&snapshot.Recovery, x.key(), pending); err != nil {
						return err
					}
					return lock.Publish(snapshot.Records)
				})
				if err != nil {
					t.Fatal(err)
				}
				if tt.stop == extractionBackedUp {
					writeFile(t, path, contents)
					writeZIP(t, source, "tree/retry", "retry")
				} else {
					path, contents = original, "original"
				}
			case "edited bytes":
				info, err := os.Stat(original)
				if err != nil {
					t.Fatal(err)
				}
				path, contents = original, "modified"
				writeFile(t, path, contents)
				if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			default:
				writeFile(t, path, contents)
			}
			if _, err := (Fetcher{}).Fetch(t.Context(), project, "archive", tt.retryMode); !errors.Is(err, errExtractionConflict) || !strings.Contains(err.Error(), backup) {
				t.Fatalf("backup conflict = %v", err)
			}
			checkFile(t, path, contents)
			if path != original {
				checkFile(t, original, "original")
			}
			if tt.stop == extractionBackedUp {
				checkMissing(t, destination)
				checkExtractionSiblings(t, dir, 2)
				checkFile(t, archive, string(publishedArchive))
				state, err := projectstate.Read(dir)
				if err != nil || len(state.Recovery) != 1 {
					t.Fatalf("conflicting journal = %+v, %v", state.Recovery, err)
				}
			} else {
				checkFile(t, filepath.Join(destination, "refreshed"), "refresh")
			}
		})
	}
}

func TestCleanLegacyEmptyBackupPreservesSubstitutedDirectory(t *testing.T) {
	dir := physicalTempDir(t)
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	const backup = "backup"
	if err := parent.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	previous, err := inspectDirectory(parent, backup)
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Rename(backup, "displaced"); err != nil {
		t.Fatal(err)
	}
	if err := parent.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := parent.Lstat(backup)
	if err != nil {
		t.Fatal(err)
	}
	intent := extractionIntent{Previous: previous, PreviousEmpty: true}
	if err := cleanBackup(t.Context(), parent, backup, intent, false); err == nil || !strings.Contains(err.Error(), backup) {
		t.Errorf("substituted backup error = %v", err)
	}
	after, err := parent.Lstat(backup)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("substituted backup changed: %v", err)
	}
}
