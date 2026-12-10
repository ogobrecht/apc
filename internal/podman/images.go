// Package podman provides adapters for the Podman CLI.
package podman

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// PullPolicy selects when Podman fetches an image.
type PullPolicy string

const (
	// PullAlways refreshes an image even if it is already present.
	PullAlways PullPolicy = "always"
	// PullMissing fetches an image only if it is absent from local storage.
	PullMissing PullPolicy = "missing"
)

// podmanImageMissingExitCode is the exit status from podman image exists when the image is absent.
const podmanImageMissingExitCode = 1

// CLI runs Podman on the selected connection. Its zero value uses podman from PATH.
type CLI struct {
	command func(context.Context, ...string) *exec.Cmd
}

// ImageExists reports whether Podman can find the reference in local storage.
func (cli CLI) ImageExists(ctx context.Context, reference string) (bool, error) {
	err := cli.run(ctx, 30*time.Second, "image", "exists", "--", reference)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == podmanImageMissingExitCode {
		return false, nil
	}
	return false, err
}

// PullImage asks Podman to fetch the reference according to policy.
func (cli CLI) PullImage(ctx context.Context, reference string, policy PullPolicy) error {
	return cli.run(ctx, 30*time.Minute, "pull", "--policy="+string(policy), "--", reference)
}

func (cli CLI) run(ctx context.Context, timeout time.Duration, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	command := cli.command
	if command == nil {
		command = func(ctx context.Context, args ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "podman", args...)
		}
	}
	cmd := command(ctx, args...)
	cmd.WaitDelay = 2 * time.Second
	_, err := cmd.Output()
	if err == nil {
		return nil
	}
	// An interrupted process can return an exit error. Preserve the context error for callers.
	if contextErr := ctx.Err(); contextErr != nil {
		err = contextErr
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
			return fmt.Errorf("podman %q: %w: %s", args, err, stderr)
		}
	}
	return fmt.Errorf("podman %q: %w", args, err)
}
