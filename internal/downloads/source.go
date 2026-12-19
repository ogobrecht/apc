package downloads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/safepath"
)

const fetchTimeout = 30 * time.Minute

type source struct {
	io.ReadCloser
	size int64
}

func (f Fetcher) openSource(ctx context.Context, path string) (source, error) {
	if isHTTPSource(path) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			return source{}, errors.New("invalid HTTP request")
		}
		client := f.Client
		if client == nil {
			client = &http.Client{}
		}
		response, err := client.Do(request)
		if err != nil {
			// Redirect errors can include URLs or Location headers with secrets.
			if ctx.Err() != nil {
				return source{}, ctx.Err()
			}
			var requestErr *url.Error
			if errors.As(err, &requestErr) {
				var networkErr *net.OpError
				if errors.As(requestErr.Err, &networkErr) {
					return source{}, networkErr
				}
				return source{}, errors.New("HTTP request failed")
			}
			return source{}, err
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 || response.StatusCode == http.StatusPartialContent {
			response.Body.Close()
			return source{}, fmt.Errorf("HTTP status %d", response.StatusCode)
		}
		return source{response.Body, response.ContentLength}, nil
	}

	entry, err := os.Stat(path)
	if err != nil {
		return source{}, err
	}
	if !entry.Mode().IsRegular() {
		return source{}, errors.New("expected a regular local source file")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|safepath.Nonblock, 0)
	if err != nil {
		return source{}, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, entry) {
		file.Close()
		return source{}, errors.Join(errors.New("local source changed while opening"), err)
	}
	return source{file, info.Size()}, nil
}

func isHTTPSource(path string) bool {
	scheme, _, _ := strings.Cut(path, ":")
	return strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https")
}

func protectLocalSources(project *config.Project, destination string, directories []os.FileInfo) error {
	for _, name := range slices.Sorted(maps.Keys(project.Downloads)) {
		path, err := config.ResolveDownloadSource(project.Directory, project.Downloads[name].Source)
		if err != nil {
			return fmt.Errorf("download %q source: %w", name, err)
		}
		if isHTTPSource(path) {
			continue
		}
		traverses, err := sourceTraversesDirectory(path, directories)
		if err != nil {
			return fmt.Errorf("check local source %q for download %q: %w", path, name, err)
		}
		if traverses {
			return fmt.Errorf("replacing extraction destination %q would remove local source %q for download %q", destination, path, name)
		}
	}
	return nil
}

// Compare directory identities at each hop. A bind mount can expose a
// descendant directly, and a symlink can point back out of the extraction.
func sourceTraversesDirectory(path string, directories []os.FileInfo) (bool, error) {
	if !filepath.IsAbs(path) {
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return false, err
		}
	}
	volume := filepath.VolumeName(path)
	parent := volume + string(filepath.Separator)
	components := sourceComponents(path[len(volume):])
	links := 0
	for len(components) > 0 {
		component := components[0]
		components = components[1:]
		if component == ".." {
			parent = filepath.Dir(parent)
			continue
		}
		current := filepath.Join(parent, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.IsDir() && slices.ContainsFunc(directories, func(directory os.FileInfo) bool {
			return os.SameFile(info, directory)
		}) {
			return true, nil
		}
		if info.Mode()&os.ModeSymlink == 0 {
			parent = current
			continue
		}
		links++
		if links > 255 {
			return false, errors.New("too many symbolic links")
		}
		target, err := os.Readlink(current)
		if err != nil {
			return false, err
		}
		targetVolume := filepath.VolumeName(target)
		if filepath.IsAbs(target) {
			parent = targetVolume + string(filepath.Separator)
		} else if len(target) > 0 && os.IsPathSeparator(target[0]) {
			parent = filepath.VolumeName(parent) + string(filepath.Separator)
		}
		components = append(sourceComponents(target[len(targetVolume):]), components...)
	}
	return false, nil
}

func sourceComponents(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool {
		return r < 128 && os.IsPathSeparator(uint8(r))
	})
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buffer)
}

type progressWriter struct {
	report func(received, total int64)
	total  int64
	count  int64
	last   time.Time
}

func (w *progressWriter) Write(data []byte) (int, error) {
	w.count += int64(len(data))
	if w.report != nil && time.Since(w.last) >= time.Second {
		w.report(w.count, w.total)
		w.last = time.Now()
	}
	return len(data), nil
}
