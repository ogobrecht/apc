package podman

import (
	"context"
	"fmt"
	"io"
	"time"
)

// ContainerLogs streams a container's stdout and stderr on the selected backend.
func (cli CLI) ContainerLogs(ctx context.Context, id string, follow bool, stdout, stderr io.Writer) error {
	args := []string{"container", "logs"}
	if follow {
		args = append(args, "--follow")
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
	}
	args = append(args, "--", id)

	cmd := cli.newCommand(ctx, args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if contextErr := ctx.Err(); contextErr != nil {
		err = contextErr
	}
	return fmt.Errorf("podman %q: %w", args, err)
}
