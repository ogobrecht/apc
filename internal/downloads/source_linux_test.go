package downloads

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestRefreshPreservesSourceThroughDescendantBindMount(t *testing.T) {
	dir := physicalTempDir(t)
	destination := filepath.Join(dir, "tree")
	nested := filepath.Join(destination, "nested")
	alias := filepath.Join(dir, "alias")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(alias, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount(nested, alias, "", syscall.MS_BIND, ""); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.ENOSYS) {
			t.Skipf("bind mount unavailable: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Unmount(alias, 0); err != nil {
			t.Errorf("unmount test alias: %v", err)
		}
	})

	source := filepath.Join(nested, "source")
	writeFile(t, source, "keep source")
	writeFile(t, filepath.Join(destination, "original"), "keep extraction")
	archive := filepath.Join(dir, "output")
	writeFile(t, archive, "original archive")
	writeZIP(t, filepath.Join(dir, "input"), "tree/new", "refresh archive")
	configured := filepath.Join(alias, "source")
	project := extractionProject(dir, true)
	project.Downloads["other"] = configuredDownload(configured, "other.zip", false)

	_, err := (Fetcher{}).Fetch(t.Context(), project, "archive", ExplicitPull)
	if err == nil || !strings.Contains(err.Error(), configured) || !strings.Contains(err.Error(), destination) {
		t.Errorf("bind-mounted source conflict = %v", err)
	}
	checkFile(t, archive, "original archive")
	checkFile(t, filepath.Join(destination, "original"), "keep extraction")
	checkFile(t, source, "keep source")
	checkFile(t, configured, "keep source")
}
