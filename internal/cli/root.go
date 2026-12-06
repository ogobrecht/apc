package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/spf13/cobra"
)

// NewRootCommand constructs the APC command.
func NewRootCommand(version string) *cobra.Command {
	root := &cobra.Command{
		Use:     "apc",
		Short:   "Manage a Podman pod for local development",
		Version: version,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	var path string
	root.PersistentFlags().StringVar(&path, "config", "", "Select a project configuration file")
	validate := &cobra.Command{
		Use:   "validate",
		Short: "Validate project configuration and publish apc.json",
		Args:  cobra.NoArgs,
	}
	// Reserve the full contract, including commands scheduled for later issues.
	reserved := []string{
		validate.Name(), "start", "stop", "restart", "remove", "inspect",
		"pull", "logs", "certs", "dashboard", "help", "completion",
	}
	loadProject := func(cmd *cobra.Command) (*config.Project, error) {
		if path == "" && root.PersistentFlags().Changed("config") {
			return nil, errors.New("--config requires a file path")
		}
		return config.Load(cmd.Context(), config.Options{Path: path, ReservedCommands: reserved})
	}
	validate.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		_, err := loadProject(cmd)
		return err
	}
	root.AddCommand(validate)

	builtInHelp := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		builtInHelp(cmd, args)
		if cmd != root {
			return
		}
		project, err := loadProject(cmd)
		if err != nil {
			cmd.PrintErrf("Cannot list configured custom commands: %v\n", err)
			return
		}
		if len(project.Commands) == 0 {
			return
		}
		out := cmd.OutOrStdout()
		fmt.Fprint(out, "\nConfigured Commands:\n")
		for _, name := range slices.Sorted(maps.Keys(project.Commands)) {
			fmt.Fprintln(out, "  "+name)
		}
	})
	return root
}
