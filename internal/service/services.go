package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

// ServiceInspector reads pod and container observations from the selected backend.
type ServiceInspector interface {
	PodInspector
	InspectContainer(ctx context.Context, name string) (podman.ContainerInspection, error)
}

// InspectProjectServices verifies the selected Services and returns their original
// inspection objects. Skipped names are returned for implicit selection, even on failure.
func InspectProjectServices(ctx context.Context, adapter ServiceInspector, project *config.Project, names []string) ([]json.RawMessage, []string, error) {
	selected, skipped, err := selectServices(ctx, adapter, project, names)
	if err != nil {
		return nil, skipped, err
	}
	objects := make([]json.RawMessage, 0, len(selected))
	for _, service := range selected {
		objects = append(objects, service.container.JSON)
	}
	return objects, skipped, nil
}

type verifiedService struct {
	name      string
	container podman.ContainerInspection
}

func selectServices(ctx context.Context, adapter ServiceInspector, project *config.Project, names []string) ([]verifiedService, []string, error) {
	explicit := len(names) != 0
	names, err := serviceNames(project, names)
	if err != nil {
		return nil, nil, err
	}

	pod, err := verifyProjectPod(ctx, adapter, project)
	if err != nil {
		return nil, nil, err
	}
	var selected []verifiedService
	var missing []string
	var failures []error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		container, err := pod.inspectService(ctx, adapter, name)
		switch {
		case errors.Is(err, podman.ErrContainerMissing):
			missing = append(missing, name)
		case err != nil:
			failures = append(failures, err)
		default:
			selected = append(selected, verifiedService{name: name, container: container})
		}
	}
	var skipped []string
	switch {
	case !explicit:
		skipped = missing
		if len(missing) == len(names) {
			failures = append(failures, errors.New("no configured service containers exist"))
		}
	case len(missing) != 0:
		failures = append(failures, fmt.Errorf("missing service containers: %q", missing))
	}
	if err := errors.Join(failures...); err != nil {
		return nil, skipped, err
	}
	return selected, skipped, nil
}

func (p verifiedPod) inspectService(ctx context.Context, adapter ServiceInspector, name string) (podman.ContainerInspection, error) {
	expectedName := p.inspection.Name + "-" + name
	container, err := adapter.InspectContainer(ctx, expectedName)
	if err != nil {
		return podman.ContainerInspection{}, fmt.Errorf("inspect service %q: %w", name, err)
	}
	labels := container.Config.Labels
	if container.Name != expectedName || labels["managed_by"] != "apc" ||
		labels["apc.project_id"] != p.projectID || labels["apc.role"] != "service" || labels["apc.name"] != name {
		return podman.ContainerInspection{}, fmt.Errorf("service %q container %q has an ownership conflict: expected the container name and matching APC service labels", name, expectedName)
	}
	if !p.hasServiceMember(container) {
		return podman.ContainerInspection{}, fmt.Errorf("service %q container %q has an ownership conflict: membership in verified pod %q could not be established", name, expectedName, p.inspection.Name)
	}
	return container, nil
}

func (p verifiedPod) hasServiceMember(container podman.ContainerInspection) bool {
	pod := p.inspection
	if pod.ID == "" || container.PodID != pod.ID || container.ID == "" || container.ID == pod.InfraContainerID {
		return false
	}
	return slices.ContainsFunc(pod.Containers, func(member podman.PodContainer) bool {
		return member.ID == container.ID
	})
}

func serviceNames(project *config.Project, names []string) ([]string, error) {
	if len(names) == 0 {
		return sortedServiceNames(project), nil
	}
	var unknown []string
	for _, name := range names {
		if _, configured := project.Services[name]; !configured {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) != 0 {
		return nil, fmt.Errorf("unknown services: %q", unknown)
	}
	return names, nil
}

func sortedServiceNames(project *config.Project) []string {
	return slices.Sorted(maps.Keys(project.Services))
}
