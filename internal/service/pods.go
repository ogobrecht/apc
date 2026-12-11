package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

// PodInspector reads pod observations from the selected backend.
type PodInspector interface {
	InspectPod(ctx context.Context, name string) (podman.PodInspection, error)
}

// InspectProjectPod returns the original inspection object after checking project ownership.
func InspectProjectPod(ctx context.Context, adapter PodInspector, project *config.Project) (json.RawMessage, error) {
	name := project.Pod.Name
	pod, err := adapter.InspectPod(ctx, name)
	if err != nil {
		return nil, err
	}
	state, err := projectstate.Read(project.Directory)
	if errors.Is(err, projectstate.ErrMissing) {
		return nil, fmt.Errorf("verify pod %q: %w; if project identity is lost, remove the old pod directly with Podman before creating a new one with APC", name, err)
	}
	if err != nil {
		return nil, fmt.Errorf("verify pod %q: %w", name, err)
	}
	if pod.Name != name || pod.Labels["managed_by"] != "apc" || pod.Labels["apc.project_id"] != state.ID {
		return nil, fmt.Errorf("pod %q has an ownership conflict: expected the project pod name and matching managed_by and apc.project_id labels", name)
	}
	return pod.JSON, nil
}
