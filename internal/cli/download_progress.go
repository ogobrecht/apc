package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/ogobrecht/apc/internal/downloads"
)

func reportDownloadProgress(out io.Writer, name string) downloads.TransferProgress {
	terminal, restore := terminalColor(out)
	var columns func() int
	if file, ok := out.(*os.File); terminal && ok {
		columns = func() int {
			width, _, _ := term.GetSize(file.Fd())
			return width
		}
	}
	progress := startDownloadProgress(out, name, columns)
	return downloads.TransferProgress{
		Update: progress.update,
		Finish: func(err error) {
			defer restore()
			progress.finish(err)
		},
	}
}

type downloadProgress struct {
	out        io.Writer
	quotedName string
	columns    func() int
	width      int
	lastRedraw time.Time
	received   int64
	total      int64
}

func startDownloadProgress(out io.Writer, name string, columns func() int) *downloadProgress {
	p := &downloadProgress{
		out:        out,
		quotedName: strconv.Quote(name),
		columns:    columns,
		total:      -1,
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
	const separator = ": "
	line := "Download " + p.quotedName + separator + status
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
		line = compactDownloadLine(p.quotedName, status, compact, limit)
	}
	if finished {
		line += "\n"
	}
	fmt.Fprint(p.out, "\r\x1b[2K", line)
}

func compactDownloadLine(quotedName, status, compactStatus string, limit int) string {
	const separator = ": "
	// Status text is ASCII. Leave room for the separator and at least one column of the name.
	if len(status)+len(separator)+1 > limit {
		status = compactStatus
	}
	nameWidth := limit - len(status) - len(separator)
	if nameWidth <= 0 {
		return ansi.Truncate(status, limit, "")
	}
	tail := ""
	if nameWidth > len("...") {
		tail = "..."
	}
	name := ansi.Truncate(quotedName[1:len(quotedName)-1], nameWidth, tail)
	if name == "" {
		return status
	}
	return name + separator + status
}
