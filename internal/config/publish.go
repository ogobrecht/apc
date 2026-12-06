package config

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func checkExportAlias(path string, source os.FileInfo) error {
	info, err := os.Stat(path)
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

func publishJSON(ctx context.Context, path string, raw map[string]any, source os.FileInfo, rename func(string, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	staged := filepath.Join(filepath.Dir(path), ".apc-json-"+rand.Text())
	file, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	defer os.Remove(staged)

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := errors.Join(encoder.Encode(raw), file.Close()); err != nil {
		return fmt.Errorf("stage JSON: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkExportAlias(path, source); err != nil {
		return err
	}
	return rename(staged, path)
}
