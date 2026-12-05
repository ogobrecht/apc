package main

import (
	"os"

	"github.com/ogobrecht/apc/internal/cli"
)

func main() {
	if err := cli.NewRootCommand("dev").Execute(); err != nil {
		os.Exit(1)
	}
}
