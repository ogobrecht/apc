package cli_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/cli"
	"golang.org/x/sys/unix"
)

func TestLogsTerminalColors(t *testing.T) {
	names := []string{"a", "bb", "c", "d", "e", "f", "g"}
	// Repeat the first selection to exercise color reuse for that Service.
	selected := append([]string{names[0]}, names...)
	const fixture = `if [ "$1:$2:$3:$4" = container:logs:--follow:-- ]; then
    printf 'first\n'
    printf '\033[1mmessage\033[0m\n' >&2
    printf 'last\n'
    exit 0
fi
`
	coloredName := regexp.MustCompile(`^( *)\x1b\[([0-9]+)m\[([a-z]+)\]\x1b\[39m( \| .*)$`)
	for _, mode := range []struct {
		name        string
		stdoutIsTTY bool
		stderrIsTTY bool
	}{
		{name: "both", stdoutIsTTY: true, stderrIsTTY: true},
		{name: "stdout only", stdoutIsTTY: true},
		{name: "stderr only", stderrIsTTY: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			dir := setupLogsProject(t, names, fixture)
			args := []string{"logs", "--follow", "--config", filepath.Join(dir, "project.toml")}
			cmd := cli.NewRootCommand("dev")
			cmd.SetArgs(append(args, selected...))
			stdout, readStdout := logOutput(t, mode.stdoutIsTTY)
			stderr, readStderr := logOutput(t, mode.stderrIsTTY)
			cmd.SetOut(stdout)
			cmd.SetErr(stderr)
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatal(err)
			}

			colors := make(map[string]string)
			for _, stream := range []struct {
				name     string
				output   string
				terminal bool
				messages []string
			}{
				{"stdout", readStdout(), mode.stdoutIsTTY, []string{"first", "last"}},
				{"stderr", readStderr(), mode.stderrIsTTY, []string{"\x1b[1mmessage\x1b[0m"}},
			} {
				lines := strings.Split(strings.TrimSuffix(stream.output, "\n"), "\n")
				if stream.terminal {
					for i, line := range lines {
						match := coloredName.FindStringSubmatch(line)
						if match == nil {
							t.Fatalf("%s has a malformed colored prefix: %q", stream.name, line)
						}
						padding, color, name, suffix := match[1], match[2], match[3], match[4]
						if prior, ok := colors[name]; ok && prior != color {
							t.Errorf("Service %q changed color from %s to %s", name, prior, color)
						}
						colors[name] = color
						lines[i] = padding + "[" + name + "]" + suffix
					}
				}
				var want []string
				for _, name := range selected {
					for _, message := range stream.messages {
						want = append(want, fmt.Sprintf("%4s | %s", "["+name+"]", message))
					}
				}
				slices.Sort(lines)
				slices.Sort(want)
				if !slices.Equal(lines, want) {
					t.Errorf("%s = %q, want %q", stream.name, lines, want)
				}
			}

			distinct := make(map[string]bool)
			for _, name := range names[:6] {
				distinct[colors[name]] = true
			}
			if len(distinct) != 6 || !distinct[colors["g"]] {
				t.Errorf("first six Services should have distinct colors and the seventh should reuse one, got %v", colors)
			}
		})
	}
}

func logOutput(t *testing.T, terminal bool) (io.Writer, func() string) {
	t.Helper()
	if !terminal {
		var output bytes.Buffer
		return &output, output.String
	}

	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("PTY unavailable: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock PTY slave: %v", err)
	}
	number, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("get PTY number: %v", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { slave.Close() })
	return slave, func() string {
		if err := slave.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(master)
		// Linux returns EIO after all slave handles are closed and output is drained.
		if err != nil && !errors.Is(err, unix.EIO) {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(data), "\r\n", "\n")
	}
}
