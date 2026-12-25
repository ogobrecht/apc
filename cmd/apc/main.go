package main

import (
	"context"
	"os"

	"github.com/ogobrecht/apc/internal/cli"
	"github.com/ogobrecht/apc/internal/podman"
)

const version = "0.3.0"

func main() {
	ctx, stop := podman.CommandContext(context.Background())
	err := cli.NewRootCommand(version).ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(cli.ExitCode(err))
	}
}
