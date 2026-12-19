package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

type downloadProgress struct {
	out      io.Writer
	prefix   string
	terminal bool
	last     time.Time
	received int64
	total    int64
}

func startDownloadProgress(out io.Writer, name string, terminal bool) *downloadProgress {
	p := &downloadProgress{
		out:      out,
		prefix:   fmt.Sprintf("Download %q: ", name),
		terminal: terminal,
		total:    -1,
	}
	p.write("starting", false)
	return p
}

func (p *downloadProgress) update(received, total int64) {
	p.received, p.total = received, total
	if !p.terminal || (total > 0 && received >= total) || time.Since(p.last) < time.Second {
		return
	}
	status := fmt.Sprintf("%d bytes", received)
	if total >= 0 {
		percent := 0
		if total > 0 {
			percent = min(99, int(100*(float64(received)/float64(total))))
		}
		status = fmt.Sprintf("%d%%", percent)
	}
	p.write(status, false)
	p.last = time.Now()
}

func (p *downloadProgress) finish(err error) {
	var status string
	switch {
	case errors.Is(err, context.Canceled):
		status = "transfer canceled"
	case err != nil:
		status = "transfer failed"
	case p.total >= 0:
		status = "transfer complete (100%)"
	default:
		status = fmt.Sprintf("transfer complete (%d bytes)", p.received)
	}
	p.write(status, true)
}

func (p *downloadProgress) write(status string, finished bool) {
	if p.terminal {
		prefix := "\r\x1b[2K" + p.prefix
		if finished {
			status += "\n"
		}
		fmt.Fprint(p.out, prefix, status)
		return
	}
	fmt.Fprintln(p.out, p.prefix+status)
}
