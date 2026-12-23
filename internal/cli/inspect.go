package cli

import (
	"encoding/json"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newInspectCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.ServiceInspector) *cobra.Command {
	var podOnly bool
	cmd := &cobra.Command{
		Use:          "inspect [service...]",
		Short:        "Inspect project services or the project pod",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			output := json.NewEncoder(cmd.OutOrStdout())
			output.SetIndent("", "  ")
			output.SetEscapeHTML(false)

			var writeErr error
			if podOnly {
				pod, err := service.InspectProjectPod(cmd.Context(), adapter, project)
				if err != nil {
					return project.DiagnosticError(err)
				}
				writeErr = output.Encode(pod)
			} else {
				objects, skipped, err := service.InspectProjectServices(cmd.Context(), adapter, project, args)
				for _, name := range skipped {
					printMissingService(cmd, name)
				}
				if err != nil {
					return project.DiagnosticError(err)
				}
				writeErr = output.Encode(objects)
			}
			if writeErr != nil {
				return fmt.Errorf("write inspection JSON: %w", writeErr)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&podOnly, "pod", false, "Inspect only the project pod")
	return cmd
}

func printMissingService(cmd *cobra.Command, name string) {
	cmd.PrintErrf("Skipping service %q: container is missing\n", name)
}
