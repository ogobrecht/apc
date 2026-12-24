package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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
			"pull", "logs", "certificates", "dashboard", "help", "completion",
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
		newCertificatesCommand(loadProject),
		newStartCommand(loadProject, backend),
		newStopCommand(loadProject, backend),
		newRestartCommand(loadProject, backend),
		newRemoveCommand(loadProject, backend),
	)

	defaultHelp := root.HelpFunc()
	showRootHelp := func(args []string, project *config.Project, err error) {
		defaultHelp(root, args)
		if err != nil {
			root.PrintErrf("Cannot list configured custom commands: %v\n", err)
			return
		}
		if len(project.Commands) == 0 {
			return
		}
		out := root.OutOrStdout()
		fmt.Fprint(out, "\nConfigured Commands:\n")
		for _, name := range slices.Sorted(maps.Keys(project.Commands)) {
			fmt.Fprintf(out, "  %s", name)
			for line := range strings.SplitSeq(project.Commands[name].Description, "\n") {
				if summary := strings.TrimSpace(line); summary != "" {
					fmt.Fprintf(out, "  %s", summary)
					break
				}
			}
			fmt.Fprintln(out)
		}
	}
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		// Cobra also uses this handler for subcommands that inherit root help.
		if cmd != root {
			defaultHelp(cmd, args)
			return
		}
		project, err := loadProject(cmd)
		showRootHelp(args, project, err)
	})

	root.InitDefaultHelpCmd()
	help, _, _ := root.Find([]string{"help"})
	defaultHelpRun := help.Run
	help.Run = func(cmd *cobra.Command, args []string) {
		if len(args) == 1 {
			target, _, err := root.Find(args)
			if err == nil && target == root {
				project, err := loadProject(cmd)
				if err == nil {
					if command, ok := project.Commands[args[0]]; ok {
						showCustomCommandHelp(cmd, args[0], command.Description)
						return
					}
				}
				// Use the same fallback as Cobra without loading the project twice.
				root.InitDefaultHelpFlag()
				root.InitDefaultVersionFlag()
				showRootHelp(nil, project, err)
				return
			}
		}
		defaultHelpRun(cmd, args)
	}
	return root
}

func showCustomCommandHelp(cmd *cobra.Command, name, description string) {
	out := cmd.OutOrStdout()
	if strings.TrimSpace(description) != "" {
		fmt.Fprintf(out, "%s\n\n", strings.Trim(description, "\r\n"))
	}
	fmt.Fprintf(out, "Usage:\n  %s %s [args...]\n", cmd.Root().CommandPath(), name)
}
