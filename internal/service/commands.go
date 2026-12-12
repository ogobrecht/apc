package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/ogobrecht/apc/internal/config"
)

// CommandStreams are the standard streams inherited by a custom command.
type CommandStreams struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// RunCustomCommand executes a validated custom command from the project directory.
func RunCustomCommand(ctx context.Context, directory, name string, command config.Command, args []string, streams CommandStreams) error {
	if command.Service != nil || command.Client != nil {
		return fmt.Errorf("custom command %q: container execution is unavailable", name)
	}

	argv := slices.Concat(command.Command, args)
	process := exec.CommandContext(ctx, argv[0], argv[1:]...)
	process.Dir = directory
	// Inherit the environment as-is, including PWD if it is set.
	process.Env = os.Environ()
	process.Stdin, process.Stdout, process.Stderr = streams.Stdin, streams.Stdout, streams.Stderr
	process.WaitDelay = 2 * time.Second
	err := process.Run()
	if err == nil {
		return nil
	}
	// ExitCode returns -1 if the process never started or was terminated by a signal.
	if ctxErr := ctx.Err(); ctxErr != nil && process.ProcessState.ExitCode() < 0 {
		err = ctxErr
	}
	return fmt.Errorf("run custom command %q: %w", name, err)
}
