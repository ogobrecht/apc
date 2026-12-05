package cli

import "github.com/spf13/cobra"

// NewRootCommand constructs the APC command.
func NewRootCommand(version string) *cobra.Command {
	return &cobra.Command{
		Use:     "apc",
		Short:   "Manage a Podman pod for local development",
		Version: version,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
}
