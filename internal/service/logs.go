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
	// StyleName styles the bracketed Service name using its invocation-wide index.
	StyleName func(bracketedName string, index int, stderr bool) string
	Skipped   func(name string)
}

// LogProjectServices verifies the full selection before starting any log streams.
func LogProjectServices(ctx context.Context, adapter ServiceLogger, project *config.Project, names []string, options LogOptions) error {
	selected, skipped, err := selectServices(ctx, adapter, project, names)
	for _, name := range skipped {
		options.Skipped(name)
	}
	if err != nil {
		return err
	}

	width := 0
	for _, target := range selected {
		width = max(width, len(target.name))
	}

	streamsCtx, stopStreams := context.WithCancel(ctx)
	defer stopStreams()
	var streams sync.WaitGroup
	var outputMu sync.Mutex
	failures := make([]error, len(selected))
	nameIndices := make(map[string]int, len(selected))
	for i, target := range selected {
		index, seen := nameIndices[target.name]
		if !seen {
			index = len(nameIndices)
			nameIndices[target.name] = index
		}
		padding := strings.Repeat(" ", width-len(target.name))
		bracketedName := "[" + target.name + "]"
		stdoutPrefix := padding + options.StyleName(bracketedName, index, false) + " | "
		stderrPrefix := padding + options.StyleName(bracketedName, index, true) + " | "
		processCtx, stopProcess := context.WithCancel(streamsCtx)
		stdout := logLineWriter{out: options.Stdout, mu: &outputMu, prefix: stdoutPrefix, stopProcess: stopProcess}
		stderr := logLineWriter{out: options.Stderr, mu: &outputMu, prefix: stderrPrefix, stopProcess: stopProcess}
		streams.Go(func() {
			defer stopProcess()
			err := adapter.ContainerLogs(processCtx, target.container.ID, options.Follow, &stdout, &stderr)
			if writeErr := errors.Join(stdout.finish(), stderr.finish()); writeErr != nil {
				err = fmt.Errorf("write log output: %w", writeErr)
			}
			if err == nil {
				return
			}
			// A sibling's failure already explains cancellation of this stream.
			if errors.Is(err, context.Canceled) && streamsCtx.Err() != nil && ctx.Err() == nil {
				return
			}
			failures[i] = fmt.Errorf("logs for service %q: %w", target.name, err)
			stopStreams()
		})
	}
	streams.Wait()
	return errors.Join(failures...)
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
