package cli

import (
	"errors"
	"fmt"

	"github.com/ogobrecht/apc/internal/certs"
	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newCertsCommand(loadProject func(*cobra.Command) (*config.Project, error)) *cobra.Command {
	var install bool
	cmd := &cobra.Command{
		Use:          "certs",
		Short:        "Create or refresh project certificates",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if install {
				return errors.New("certificate trust installation (--install) is not implemented yet")
			}
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			changed := false
			if err := service.GenerateCertificates(cmd.Context(), project, func(event certs.Event) {
				changed = true
				printCertificateEvent(cmd, event)
			}); err != nil {
				return fmt.Errorf("generate project certificates: %w", err)
			}
			if !changed {
				fmt.Fprintln(cmd.OutOrStdout(), "Project certificates are up to date.")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&install, "install", false, "Install the project CA in trust stores (planned)")
	return cmd
}

func printCertificateEvent(cmd *cobra.Command, event certs.Event) {
	out := cmd.OutOrStdout()
	switch event.Kind {
	case certs.Replacing:
		cmd.PrintErrf("Warning: replacing certificate output %q\n", event.Path)
	case certs.Created:
		fmt.Fprintf(out, "Created %q\n", event.Path)
	case certs.Refreshed:
		fmt.Fprintf(out, "Refreshed %q\n", event.Path)
	case certs.Retained:
		fmt.Fprintf(out, "Previous output left untouched for Service %q at %q\n", event.Service, event.Path)
	case certs.Reload:
		fmt.Fprintf(out, "If Service %q is running, it may need a reload or restart to use its certificate.\n", event.Service)
	}
}
