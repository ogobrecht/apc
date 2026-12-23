package cli

import (
	"fmt"

	"github.com/ogobrecht/apc/internal/certs"
	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newStartCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.StartPodman) *cobra.Command {
	return &cobra.Command{
		Use:          "start [service...]",
		Short:        "Start selected services in the project pod",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			err = service.StartProject(cmd.Context(), adapter, project, args, service.StartOptions{
				Fetcher: downloadFetcher(cmd, project),
				Stderr:  project.DiagnosticWriter(cmd.ErrOrStderr()),
				ReportCertificate: func(event certs.Event) {
					event.Path = project.DiagnosticText(event.Path)
					printCertificateEvent(cmd, event)
				},
				Report: func(result service.StartResult) {
					fmt.Fprintf(cmd.OutOrStdout(), "Service %q: %s\n", result.Name, result.Status)
				},
			})
			return project.DiagnosticError(err)
		},
	}
}
