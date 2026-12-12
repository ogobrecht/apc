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

type verifiedPod struct {
	inspection podman.PodInspection
	projectID  string
}

// InspectProjectPod returns the original inspection object after checking project ownership.
func InspectProjectPod(ctx context.Context, adapter PodInspector, project *config.Project) (json.RawMessage, error) {
	pod, err := verifyProjectPod(ctx, adapter, project)
	return pod.inspection.JSON, err
}

func verifyProjectPod(ctx context.Context, adapter PodInspector, project *config.Project) (verifiedPod, error) {
	name := project.Pod.Name
	pod, err := adapter.InspectPod(ctx, name)
	if err != nil {
		return verifiedPod{}, err
	}
	state, err := projectstate.Read(project.Directory)
	if errors.Is(err, projectstate.ErrMissing) {
		return verifiedPod{}, fmt.Errorf("verify pod %q: %w; if project identity is lost, remove the old pod directly with Podman before creating a new one with APC", name, err)
	}
	if err != nil {
		return verifiedPod{}, fmt.Errorf("verify pod %q: %w", name, err)
	}
	return checkPodOwnership(pod, name, state.ID)
}

func checkPodOwnership(pod podman.PodInspection, name, projectID string) (verifiedPod, error) {
	if pod.Name != name || pod.Labels["managed_by"] != "apc" || pod.Labels["apc.project_id"] != projectID {
		return verifiedPod{}, fmt.Errorf("pod %q has an ownership conflict: expected the project pod name and matching managed_by and apc.project_id labels", name)
	}
	return verifiedPod{inspection: pod, projectID: projectID}, nil
}
