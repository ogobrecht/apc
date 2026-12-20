package podman

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ClientInvocationLabel correlates a Client create request with its launch record.
const ClientInvocationLabel = "apc.invocation"

var clientToken = regexp.MustCompile(`^[a-f0-9]{32}$`)

var clientConflict = regexp.MustCompile(`(?m)^Error: (?:creating container storage: )?the container name "([^"]+)" is already in use by ([a-f0-9]{64})(?:[.: ]|$)`)

// ErrClientNameConflict indicates that create identified a verified incumbent.
var ErrClientNameConflict = errors.New("Client container name is in use")

// ErrClientCreateRejected indicates that no Client create could have committed.
var ErrClientCreateRejected = errors.New("Client create was rejected before creation")

// ClientState describes verified launch progress from a container inspection.
type ClientState struct {
	Running, Exited, Unstarted bool
	ExitCode                   int
}

// ClientState reports running, completed, or never-started evidence.
func (container ContainerInspection) ClientState() (ClientState, error) {
	var observation struct {
		State struct {
			Status                string
			StartedAt, FinishedAt time.Time
			ExitCode              *int
		}
	}
	if err := json.Unmarshal(container.JSON, &observation); err != nil || observation.State.Status == "" {
		return ClientState{}, errors.New("could not verify Client launch state")
	}
	state := observation.State
	started := !state.StartedAt.IsZero()
	switch state.Status {
	case "running":
		return ClientState{Running: started}, nil
	case "stopped", "exited":
		if started && !state.FinishedAt.IsZero() && state.ExitCode != nil && *state.ExitCode >= 0 && *state.ExitCode <= 255 {
			return ClientState{Exited: true, ExitCode: *state.ExitCode}, nil
		}
	case "configured", "created", "initialized":
		return ClientState{Unstarted: !started}, nil
	}
	return ClientState{}, nil
}

// ClientBackend identifies the selected store for durable launch recovery.
// An SSH connection must match a running Podman machine before any create.
func (cli CLI) ClientBackend(ctx context.Context) (string, error) {
	backend, err := cli.inspectBackend(ctx)
	if err != nil {
		return "", err
	}
	if backend.Host.ServiceIsRemote == nil || backend.Host.Security.Rootless == nil ||
		backend.Host.Hostname == "" || backend.Store.GraphRoot == "" || backend.Store.RunRoot == "" {
		return "", errors.New("could not identify the selected Podman store")
	}
	identity := "local " + backend.storeIdentity()
	if *backend.Host.ServiceIsRemote {
		machine, err := cli.selectedMachine(ctx, backend)
		if err != nil {
			return "", err
		}
		identity = fmt.Sprintf("machine %q %q %q %s", machine.name, machine.user, machine.socket, backend.storeIdentity())
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity))), nil
}

// CreateClient creates an interactive, optionally terminal-enabled container,
// retaining the image entrypoint and passing argv as its command.
func (cli CLI) CreateClient(ctx context.Context, podID, name string, labels map[string]string, image string, argv, environment, volumes []string, tty bool) (string, error) {
	if !IsFullID(podID) || !clientToken.MatchString(labels[ClientInvocationLabel]) {
		return "", errors.New("create Client: could not verify pod ID or invocation token")
	}
	options := []string{"--interactive"}
	if tty {
		options = append(options, "--tty")
	}
	args := containerCreateArgs(options, podID, name, labels, image, argv, environment, volumes)
	deadline, cancel := context.WithTimeout(ctx, mutationTimeout)
	defer cancel()
	output, err := cli.newCommand(deadline, args...).Output()
	if err == nil {
		return reportedID(output, "create Client container")
	}
	if deadline.Err() != nil {
		return "", fmt.Errorf("create Client container: %w", deadline.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 125 {
		stderr := string(exit.Stderr)
		match := clientConflict.FindStringSubmatch(stderr)
		if match != nil && match[1] == name {
			incumbent, inspectErr := cli.InspectExactContainer(deadline, match[2])
			if inspectErr == nil && incumbent.Name == name && incumbent.Config.Labels[ClientInvocationLabel] != labels[ClientInvocationLabel] {
				return "", ErrClientNameConflict
			}
		}
		if slices.Contains(strings.Split(stderr, "\n"), "Error: "+image+": image not known") {
			return "", fmt.Errorf("%w: image is missing", ErrClientCreateRejected)
		}
	}
	var missingProgram *exec.Error
	if errors.As(err, &missingProgram) {
		return "", fmt.Errorf("%w: %w", ErrClientCreateRejected, err)
	}
	// The backend may echo the argv, environment, or mount configuration.
	return "", fmt.Errorf("create Client container: %w", err)
}

// FindClientContainer returns the full ID of the unique match for a launch token.
func (cli CLI) FindClientContainer(ctx context.Context, token string) (string, error) {
	if !clientToken.MatchString(token) {
		return "", errors.New("invalid Client invocation token")
	}
	return cli.findContainer(ctx, "label="+ClientInvocationLabel+"="+token)
}

func (cli CLI) findContainer(ctx context.Context, filter string) (string, error) {
	output, err := cli.run(ctx, inspectionTimeout, "container", "ls", "--all", "--quiet", "--no-trunc", "--filter", filter)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(output)) == "" {
		return "", ErrContainerMissing
	}
	return reportedID(output, "find unique container")
}

// InspectExactContainer rejects a container returned by positional name fallback.
func (cli CLI) InspectExactContainer(ctx context.Context, id string) (ContainerInspection, error) {
	if !IsFullID(id) {
		return ContainerInspection{}, errors.New("could not verify container ID")
	}
	target, err := cli.InspectContainer(ctx, id)
	if err == nil && target.ID == id {
		return target, nil
	}
	// Positional inspect/exists may find a replacement literally named id.
	// Only the anchored matching query can confirm absence in this case.
	found, lookupErr := cli.findContainer(ctx, exactIDFilter(id))
	if lookupErr != nil {
		return ContainerInspection{}, lookupErr
	}
	if err != nil && !errors.Is(err, ErrContainerMissing) {
		return ContainerInspection{}, err
	}
	return ContainerInspection{}, fmt.Errorf("could not inspect exact container %s (lookup returned %s)", id, found)
}

// ClientTerminal reports whether an invocation should allocate a workload TTY.
func ClientTerminal(stdin io.Reader, stdout io.Writer) bool {
	return execTerminalFor(stdin, stdout) != nil
}

func (target ContainerInspection) clientInvocationToken() (string, error) {
	token := target.Config.Labels[ClientInvocationLabel]
	if !clientToken.MatchString(token) {
		return "", errors.New("could not verify invocation token")
	}
	return token, nil
}

// AttachClient starts a verified invocation and returns its attachment result channel.
func (cli CLI) AttachClient(ctx context.Context, target ContainerInspection, stdin io.Reader, stdout, stderr io.Writer) (<-chan error, error) {
	token, err := target.clientInvocationToken()
	if err != nil {
		return nil, fmt.Errorf("attach Client: %w", err)
	}
	args, err := cli.engineMutationArgs(ctx, target, token, "start", "--attach", "--interactive", "--sig-proxy=true")
	if err != nil {
		return nil, err
	}
	terminal := execTerminalFor(stdin, stdout)
	remote := args[0] == "machine"
	if remote && terminal != nil {
		// Machine SSH passes these options to OpenSSH before the guest command.
		args = slices.Insert(args, len(args)-1, "-t", "-e", "none")
	}

	processCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd := cli.newCommand(processCtx, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	signalProcess := configureClientProcess(cmd, terminal == nil)
	if err := ctx.Err(); err != nil {
		cancel()
		return nil, err
	}
	restore := saveClientTerminal(terminal)
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("attach Client: %w", err)
	}

	finished := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		close(finished)
		restore()
		result <- err
	}()
	go func() {
		defer cancel()
		select {
		case <-finished:
			return
		case <-ctx.Done():
		}
		sig, signaled := context.Cause(ctx).(commandSignal)
		if !signaled || remote {
			// A terminal interrupt travels through SSH's PTY as input.
			// External signals to the host process tear down the attach
			// and let the caller clean up through the verified guest route.
			return
		}
		_ = signalProcess(sig.signal)
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-finished:
		case <-timer.C:
		}
	}()
	return result, nil
}

// RemoveClient attempts bounded removal by exact ID and confirms absence.
func (cli CLI) RemoveClient(ctx context.Context, target ContainerInspection) error {
	if !IsFullID(target.ID) {
		return errors.New("remove Client: could not verify container ID")
	}
	token, err := target.clientInvocationToken()
	if err != nil {
		return fmt.Errorf("remove Client: %w", err)
	}
	mutation, cancel := context.WithTimeout(ctx, 8*time.Second)
	args, err := cli.engineMutationArgs(mutation, target, token, "rm", "--force", "--time", "1")
	if err == nil {
		_, err = cli.runMutation(mutation, "remove Client container", args...)
	}
	cancel()
	_, lookupErr := cli.findContainer(ctx, exactIDFilter(target.ID))
	if errors.Is(lookupErr, ErrContainerMissing) {
		return nil
	}
	if lookupErr == nil {
		lookupErr = errors.New("the verified Client container is still present")
	}
	return errors.Join(err, lookupErr)
}
