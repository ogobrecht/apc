package main

import (
	"context"
	"os"

	"github.com/ogobrecht/apc/internal/cli"
	"github.com/ogobrecht/apc/internal/podman"
)

func main() {
	ctx, stop := podman.CommandContext(context.Background())
	err := cli.NewRootCommand("dev").ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(cli.ExitCode(err))
	}
}
