package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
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
				if follow && podman.Interrupted(cmd.Context()) && errors.Is(err, context.Canceled) {
					return nil
				}
				return err
			}
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			colorStdout, restoreOut := terminalColor(stdout)
			defer restoreOut()
			colorStderr, restoreErr := terminalColor(stderr)
			defer restoreErr()
			palette := [...]int{31, 32, 33, 34, 35, 36}
			return service.LogProjectServices(cmd.Context(), adapter, project, args, service.LogOptions{
				Follow: follow,
				Stdout: stdout,
				Stderr: stderr,
				StyleName: func(bracketedName string, serviceIndex int, toStderr bool) string {
					color := colorStdout
					if toStderr {
						color = colorStderr
					}
					if !color {
						return bracketedName
					}
					return fmt.Sprintf("\x1b[%dm%s\x1b[39m", palette[serviceIndex%len(palette)], bracketedName)
				},
				Skipped: func(name string) {
					printMissingService(cmd, name)
				},
			})
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Follow log output")
	return cmd
}
