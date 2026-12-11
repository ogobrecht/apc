package cli

import (
	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newLogsCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.ServiceLogger) *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:          "logs [service...]",
		Short:        "Show logs for project services",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			colorOut, restoreOut := terminalColor(stdout)
			defer restoreOut()
			colorErr, restoreErr := terminalColor(stderr)
			defer restoreErr()
			return service.LogProjectServices(cmd.Context(), adapter, project, args, service.LogOptions{
				Follow: follow,
				Stdout: stdout,
				Stderr: stderr,
				Prefix: func(name string, stderr bool) string {
					if (stderr && colorErr) || (!stderr && colorOut) {
						return "\x1b[36m" + name + ":\x1b[0m "
					}
					return name + ": "
				},
				Skipped: func(name string) {
					cmd.PrintErrf("Skipping service %q: container is missing\n", name)
				},
			})
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Follow log output")
	return cmd
}
