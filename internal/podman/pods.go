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

// InspectPod reads one pod from the selected Podman backend.
func (cli CLI) InspectPod(ctx context.Context, name string) (PodInspection, error) {
	const timeout = 30 * time.Second
	output, err := cli.run(ctx, timeout, "pod", "inspect", "--", name)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// Inspect can fail for reasons other than absence. Use the
			// documented exit status of pod exists to distinguish them.
			_, existsErr := cli.run(ctx, timeout, "pod", "exists", "--", name)
			if errors.As(existsErr, &exitErr) && exitErr.ExitCode() == 1 {
				return PodInspection{}, fmt.Errorf("pod %q is missing", name)
			}
			if ctx.Err() != nil {
				return PodInspection{}, fmt.Errorf("inspect pod %q: %w", name, ctx.Err())
			}
		}
		return PodInspection{}, err
	}
	pod, err := decodePodInspection(output)
	if err != nil {
		return PodInspection{}, fmt.Errorf("decode pod inspection for %q: %w", name, err)
	}
	return pod, nil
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
