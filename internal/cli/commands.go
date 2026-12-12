package cli

import (
	"errors"
	"os/exec"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

type customCommandExit struct {
	error
	code int
}

func (e *customCommandExit) Unwrap() error { return e.error }

// ExitCode returns the process status for a completed APC invocation.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *customCommandExit
	if errors.As(err, &exit) {
		return exit.code
	}
	return 1
}

func runCustomCommand(cmd *cobra.Command, loadProject func(*cobra.Command) (*config.Project, error), args []string) error {
	cmd.SilenceUsage = true
	project, err := loadProject(cmd)
	if err != nil {
		return err
	}
	name := args[0]
	command, ok := project.Commands[name]
	if !ok {
		return cobra.NoArgs(cmd, args)
	}

	err = service.RunCustomCommand(cmd.Context(), project.Directory, name, command, args[1:], service.CommandStreams{
		Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(),
	})
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() > 0 {
		// The child's stderr has already been streamed.
		cmd.SilenceErrors = true
		return &customCommandExit{error: err, code: exitErr.ExitCode()}
	}
	return err
}
