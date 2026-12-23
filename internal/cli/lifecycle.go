package cli

import (
	"context"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newLifecycleCommand(use, short string, loadProject func(*cobra.Command) (*config.Project, error),
	run func(context.Context, *config.Project, []string, func(service.LifecycleResult)) error,
) *cobra.Command {
	return &cobra.Command{
		Use:          use,
		Short:        short,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			err = run(cmd.Context(), project, args, func(result service.LifecycleResult) {
				resource := "Service"
				if result.Pod {
					resource = "Pod"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %q: %s\n", resource, project.DiagnosticText(result.Name), result.Status)
			})
			return project.DiagnosticError(err)
		},
	}
}

func newStopCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.StopPodman) *cobra.Command {
	return newLifecycleCommand("stop [service...]", "Stop selected services in the project pod", loadProject,
		func(ctx context.Context, project *config.Project, names []string, report func(service.LifecycleResult)) error {
			return service.StopProject(ctx, adapter, project, names, report)
		})
}

func newRestartCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.RestartProjectPodman) *cobra.Command {
	return newLifecycleCommand("restart [service...]", "Restart the project pod or selected services", loadProject,
		func(ctx context.Context, project *config.Project, names []string, report func(service.LifecycleResult)) error {
			return service.RestartProject(ctx, adapter, project, names, report)
		})
}

func newRemoveCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.RemoveProjectPodman) *cobra.Command {
	return newLifecycleCommand("remove [service...]", "Remove the project pod or selected service containers", loadProject,
		func(ctx context.Context, project *config.Project, names []string, report func(service.LifecycleResult)) error {
			return service.RemoveProject(ctx, adapter, project, names, report)
		})
}
