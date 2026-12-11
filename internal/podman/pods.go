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

// PodInspection holds the reported name, labels, and original JSON for one pod.
type PodInspection struct {
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels"`
	JSON   json.RawMessage   `json:"-"`
}

const podLookupTimeout = 30 * time.Second

// podman pod exists returns 1 for an absent pod.
const podMissingExitCode = 1

// InspectPod reads one pod from the selected Podman backend.
func (cli CLI) InspectPod(ctx context.Context, name string) (PodInspection, error) {
	output, err := cli.run(ctx, podLookupTimeout, "pod", "inspect", "--", name)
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
	_, existsErr := cli.run(ctx, podLookupTimeout, "pod", "exists", "--", name)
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
	data = bytes.TrimSpace(data)
	if bytes.HasPrefix(data, []byte("[")) {
		var pods []json.RawMessage
		if err := json.Unmarshal(data, &pods); err != nil {
			return PodInspection{}, err
		}
		if len(pods) != 1 {
			return PodInspection{}, fmt.Errorf("expected one pod inspection object, got %d", len(pods))
		}
		data = pods[0]
	}
	if !bytes.HasPrefix(data, []byte("{")) {
		return PodInspection{}, errors.New("expected a pod inspection object")
	}
	var pod PodInspection
	if err := json.Unmarshal(data, &pod); err != nil {
		return PodInspection{}, err
	}
	pod.JSON = data
	return pod, nil
}
