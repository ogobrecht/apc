package cli

import (
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newStopCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.StopPodman) *cobra.Command {
	return &cobra.Command{
		Use:          "stop [service...]",
		Short:        "Stop selected services in the project pod",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			return service.StopProject(cmd.Context(), adapter, project, args, func(result service.StopResult) {
				fmt.Fprintf(cmd.OutOrStdout(), "Service %q: %s\n", result.Name, result.Status)
			})
		},
	}
}
