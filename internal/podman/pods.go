package podman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"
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

// PodContainer identifies a container listed in a pod inspection.
type PodContainer struct {
	ID string `json:"Id"`
}

const inspectionTimeout = 30 * time.Second

// podman pod exists returns 1 for an absent pod.
const podMissingExitCode = 1

// InspectPod reads one pod from the selected Podman backend.
func (cli CLI) InspectPod(ctx context.Context, name string) (PodInspection, error) {
	output, err := cli.run(ctx, inspectionTimeout, "pod", "inspect", "--", name)
	if err != nil {
		return PodInspection{}, cli.diagnosePodInspectError(ctx, name, err)
	}
	pod, err := decodePodInspection(output)
	if err != nil {
		return PodInspection{}, fmt.Errorf("decode pod inspection for %q: %w", name, err)
	}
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
	if errors.As(existsErr, &existsExitErr) && existsExitErr.ExitCode() == podMissingExitCode {
		return fmt.Errorf("pod %q is missing", name)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("inspect pod %q: %w", name, err)
	}
	return inspectErr
}

func decodePodInspection(data []byte) (PodInspection, error) {
	object, err := inspectionObject(data, "pod")
	if err != nil {
		return PodInspection{}, err
	}
	var pod PodInspection
	if err := json.Unmarshal(object, &pod); err != nil {
		return PodInspection{}, err
	}
	pod.JSON = object
	return pod, nil
}

func inspectionObject(data []byte, kind string) (json.RawMessage, error) {
	data = bytes.TrimSpace(data)
	if bytes.HasPrefix(data, []byte("[")) {
		var objects []json.RawMessage
		if err := json.Unmarshal(data, &objects); err != nil {
			return nil, err
		}
		if len(objects) != 1 {
			return nil, fmt.Errorf("expected one %s inspection object, got %d", kind, len(objects))
		}
		data = objects[0]
	}
	if !bytes.HasPrefix(data, []byte("{")) {
		return nil, fmt.Errorf("expected a %s inspection object", kind)
	}
	return data, nil
}
