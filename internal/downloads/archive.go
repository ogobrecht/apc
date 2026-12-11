package downloads

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// expandArchive writes only regular files and directories into an empty stage.
func expandArchive(ctx context.Context, file *os.File, size int64, stage *os.Root) error {
	var magic [2]byte
	n, err := file.ReadAt(magic[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	output := archiveOutput{ctx: ctx, root: stage, dirs: make(map[string]bool)}
	if n == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		return output.tarGzip(io.NewSectionReader(file, 0, size))
	}
	err = output.zip(file, size)
	if errors.Is(err, zip.ErrFormat) {
		return fmt.Errorf("unrecognized archive format (expected ZIP or gzip-compressed tar): %w", err)
	}
	return err
}

type archiveOutput struct {
	ctx  context.Context
	root *os.Root
	// False denotes a directory already created for an earlier child entry.
	dirs map[string]bool
}

func (a archiveOutput) zip(file io.ReaderAt, size int64) error {
	reader, err := zip.NewReader(file, size)
	if err != nil {
		return err
	}
	for _, entry := range reader.File {
		mode := entry.Mode()
		switch mode.Type() {
		case os.ModeDir:
			if entry.UncompressedSize64 != 0 {
				return fmt.Errorf("archive directory %q contains data", entry.Name)
			}
			err = a.add(entry.Name, mode, nil)
		case 0:
			input, openErr := entry.Open()
			if openErr != nil {
				return fmt.Errorf("open archive entry %q: %w", entry.Name, openErr)
			}
			err = errors.Join(a.add(entry.Name, mode, input), input.Close())
		default:
			return fmt.Errorf("unsupported archive entry type for %q", entry.Name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (a archiveOutput) tarGzip(input io.Reader) error {
	gzipReader, err := gzip.NewReader(contextReader{a.ctx, input})
	if err != nil {
		return err
	}
	defer gzipReader.Close()
	buffered := bufio.NewReader(gzipReader)
	if _, err := buffered.Peek(512); err != nil {
		return fmt.Errorf("read first tar block: %w", err)
	}
	reader := tar.NewReader(buffered)
	for {
		entry, err := reader.Next()
		if errors.Is(err, io.EOF) {
			// Consume tar padding and verify the gzip checksum, even when
			// tar sees the end markers before gzip reaches its trailer.
			_, err := io.Copy(tarPadding{}, buffered)
			return err
		}
		if err != nil {
			return err
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			if entry.Size != 0 {
				return fmt.Errorf("archive directory %q contains data", entry.Name)
			}
			err = a.add(entry.Name, os.ModeDir, nil)
		case tar.TypeReg:
			for key := range entry.PAXRecords {
				if strings.HasPrefix(key, "GNU.sparse.") {
					return fmt.Errorf("unsupported sparse archive entry %q", entry.Name)
				}
			}
			err = a.add(entry.Name, os.FileMode(entry.Mode).Perm(), reader)
		default:
			return fmt.Errorf("unsupported archive entry type for %q", entry.Name)
		}
		if err != nil {
			return err
		}
	}
}

type tarPadding struct{}

func (tarPadding) Write(p []byte) (int, error) {
	for i, b := range p {
		if b != 0 {
			return i, errors.New("unexpected data after end of tar archive")
		}
	}
	return len(p), nil
}

func (a archiveOutput) add(name string, mode os.FileMode, input io.Reader) error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	path, err := localizeArchivePath(name, mode.IsDir())
	if err != nil {
		return err
	}
	if path == "." {
		return nil // An explicit root entry represents the stage itself.
	}
	if err := a.mkdir(filepath.Dir(path), false); err != nil {
		return fmt.Errorf("prepare archive entry %q: %w", name, err)
	}
	if mode.IsDir() {
		if err := a.mkdir(path, true); err != nil {
			return fmt.Errorf("create archive entry %q: %w", name, err)
		}
		return nil
	}
	file, err := a.root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644|mode.Perm()&0o111)
	if err != nil {
		return fmt.Errorf("create archive entry %q: %w", name, err)
	}
	_, copyErr := io.Copy(file, contextReader{a.ctx, input})
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return fmt.Errorf("write archive entry %q: %w", name, err)
	}
	return nil
}

func localizeArchivePath(archiveName string, directory bool) (string, error) {
	name := archiveName
	for strings.HasPrefix(name, "./") && name != "./" {
		name = strings.TrimPrefix(name, "./")
	}
	if directory {
		name = strings.TrimSuffix(name, "/")
		if name == "." {
			return ".", nil
		}
	}
	path, err := filepath.Localize(name)
	if err != nil || name == "." || strings.ContainsAny(name, "\\:\x00") {
		return "", fmt.Errorf("unsafe archive entry %q", archiveName)
	}
	if runtime.GOOS == "windows" {
		for component := range strings.SplitSeq(name, "/") {
			if strings.TrimRight(component, ". ") != component {
				return "", fmt.Errorf("unsafe archive entry %q", archiveName)
			}
		}
	}
	return path, nil
}

func (a archiveOutput) mkdir(path string, explicit bool) error {
	if path == "." {
		return nil
	}
	if previous, ok := a.dirs[path]; ok {
		if previous && explicit {
			return fs.ErrExist
		}
		a.dirs[path] = previous || explicit
		return nil
	}
	if err := a.mkdir(filepath.Dir(path), false); err != nil {
		return err
	}
	// Exclusive mkdir rejects different archive spellings that alias an
	// existing file or directory on the destination filesystem.
	if err := a.root.Mkdir(path, 0o755); err != nil {
		return err
	}
	a.dirs[path] = explicit
	return nil
}
