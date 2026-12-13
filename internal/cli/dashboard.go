package cli

import (
	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/ogobrecht/apc/internal/tui"
	"github.com/spf13/cobra"
)

func newDashboardCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.DashboardInspector) *cobra.Command {
	return &cobra.Command{
		Use:          "dashboard",
		Short:        "View and inspect project resources in a read-only dashboard",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			return tui.RunDashboard(cmd.Context(), service.NewDashboard(adapter, project), cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
}
