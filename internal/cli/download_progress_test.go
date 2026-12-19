package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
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
		for _, terminal := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/terminal=%t", tt.name, terminal), func(t *testing.T) {
				var output bytes.Buffer
				p := startDownloadProgress(&output, "my\narchive\x1b", terminal)
				for _, count := range tt.chunks {
					p.lastRedraw = time.Time{}
					p.update(count, tt.total)
					p.update(count, tt.total)
				}
				p.finish(tt.err)
				fmt.Fprintln(&output, "next message")

				const name = `Download "my\narchive\x1b": `
				want := name + "starting\n" + name + tt.outcome + "\n"
				if terminal {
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
