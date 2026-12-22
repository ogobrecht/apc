package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/spf13/cobra"
)

// NewRootCommand constructs the APC command.
func NewRootCommand(version string) *cobra.Command {
	root := &cobra.Command{
		Use:     "apc",
		Short:   "Manage a Podman pod for local development",
		Version: version,
		Args:    cobra.ArbitraryArgs,
	}
	// Only flags before a custom command name belong to APC. Built-ins
	// are selected by Cobra and parse their own flags.
	root.Flags().SetInterspersed(false)
	validate := &cobra.Command{
		Use:   "validate",
		Short: "Validate project configuration and publish .apc/config.json",
		Args:  cobra.NoArgs,
	}
	projectOptions := config.Options{
		// Reserve the full contract, including commands scheduled for later issues.
		ReservedCommands: []string{
			validate.Name(), "start", "stop", "restart", "remove", "inspect",
			"pull", "logs", "certs", "certs-install-root", "dashboard", "help", "completion",
		},
	}
	root.PersistentFlags().StringVar(&projectOptions.Path, "config", "", "Select a project configuration file")
	loadProject := func(cmd *cobra.Command) (*config.Project, error) {
		if projectOptions.Path == "" && root.PersistentFlags().Changed("config") {
			return nil, errors.New("--config requires a file path")
		}
		return config.Load(cmd.Context(), projectOptions)
	}
	backend := podman.CLI{}
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		return runCustomCommand(cmd, loadProject, backend, args)
	}
	validate.RunE = func(cmd *cobra.Command, _ []string) error {
		cmd.SilenceUsage = true
		_, err := loadProject(cmd)
		return err
	}
	root.AddCommand(
		validate,
		newInspectCommand(loadProject, backend),
		newDashboardCommand(loadProject, backend),
		newLogsCommand(loadProject, backend),
		newPullCommand(loadProject, backend),
		newCertsCommand(loadProject),
		newCertsInstallRootCommand(loadProject),
		newStartCommand(loadProject, backend),
		newStopCommand(loadProject, backend),
		newRestartCommand(loadProject, backend),
		newRemoveCommand(loadProject, backend),
	)

	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		defaultHelp(cmd, args)
		// Cobra also uses this handler for subcommands that inherit root help.
		if cmd != root {
			return
		}
		project, err := loadProject(cmd)
		if err != nil {
			cmd.PrintErrf("Cannot list configured custom commands: %v\n", err)
			return
		}
		if len(project.Commands) == 0 {
			return
		}
		out := cmd.OutOrStdout()
		fmt.Fprint(out, "\nConfigured Commands:\n")
		for _, name := range slices.Sorted(maps.Keys(project.Commands)) {
			fmt.Fprintln(out, "  "+name)
		}
	})
	return root
}
