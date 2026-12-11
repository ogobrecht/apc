package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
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

// ErrContainerMissing indicates that Podman confirmed a container is absent.
var ErrContainerMissing = errors.New("container is missing")

// InspectContainer reads one container from the selected Podman backend.
func (cli CLI) InspectContainer(ctx context.Context, name string) (ContainerInspection, error) {
	output, err := cli.run(ctx, inspectionTimeout, "container", "inspect", "--", name)
	if err != nil {
		return ContainerInspection{}, cli.diagnoseContainerInspectError(ctx, name, err)
	}
	object, err := inspectionObject(output, "container")
	var container ContainerInspection
	if err == nil {
		err = json.Unmarshal(object, &container)
	}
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
	// Podman documents exit 1 for an absent container.
	if errors.As(existsErr, &exitErr) && exitErr.ExitCode() == 1 {
		return fmt.Errorf("%q: %w", name, ErrContainerMissing)
	}
	return inspectErr
}
