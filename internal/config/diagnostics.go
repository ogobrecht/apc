package config

import (
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func (p *Project) setDiagnosticRedactor(resolver *placeholderResolver, resources []resourcePath) {
	// A resolved path can differ from the interpolated string after filepath
	// normalization. Mask the complete path when its field used a reference.
	for _, resource := range resources {
		if _, referenced := resolver.referencedFields[resource.field]; referenced {
			resolver.referencedValues[resource.path] = struct{}{}
		}
	}
	for name, download := range p.Downloads {
		field := childPath("downloads", name) + ".source"
		if _, referenced := resolver.referencedFields[field]; referenced && filepath.IsAbs(download.Source) {
			resolver.referencedValues[download.Source] = struct{}{}
		}
	}
	p.diagnosticRedactor = newDiagnosticRedactor(resolver.referencedValues)
}

func newDiagnosticRedactor(values map[string]struct{}) *strings.Replacer {
	if len(values) == 0 {
		return nil
	}
	// APC diagnostics can contain either plain strings or Go-quoted values.
	for value := range maps.Clone(values) {
		quoted := strconv.Quote(value)
		values[quoted[1:len(quoted)-1]] = struct{}{}
	}
	keys := slices.Sorted(maps.Keys(values))
	slices.SortStableFunc(keys, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(keys))
	for _, value := range keys {
		pairs = append(pairs, value, "[redacted]")
	}
	return strings.NewReplacer(pairs...)
}

// DiagnosticText removes referenced environment values from APC's human-readable output.
func (p *Project) DiagnosticText(text string) string {
	if p.diagnosticRedactor == nil {
		return text
	}
	return p.diagnosticRedactor.Replace(text)
}

// DiagnosticError redacts the presentation of an error while retaining its cause.
func (p *Project) DiagnosticError(err error) error {
	if err == nil || p.diagnosticRedactor == nil {
		return err
	}
	message := err.Error()
	text := p.DiagnosticText(message)
	if text == message {
		return err
	}
	return diagnosticError{message: text, cause: err}
}

// DiagnosticWriter redacts complete APC-generated messages written to out.
// Use the original writer for streamed child output and machine-readable data.
func (p *Project) DiagnosticWriter(out io.Writer) io.Writer {
	if out == nil || p.diagnosticRedactor == nil {
		return out
	}
	return diagnosticWriter{out: out, project: p}
}

type diagnosticWriter struct {
	out     io.Writer
	project *Project
}

func (w diagnosticWriter) Write(p []byte) (int, error) {
	text := w.project.DiagnosticText(string(p))
	n, err := io.WriteString(w.out, text)
	if err != nil {
		return 0, err
	}
	if n != len(text) {
		return 0, io.ErrShortWrite
	}
	return len(p), nil
}

type diagnosticError struct {
	message string
	cause   error
}

func (e diagnosticError) Error() string { return e.message }
func (e diagnosticError) Unwrap() error { return e.cause }
