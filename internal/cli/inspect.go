package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newInspectCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.PodInspector) *cobra.Command {
	var podOnly bool
	cmd := &cobra.Command{
		Use:          "inspect [service...]",
		Short:        "Inspect the project pod with --pod",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			if !podOnly {
				return errors.New("service inspection is not implemented; use --pod to inspect the project pod")
			}
			data, err := service.InspectProjectPod(cmd.Context(), adapter, project)
			if err != nil {
				return err
			}
			var output bytes.Buffer
			if err := json.Indent(&output, data, "", "  "); err != nil {
				return fmt.Errorf("format pod inspection JSON: %w", err)
			}
			output.WriteByte('\n')
			if _, err := output.WriteTo(cmd.OutOrStdout()); err != nil {
				return fmt.Errorf("write pod inspection JSON: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&podOnly, "pod", false, "Inspect only the project pod")
	return cmd
}
