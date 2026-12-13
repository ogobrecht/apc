package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// ContainerInspection holds the reported identity, ownership, and original JSON for one container.
type ContainerInspection struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	PodID  string `json:"Pod"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	JSON json.RawMessage `json:"-"`
}

// HasFullID reports whether the inspection includes a full Podman container ID.
func (container ContainerInspection) HasFullID() bool {
	return fullID.MatchString(container.ID)
}

// IsRunning reads the Service's observed state without requiring startup settings.
func (container ContainerInspection) IsRunning() (bool, error) {
	status, err := container.Status()
	if err != nil {
		return false, errors.New("could not verify running state from Podman inspection")
	}
	return status == "running", nil
}

// Status returns the observed Podman container status.
func (container ContainerInspection) Status() (string, error) {
	state, err := container.RuntimeState()
	return state.Status, err
}

// RuntimeState holds the reported container status and most recent start time.
type RuntimeState struct {
	Status    string
	StartedAt time.Time
}

// RuntimeState reads the container status and any reported start time.
func (container ContainerInspection) RuntimeState() (RuntimeState, error) {
	var observation struct {
		State struct {
			Status    string
			StartedAt json.RawMessage
		}
	}
	if err := json.Unmarshal(container.JSON, &observation); err != nil || observation.State.Status == "" {
		return RuntimeState{}, errors.New("could not verify container state from Podman inspection")
	}
	var startedAt time.Time
	// A missing or unreadable timestamp still leaves a usable status.
	_ = json.Unmarshal(observation.State.StartedAt, &startedAt)
	return RuntimeState{Status: observation.State.Status, StartedAt: startedAt}, nil
}

// ErrContainerMissing indicates that Podman confirmed a container is absent.
var ErrContainerMissing = errors.New("container is missing")

// InspectContainer reads one container from the selected Podman backend.
func (cli CLI) InspectContainer(ctx context.Context, name string) (ContainerInspection, error) {
	output, err := cli.run(ctx, inspectionTimeout, "container", "inspect", "--", name)
	if err != nil {
		return ContainerInspection{}, cli.diagnoseContainerInspectError(ctx, name, err)
	}
	var container ContainerInspection
	object, err := decodeInspection(output, "container", &container)
	if err != nil {
		return ContainerInspection{}, fmt.Errorf("decode container inspection for %q: %w", name, err)
	}
	container.JSON = object
	return container, nil
}

func (cli CLI) diagnoseContainerInspectError(ctx context.Context, name string, inspectErr error) error {
	var exitErr *exec.ExitError
	if !errors.As(inspectErr, &exitErr) {
		return inspectErr
	}

	// A failed inspect alone does not establish that the name is absent.
	_, existsErr := cli.run(ctx, inspectionTimeout, "container", "exists", "--", name)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("inspect container %q: %w", name, err)
	}
	var existsExitErr *exec.ExitError
	if errors.As(existsErr, &existsExitErr) && existsExitErr.ExitCode() == inspectionTargetMissingExitCode {
		return fmt.Errorf("%q: %w", name, ErrContainerMissing)
	}
	return inspectErr
}
