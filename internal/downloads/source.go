package downloads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ogobrecht/apc/internal/safepath"
)

const fetchTimeout = 30 * time.Minute

type source struct {
	io.ReadCloser
	size int64
}

func (f Fetcher) openSource(ctx context.Context, path string) (source, error) {
	scheme, _, _ := strings.Cut(path, ":")
	if strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https") {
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
