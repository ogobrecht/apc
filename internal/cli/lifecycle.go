package cli

import (
	"context"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newServiceLifecycleCommand(use, short string, args cobra.PositionalArgs, loadProject func(*cobra.Command) (*config.Project, error),
	run func(context.Context, *config.Project, []string, func(service.LifecycleResult)) error,
) *cobra.Command {
	return &cobra.Command{
		Use:          use,
		Short:        short,
		Args:         args,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			return run(cmd.Context(), project, args, func(result service.LifecycleResult) {
				fmt.Fprintf(cmd.OutOrStdout(), "Service %q: %s\n", result.Name, result.Status)
			})
		},
	}
}

func newStopCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.StopPodman) *cobra.Command {
	return newServiceLifecycleCommand("stop [service...]", "Stop selected services in the project pod", nil, loadProject,
		func(ctx context.Context, project *config.Project, names []string, report func(service.LifecycleResult)) error {
			return service.StopProject(ctx, adapter, project, names, report)
		})
}

func newRestartCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.RestartPodman) *cobra.Command {
	return newServiceLifecycleCommand("restart service [service...]", "Restart selected services in the project pod", cobra.MinimumNArgs(1), loadProject,
		func(ctx context.Context, project *config.Project, names []string, report func(service.LifecycleResult)) error {
			return service.RestartServices(ctx, adapter, project, names, report)
		})
}

func newRemoveCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.RemovePodman) *cobra.Command {
	return newServiceLifecycleCommand("remove service [service...]", "Remove selected service containers from the project pod", cobra.MinimumNArgs(1), loadProject,
		func(ctx context.Context, project *config.Project, names []string, report func(service.LifecycleResult)) error {
			return service.RemoveServices(ctx, adapter, project, names, report)
		})
}
