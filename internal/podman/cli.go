// Package podman provides adapters for the Podman CLI and API.
package podman

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// CLI runs Podman on the selected connection. Its zero value uses podman from PATH.
type CLI struct {
	command func(context.Context, ...string) *exec.Cmd
}

func (cli CLI) run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := cli.newCommand(ctx, args...)
	output, err := cmd.Output()
	if err == nil {
		return output, nil
	}
	// An interrupted process can return an exit error. Preserve the context error for callers.
	if contextErr := ctx.Err(); contextErr != nil {
		err = contextErr
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
			return nil, fmt.Errorf("podman %q: %w: %s", args, err, stderr)
		}
	}
	return nil, fmt.Errorf("podman %q: %w", args, err)
}

func (cli CLI) newCommand(ctx context.Context, args ...string) *exec.Cmd {
	var cmd *exec.Cmd
	if cli.command == nil {
		cmd = exec.CommandContext(ctx, "podman", args...)
	} else {
		cmd = cli.command(ctx, args...)
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}
