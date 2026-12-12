package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
)

// PodInspection holds the reported identity, membership, and original JSON for one pod.
type PodInspection struct {
	ID               string            `json:"Id"`
	Name             string            `json:"Name"`
	Labels           map[string]string `json:"Labels"`
	InfraContainerID string            `json:"InfraContainerID"`
	Containers       []PodContainer    `json:"Containers"`
	JSON             json.RawMessage   `json:"-"`
}

// ErrPodMissing indicates that Podman confirmed a pod is absent.
var ErrPodMissing = errors.New("is missing")

// PodContainer identifies a container listed in a pod inspection.
type PodContainer struct {
	ID    string `json:"Id"`
	State string `json:"State"`
}

// InspectPod reads one pod from the selected Podman backend.
func (cli CLI) InspectPod(ctx context.Context, name string) (PodInspection, error) {
	output, err := cli.run(ctx, inspectionTimeout, "pod", "inspect", "--", name)
	if err != nil {
		return PodInspection{}, cli.diagnosePodInspectError(ctx, name, err)
	}
	var pod PodInspection
	object, err := decodeInspection(output, "pod", &pod)
	if err != nil {
		return PodInspection{}, fmt.Errorf("decode pod inspection for %q: %w", name, err)
	}
	pod.JSON = object
	return pod, nil
}

func (cli CLI) diagnosePodInspectError(ctx context.Context, name string, inspectErr error) error {
	var exitErr *exec.ExitError
	if !errors.As(inspectErr, &exitErr) {
		return inspectErr
	}

	// Use a separate lookup to distinguish an absent pod from other inspect failures.
	_, existsErr := cli.run(ctx, inspectionTimeout, "pod", "exists", "--", name)
	var existsExitErr *exec.ExitError
	if errors.As(existsErr, &existsExitErr) && existsExitErr.ExitCode() == inspectionTargetMissingExitCode {
		return fmt.Errorf("pod %q %w", name, ErrPodMissing)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("inspect pod %q: %w", name, err)
	}
	return inspectErr
}
