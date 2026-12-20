package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

// ServiceLogger verifies containers and streams their logs from the selected backend.
type ServiceLogger interface {
	ServiceInspector
	ContainerLogs(ctx context.Context, id string, follow bool, stdout, stderr io.Writer) error
}

// LogOptions controls following and rendering the selected Service logs.
type LogOptions struct {
	Follow         bool
	Stdout, Stderr io.Writer
	// StyleName styles a bracketed Service name. The index follows the order
	// of first occurrence among verified Services and is shared by both streams.
	StyleName func(bracketedName string, serviceIndex int, stderr bool) string
	Skipped   func(name string)
}

// LogProjectServices verifies the full selection before starting any log streams.
func LogProjectServices(ctx context.Context, adapter ServiceLogger, project *config.Project, names []string, options LogOptions) error {
	selected, skipped, err := selectServices(ctx, adapter, project, names)
	if options.Follow && FollowInterrupted(ctx, err) {
		return nil
	}
	for _, name := range skipped {
		options.Skipped(name)
	}
	if err != nil {
		return err
	}

	nameWidth := 0
	serviceIndices := make(map[string]int, len(selected))
	for _, target := range selected {
		nameWidth = max(nameWidth, len(target.name))
		if _, seen := serviceIndices[target.name]; !seen {
			serviceIndices[target.name] = len(serviceIndices)
		}
	}

	streamsCtx, stopStreams := context.WithCancel(ctx)
	defer stopStreams()
	var streams sync.WaitGroup
	var outputMu sync.Mutex
	failures := make([]error, len(selected))
	const separator = " | "
	for i, target := range selected {
		serviceIndex := serviceIndices[target.name]
		padding := strings.Repeat(" ", nameWidth-len(target.name))
		bracketedName := "[" + target.name + "]"
		suffix := padding + separator
		stdoutPrefix := options.StyleName(bracketedName, serviceIndex, false) + suffix
		stderrPrefix := options.StyleName(bracketedName, serviceIndex, true) + suffix
		processCtx, stopProcess := context.WithCancel(streamsCtx)
		stdout := logLineWriter{out: options.Stdout, mu: &outputMu, prefix: stdoutPrefix, stopProcess: stopProcess}
		stderr := logLineWriter{out: options.Stderr, mu: &outputMu, prefix: stderrPrefix, stopProcess: stopProcess}
		streams.Go(func() {
			defer stopProcess()
			err := adapter.ContainerLogs(processCtx, target.container.ID, options.Follow, &stdout, &stderr)
			writeErr := errors.Join(stdout.finish(), stderr.finish())
			switch {
			case writeErr != nil:
				err = fmt.Errorf("write log output: %w", writeErr)
			case err == nil:
				return
			case options.Follow && FollowInterrupted(ctx, err):
				return
			case streamsCtx.Err() != nil && ctx.Err() == nil && onlyCanceled(err):
				// A sibling's failure already explains cancellation of this stream.
				return
			}
			failures[i] = fmt.Errorf("logs for service %q: %w", target.name, err)
			stopStreams()
		})
	}
	streams.Wait()
	return errors.Join(failures...)
}

// FollowInterrupted reports whether Ctrl+C ended follow mode without a
// separate failure.
func FollowInterrupted(ctx context.Context, err error) bool {
	return podman.Interrupted(ctx) && (err == nil || onlyCanceled(err))
}

// Selection can join a genuine inspection failure with a later cancellation.
func onlyCanceled(err error) bool {
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		errs := wrapped.Unwrap()
		if len(errs) == 0 {
			return false
		}
		for _, cause := range errs {
			if !onlyCanceled(cause) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return onlyCanceled(wrapped.Unwrap())
	default:
		return errors.Is(err, context.Canceled)
	}
}

// Each Podman stream can split a line across writes. Buffer until a complete
// line is available so concurrent streams cannot splice their output together.
type logLineWriter struct {
	out         io.Writer
	mu          *sync.Mutex
	prefix      string
	stopProcess context.CancelFunc
	line        bytes.Buffer
	err         error
}

func (w *logLineWriter) Write(data []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	remaining := data
	for len(remaining) > 0 {
		if w.line.Len() == 0 {
			w.line.WriteString(w.prefix)
		}
		newline := bytes.IndexByte(remaining, '\n')
		if newline < 0 {
			w.line.Write(remaining)
			break
		}
		w.line.Write(remaining[:newline+1])
		if err := w.flush(); err != nil {
			// A follow process can keep running after its output writer fails.
			w.stopProcess()
			return len(data) - len(remaining), err
		}
		remaining = remaining[newline+1:]
	}
	return len(data), nil
}

func (w *logLineWriter) finish() error {
	if w.err == nil && w.line.Len() > 0 {
		w.line.WriteByte('\n')
		return w.flush()
	}
	return w.err
}

func (w *logLineWriter) flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, w.err = w.line.WriteTo(w.out)
	return w.err
}
