package podman

import (
	"io"
	"os"
)

type execTerminal struct {
	in, out *os.File
}

func execTerminalFor(stdin io.Reader, stdout io.Writer) *execTerminal {
	in, inputFile := stdin.(*os.File)
	out, outputFile := stdout.(*os.File)
	if !inputFile || !outputFile || !isExecTerminal(in) || !isExecTerminal(out) {
		return nil
	}
	return &execTerminal{in: in, out: out}
}
