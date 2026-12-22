package config

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ogobrecht/apc/internal/projectstate"
)

func checkExportAlias(dir *os.Root, source os.FileInfo) error {
	// Stat by the full name to detect a symlink to the source even when it
	// points outside the managed directory. Writes use the directory handle.
	info, err := os.Stat(filepath.Join(dir.Name(), exportName))
	switch {
	case errors.Is(err, os.ErrNotExist):
		// A dangling link does not identify the source. Publication renames
		// over the directory entry, so it never writes through the link.
		return nil
	case err != nil:
		return err
	case os.SameFile(info, source):
		return errors.New("export aliases the selected configuration file")
	default:
		return nil
	}
}

func publishJSON(ctx context.Context, project, dir *os.Root, raw map[string]any, source os.FileInfo, rename func(*os.Root, string, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	staged := ".apc-json-" + rand.Text()
	file, err := dir.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	defer dir.Remove(staged)

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := errors.Join(encoder.Encode(raw), file.Close()); err != nil {
		return fmt.Errorf("stage JSON: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkExportAlias(dir, source); err != nil {
		return err
	}
	if err := projectstate.CheckDirectory(project, dir); err != nil {
		return err
	}
	return rename(dir, staged, exportName)
}
