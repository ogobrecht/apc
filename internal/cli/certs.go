package cli

import (
	"fmt"

	"github.com/ogobrecht/apc/internal/certs"
	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newCertsCommand(loadProject func(*cobra.Command) (*config.Project, error)) *cobra.Command {
	return &cobra.Command{
		Use:          "certs",
		Short:        "Create or refresh project certificates",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			changed := false
			if err := service.MaintainCertificates(cmd.Context(), project, func(event certs.Event) {
				changed = true
				event.Path = project.DiagnosticText(event.Path)
				printCertificateEvent(cmd, event)
			}); err != nil {
				return project.DiagnosticError(err)
			}
			if !changed {
				fmt.Fprintln(cmd.OutOrStdout(), "Project certificates are up to date.")
			}
			return nil
		},
	}
}

func newCertsInstallRootCommand(loadProject func(*cobra.Command) (*config.Project, error)) *cobra.Command {
	return &cobra.Command{
		Use:          "certs-install-root",
		Short:        "Install the existing project root CA in current-user trust stores",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			err = service.InstallProjectRoot(cmd.Context(), project, func(result certs.TrustResult) {
				printTrustResult(cmd, result)
			})
			return project.DiagnosticError(err)
		},
	}
}

func printTrustResult(cmd *cobra.Command, result certs.TrustResult) {
	switch {
	case result.Err != nil:
		cmd.PrintErrf("Failed %s (%s): %v\n", result.Store, result.Scope, result.Err)
	case result.Skip != "":
		fmt.Fprintf(cmd.OutOrStdout(), "Skipped %s: %s (%s)\n", result.Store, result.Skip, result.Scope)
	default:
		fmt.Fprintf(cmd.OutOrStdout(), "Installed %s (%s): %s\n", result.Store, result.Scope, result.Identity)
	}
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
	case certs.KeyPermissionsTightened:
		fmt.Fprintf(out, "Tightened permissions on project CA key %q to 0600.\n", event.Path)
	}
}
