package cli

import (
	"errors"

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
	validate.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if path == "" && cmd.Flags().Changed("config") {
			return errors.New("--config requires a file path")
		}
		_, err := config.Load(cmd.Context(), config.Options{Path: path, ReservedCommands: reserved})
		return err
	}
	root.AddCommand(validate)
	return root
}
