package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/charmbracelet/x/ansi"
)

type downloadProgress struct {
	out        io.Writer
	name       string
	columns    func() int
	width      int
	lastRedraw time.Time
	received   int64
	total      int64
}

func startDownloadProgress(out io.Writer, name string, columns func() int) *downloadProgress {
	p := &downloadProgress{
		out:     out,
		name:    strconv.Quote(name),
		columns: columns,
		total:   -1,
	}
	p.write("starting", "starting", false)
	return p
}

func (p *downloadProgress) update(received, total int64) {
	p.received, p.total = received, total
	if p.columns == nil || (total > 0 && received >= total) || time.Since(p.lastRedraw) < time.Second {
		return
	}
	var status string
	switch {
	case total < 0:
		status = fmt.Sprintf("%d bytes", received)
	case total == 0:
		status = "0%"
	default:
		// Cap rounding at 99% until staging succeeds.
		percent := min(99, int(100*(float64(received)/float64(total))))
		status = fmt.Sprintf("%d%%", percent)
	}
	p.write(status, status, false)
	p.lastRedraw = time.Now()
}

func (p *downloadProgress) finish(err error) {
	var status, compact string
	switch {
	case errors.Is(err, context.Canceled):
		status, compact = "transfer canceled", "canceled"
	case err != nil:
		status, compact = "transfer failed", "failed"
	case p.total >= 0:
		status, compact = "transfer complete (100%)", "100%"
	default:
		compact = fmt.Sprintf("%d bytes", p.received)
		status = "transfer complete (" + compact + ")"
	}
	p.write(status, compact, true)
}

func (p *downloadProgress) write(status, compact string, finished bool) {
	line := "Download " + p.name + ": " + status
	if p.columns != nil {
		if width := p.columns(); width > 0 {
			p.width = width
		}
		// Without an initial size, use plain output for the whole transfer.
		if p.width == 0 {
			p.columns = nil
		}
	}
	if p.columns == nil {
		fmt.Fprintln(p.out, line)
		return
	}
	// Leave the rightmost column free to avoid automatic wrapping.
	if limit := p.width - 1; ansi.StringWidth(line) > limit {
		const separator = ": "
		if len(status)+len(separator)+1 > limit {
			status = compact
		}
		line = ansi.Truncate(status, limit, "")
		if nameWidth := limit - len(status) - len(separator); nameWidth > 0 {
			tail := ""
			if nameWidth > len("...") {
				tail = "..."
			}
			name := ansi.Truncate(p.name[1:len(p.name)-1], nameWidth, tail)
			if name != "" {
				line = name + separator + status
			}
		}
	}
	if finished {
		line += "\n"
	}
	fmt.Fprint(p.out, "\r\x1b[2K", line)
}
