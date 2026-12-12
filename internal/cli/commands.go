package cli

import (
	"errors"
	"fmt"
	"os/exec"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

type customCommandExit struct {
	cause error
	code  int
}

func (e *customCommandExit) Error() string { return e.cause.Error() }
func (e *customCommandExit) Unwrap() error { return e.cause }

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

func runCustomCommand(cmd *cobra.Command, loadProject func(*cobra.Command) (*config.Project, error), backend service.ServiceExecutor, args []string) error {
	cmd.SilenceUsage = true
	project, err := loadProject(cmd)
	if err != nil {
		return err
	}
	name := args[0]
	if _, ok := project.Commands[name]; !ok {
		return cobra.NoArgs(cmd, args)
	}

	code, err := service.RunCustomCommand(cmd.Context(), backend, project, name, args[1:], service.CommandStreams{
		Stdin:  cmd.InOrStdin(),
		Stdout: cmd.OutOrStdout(),
		Stderr: cmd.ErrOrStderr(),
	})
	if code == 0 {
		return err
	}
	var exitErr *exec.ExitError
	if err == nil || errors.As(err, &exitErr) {
		// The child's stderr has already been streamed.
		cmd.SilenceErrors = true
	}
	if err == nil {
		err = fmt.Errorf("custom command %q exited with status %d", name, code)
	}
	return &customCommandExit{cause: err, code: code}
}
