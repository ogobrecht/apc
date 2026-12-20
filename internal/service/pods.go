package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

// PodInspector reads pod observations from the selected backend.
type PodInspector interface {
	InspectPod(ctx context.Context, name string) (podman.PodInspection, error)
}

type verifiedPod struct {
	inspection podman.PodInspection
}

// InspectProjectPod returns the original inspection object for the selected project pod.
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
	return checkProjectPod(pod, name)
}

func checkProjectPod(pod podman.PodInspection, name string) (verifiedPod, error) {
	if pod.Name != name || pod.Labels["managed_by"] != "apc" {
		return verifiedPod{}, fmt.Errorf("pod %q conflicts with the project pod: expected that name and the managed_by=apc label", name)
	}
	return verifiedPod{inspection: pod}, nil
}
