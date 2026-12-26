package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

// ServiceExecutor verifies the project Service and executes commands in it.
type ServiceExecutor interface {
	ServiceInspector
	ExecService(context.Context, podman.ContainerInspection, []string, io.Reader, io.Writer, io.Writer) (int, error)
}

// CommandExecutor is the Podman backend for custom commands.
type CommandExecutor interface {
	ServiceExecutor
	ClientExecutor
}

// CommandStreams are the standard streams inherited by a custom command.
type CommandStreams struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// MissingCommandArgumentsError identifies the required positions still to fill.
type MissingCommandArgumentsError struct {
	Name   string
	Labels []string
}

func (e *MissingCommandArgumentsError) Error() string {
	return fmt.Sprintf("custom command %q requires additional arguments: %s", e.Name, strings.Join(e.Labels, " "))
}

// RunCustomCommand executes a validated custom command and returns its exit
// status when the command ran.
func RunCustomCommand(ctx context.Context, adapter CommandExecutor, project *config.Project, command config.Command, args []string, streams CommandStreams) (int, error) {
	name := command.Name
	required := slices.IndexFunc(command.Arguments, func(label string) bool { return strings.HasPrefix(label, "[") })
	if required < 0 {
		required = len(command.Arguments)
	}
	if len(args) < required {
		return 0, &MissingCommandArgumentsError{Name: name, Labels: command.Arguments[len(args):required]}
	}
	argv := slices.Concat(command.Command, args)
	if command.Service != nil {
		serviceName := *command.Service
		target, err := runningCommandService(ctx, adapter, project, serviceName)
		if err != nil {
			return 0, fmt.Errorf("custom command %q: %w", name, err)
		}
		code, err := adapter.ExecService(ctx, target, argv, streams.Stdin, streams.Stdout, streams.Stderr)
		if err != nil {
			return code, fmt.Errorf("run custom command %q in service %q: %w", name, serviceName, err)
		}
		return code, nil
	}
	if command.Client != nil {
		client := *command.Client
		code, err := runClientCommand(ctx, adapter, project, client, argv, streams)
		if err != nil {
			err = fmt.Errorf("run custom command %q in Client %q: %w", name, client, err)
		}
		return code, err
	}
	return runHostCommand(ctx, project.Directory, name, argv, streams)
}

func runningCommandService(ctx context.Context, adapter ServiceInspector, project *config.Project, name string) (podman.ContainerInspection, error) {
	unavailable := fmt.Sprintf("service %q is unavailable", name)
	pod, err := verifyProjectPod(ctx, adapter, project)
	if err != nil {
		return podman.ContainerInspection{}, fmt.Errorf("%s: %w", unavailable, err)
	}
	container, err := pod.inspectService(ctx, adapter, name)
	if err != nil {
		return podman.ContainerInspection{}, fmt.Errorf("%s: %w", unavailable, err)
	}
	running, err := container.IsRunning()
	if err != nil {
		return podman.ContainerInspection{}, fmt.Errorf("%s: %w", unavailable, err)
	}
	if !running {
		return podman.ContainerInspection{}, fmt.Errorf("%s: container is not running", unavailable)
	}
	return container, nil
}

func runHostCommand(ctx context.Context, directory, name string, argv []string, streams CommandStreams) (int, error) {
	process := exec.CommandContext(ctx, argv[0], argv[1:]...)
	process.Dir = directory
	// Inherit the environment as-is, including PWD if it is set.
	process.Env = os.Environ()
	process.Stdin, process.Stdout, process.Stderr = streams.Stdin, streams.Stdout, streams.Stderr
	process.WaitDelay = 2 * time.Second
	err := process.Run()
	if err == nil {
		return 0, nil
	}
	// ExitCode returns -1 if the process never started or was terminated by a signal.
	if ctxErr := ctx.Err(); ctxErr != nil && process.ProcessState.ExitCode() < 0 {
		err = ctxErr
	}
	var exit *exec.ExitError
	code := 0
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		code = exit.ExitCode()
	}
	return code, fmt.Errorf("run custom command %q: %w", name, err)
}
