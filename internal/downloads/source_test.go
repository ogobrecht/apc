package downloads

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func onTransferBytes(update func(received, total int64)) func(string) TransferProgress {
	return func(string) TransferProgress {
		return TransferProgress{Update: func(received, total int64) {
			if received > 0 {
				update(received, total)
			}
		}}
	}
}

func TestRemoteFetchAndSafeRetry(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			dir := physicalTempDir(t)
			project := testProject(dir, scheme+"://example.test/archive", true)
			target := filepath.Join(dir, "output")
			var (
				body   = "original"
				length = int64(len(body))
				status = http.StatusOK
				warned bool
				total  int64
			)
			fetcher := Fetcher{
				Client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
					if request.Method != http.MethodGet || request.URL.String() != scheme+"://example.test/archive" {
						t.Fatalf("unexpected request %s %s", request.Method, request.URL)
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), ContentLength: length}, nil
				})},
				Warn: func(path string) {
					if path != target {
						t.Fatalf("warning for %q, want %q", path, target)
					}
					checkFile(t, path, "original")
					warned = true
				},
				Progress: onTransferBytes(func(received, expected int64) {
					if expected != length {
						t.Fatalf("reported length %d, want %d", expected, length)
					}
					total = received
				}),
			}
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
				t.Fatal(err)
			}
			if warned || total != length {
				t.Fatalf("initial transfer warned=%t received=%d", warned, total)
			}
			body = "broken"
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err == nil {
				t.Fatal("truncated source was published")
			}
			checkFile(t, target, "original")
			status = http.StatusNotFound
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err == nil {
				t.Fatal("failed HTTP status was published")
			}
			checkFile(t, target, "original")
			status = http.StatusOK
			body, length = "retry", -1
			if _, err := fetcher.Fetch(t.Context(), project, "archive", ExplicitPull); err != nil {
				t.Fatal(err)
			}
			if !warned {
				t.Fatal("overwrite warning was not reported")
			}
			checkFile(t, target, "retry")
		})
	}
}

func TestCancelTransferLeavesNoPartialTarget(t *testing.T) {
	dir := physicalTempDir(t)
	project := testProject(dir, "https://example.test/slow", true)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	cause := errors.New("interrupt signal received")
	var received int64
	var transferErr error
	fetcher := Fetcher{
		Client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK, ContentLength: -1,
				Body: io.NopCloser(io.MultiReader(strings.NewReader("partial"), cancelOnRead{
					cancel: func() { cancel(cause) },
					ctx:    request.Context(),
				})),
			}, nil
		})},
		Progress: func(name string) TransferProgress {
			if name != "archive" {
				t.Errorf("transfer name = %q, want archive", name)
			}
			return TransferProgress{
				Update: func(count, _ int64) { received = count },
				Finish: func(err error) { transferErr = err },
			}
		},
	}
	if _, err := fetcher.Fetch(ctx, project, "archive", ExplicitPull); !errors.Is(err, cause) {
		t.Fatalf("cancelled fetch = %v", err)
	}
	if received != int64(len("partial")) {
		t.Errorf("received %d bytes before cancellation", received)
	}
	if !errors.Is(transferErr, context.Canceled) {
		t.Errorf("transfer outcome = %v, want cancellation", transferErr)
	}
	if _, err := os.Lstat(filepath.Join(dir, "output")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial target was published: %v", err)
	}
	stages, err := filepath.Glob(filepath.Join(dir, ".apc-download-*"))
	if err != nil || len(stages) != 0 {
		t.Fatalf("staging files after cancellation = %v, %v", stages, err)
	}
	writeFile(t, filepath.Join(dir, "input"), "retry")
	if _, err := (Fetcher{}).Fetch(t.Context(), testProject(dir, "input", true), "archive", Startup); err != nil {
		t.Fatal(err)
	}
	checkFile(t, filepath.Join(dir, "output"), "retry")
}

type cancelOnRead struct {
	cancel func()
	ctx    context.Context
}

func (r cancelOnRead) Read([]byte) (int, error) {
	r.cancel()
	return 0, context.Cause(r.ctx)
}

func TestLocalRefreshOpensSourceBeforeReplacement(t *testing.T) {
	dir := physicalTempDir(t)
	target := filepath.Join(dir, "output")
	writeFile(t, filepath.Join(dir, "input"), "original")
	fetcher := Fetcher{}
	if _, err := fetcher.Fetch(t.Context(), testProject(dir, "input", true), "archive", ExplicitPull); err != nil {
		t.Fatal(err)
	}
	if _, err := fetcher.Fetch(t.Context(), testProject(dir, "missing", true), "archive", ExplicitPull); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source = %v", err)
	}
	checkFile(t, target, "original")
	fetcher.Warn = func(path string) { checkFile(t, path, "original") }
	result, err := fetcher.Fetch(t.Context(), testProject(dir, "output", true), "archive", ExplicitPull)
	if err != nil || !result.Fetched {
		t.Fatalf("source and target at the same path = %+v, %v", result, err)
	}
	checkFile(t, target, "original")
}

func TestProtectLocalSourcesMatchesDescendantIdentity(t *testing.T) {
	dir := physicalTempDir(t)
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	destination := filepath.Join(dir, "tree")
	nested := filepath.Join(destination, "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(nested, "source"), "keep source")
	tree, err := snapshotBackup(t.Context(), parent, "tree")
	if err != nil {
		t.Fatal(err)
	}

	// Give the recorded descendant a path that skips the extraction root,
	// as a bind mount would, without requiring permission to mount.
	alias := filepath.Join(dir, "alias")
	if err := os.Rename(nested, alias); err != nil {
		t.Fatal(err)
	}
	configured := filepath.Join(alias, "source")
	project := testProject(dir, configured, true)
	err = protectLocalSources(project, destination, tree.appendDirectoryInfos(nil))
	if err == nil || !strings.Contains(err.Error(), configured) || !strings.Contains(err.Error(), destination) {
		t.Fatalf("descendant source conflict = %v", err)
	}
	checkFile(t, configured, "keep source")
}
