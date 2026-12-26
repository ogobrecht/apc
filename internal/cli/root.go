package cli

import (
	"errors"
	"fmt"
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
	loadRootHelpProject := func() (*config.Project, error) {
		return loadProject(root)
	}
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		defaultHelp(cmd, args)
		// Cobra also uses this handler for subcommands that inherit root help.
		if cmd != root {
			return
		}
		project, err := loadRootHelpProject()
		if err != nil {
			root.PrintErrf("Cannot list configured custom commands: %v\n", err)
			return
		}
		if len(project.Commands) == 0 {
			return
		}
		out := root.OutOrStdout()
		fmt.Fprint(out, "\nConfigured Commands:\n")
		width := 0
		for _, command := range project.Commands {
			width = max(width, len(command.Name))
		}
		for _, command := range project.Commands {
			summary := commandSummary(command.Description)
			if labels := strings.Join(command.Arguments, " "); labels != "" {
				if summary != "" {
					summary += ": "
				}
				summary += labels
			}
			if summary != "" {
				fmt.Fprintf(out, "  %-*s %s\n", width, command.Name, summary)
			} else {
				fmt.Fprintf(out, "  %s\n", command.Name)
			}
		}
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
					if command, ok := project.LookupCommand(args[0]); ok {
						showCustomCommandHelp(cmd, command)
						return
					}
				}
				// Reuse this load result when Cobra renders its root help fallback.
				previousLoader := loadRootHelpProject
				loadRootHelpProject = func() (*config.Project, error) { return project, err }
				defer func() { loadRootHelpProject = previousLoader }()
			}
		}
		defaultHelpRun(cmd, args)
	}
	return root
}

func commandSummary(description string) string {
	for line := range strings.SplitSeq(description, "\n") {
		if summary := strings.TrimSpace(line); summary != "" {
			return summary
		}
	}
	return ""
}

func showCustomCommandHelp(cmd *cobra.Command, command config.Command) {
	out := cmd.OutOrStdout()
	if strings.TrimSpace(command.Description) != "" {
		fmt.Fprintf(out, "%s\n\n", strings.Trim(command.Description, "\r\n"))
	}
	fmt.Fprintln(out, customCommandUsage(cmd, command))
}

func customCommandUsage(cmd *cobra.Command, command config.Command) string {
	arguments := strings.Join(command.Arguments, " ")
	if arguments == "" {
		arguments = "[args...]"
	}
	return fmt.Sprintf("Usage:\n  %s %s %s", cmd.Root().CommandPath(), command.Name, arguments)
}
