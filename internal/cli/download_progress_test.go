package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestDownloadProgress(t *testing.T) {
	tests := []struct {
		name    string
		total   int64
		chunks  []int64
		updates []string
		err     error
		outcome string
	}{
		{name: "known", total: 40, chunks: []int64{0, 10, 30, 40}, updates: []string{"0%", "25%", "75%"}, outcome: "transfer complete (100%)"},
		{name: "empty", total: 0, chunks: []int64{0}, updates: []string{"0%"}, outcome: "transfer complete (100%)"},
		{name: "unknown", total: -1, chunks: []int64{0, 128}, updates: []string{"0 bytes", "128 bytes"}, outcome: "transfer complete (128 bytes)"},
		{name: "failure", total: 40, chunks: []int64{10}, updates: []string{"25%"}, err: errors.New("read error"), outcome: "transfer failed"},
		{name: "cancellation", total: -1, chunks: []int64{5}, updates: []string{"5 bytes"}, err: fmt.Errorf("read: %w", context.Canceled), outcome: "transfer canceled"},
	}
	for _, tt := range tests {
		for _, width := range []int{80, 0, -1} {
			t.Run(fmt.Sprintf("%s/width=%d", tt.name, width), func(t *testing.T) {
				var output bytes.Buffer
				var columns func() int
				if width >= 0 {
					columns = func() int { return width }
				}
				p := startDownloadProgress(&output, "my\narchive\x1b", columns)
				for _, count := range tt.chunks {
					p.lastRedraw = time.Time{}
					p.update(count, tt.total)
					p.update(count, tt.total)
				}
				p.finish(tt.err)
				fmt.Fprintln(&output, "next message")

				const name = `Download "my\narchive\x1b": `
				want := name + "starting\n" + name + tt.outcome + "\n"
				if width > 0 {
					const clear = "\r\x1b[2K"
					frames := append([]string{"starting"}, tt.updates...)
					frames = append(frames, tt.outcome)
					want = clear + name + strings.Join(frames, clear+name) + "\n"
				}
				want += "next message\n"
				if got := output.String(); got != want {
					t.Errorf("stderr = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestDownloadProgressFitsTerminal(t *testing.T) {
	const redraw = "\r\x1b[2K"
	for _, tt := range []struct {
		name, prefix string
	}{
		{name: "download-with-a-configured-name-longer-than-the-terminal-width", prefix: "do"},
		{name: strings.Repeat("資料", 10), prefix: "資"},
	} {
		t.Run(tt.prefix, func(t *testing.T) {
			var output bytes.Buffer
			columns := 40
			p := startDownloadProgress(&output, tt.name, func() int { return columns })
			p.update(1, 4)
			columns = 12
			p.finish(nil)
			fmt.Fprintln(&output, "next")

			frames := strings.Split(output.String(), redraw)
			if len(frames) != 4 || frames[0] != "" {
				t.Fatalf("unexpected redraws: %q", output.String())
			}
			for i, want := range []struct {
				columns int
				suffix  string
			}{
				{40, "starting"},
				{40, "25%"},
				{12, "100%\nnext\n"},
			} {
				frame := frames[i+1]
				line, _, _ := strings.Cut(frame, "\n")
				if width := ansi.StringWidth(line); width >= want.columns {
					t.Errorf("frame %q occupies %d of %d columns", line, width, want.columns)
				}
				if !strings.HasPrefix(frame, tt.prefix) || !strings.HasSuffix(frame, want.suffix) {
					t.Errorf("frame %q must start with %q and end with %q", frame, tt.prefix, want.suffix)
				}
			}
		})
	}
}

func TestDownloadProgressKeepsLastTerminalWidth(t *testing.T) {
	var output bytes.Buffer
	columns := 10
	p := startDownloadProgress(&output, "資料", func() int { return columns })
	columns = 0
	p.finish(errors.New("open source"))

	// Nine columns fit the compact outcome and separator with one column
	// left for the two-column first character of the name.
	const want = "\r\x1b[2Kstarting\r\x1b[2Kfailed\n"
	if got := output.String(); got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}
