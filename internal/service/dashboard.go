package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

// Dashboard provides read-only queries for one configured project.
type Dashboard struct {
	adapter ServiceInspector
	project *config.Project
}

// DashboardSnapshot describes the configured pod and Services with their observed states.
type DashboardSnapshot struct {
	PodName   string
	PodStatus string
	Services  []DashboardService
}

// DashboardService describes one configured Service and its observed container status.
type DashboardService struct {
	Name   string
	Status string
}

// NewDashboard binds dashboard queries to the loaded project and Podman backend.
func NewDashboard(adapter ServiceInspector, project *config.Project) Dashboard {
	return Dashboard{adapter: adapter, project: project}
}

// Configured returns the configured pod and sorted Services before runtime inspection.
func (d Dashboard) Configured() DashboardSnapshot {
	snapshot := DashboardSnapshot{PodName: d.project.Pod.Name, PodStatus: "unknown"}
	for _, name := range sortedServiceNames(d.project) {
		snapshot.Services = append(snapshot.Services, DashboardService{Name: name, Status: "unknown"})
	}
	return snapshot
}

// Refresh reads verified runtime state. Unverified observations are returned as
// unknown alongside any error, and confirmed absence is represented as missing.
func (d Dashboard) Refresh(ctx context.Context) (DashboardSnapshot, error) {
	snapshot := d.Configured()
	pod, err := verifyProjectPod(ctx, d.adapter, d.project)
	if errors.Is(err, podman.ErrPodMissing) {
		snapshot.PodStatus = "missing"
		for i := range snapshot.Services {
			snapshot.Services[i].Status = "missing"
		}
		return snapshot, nil
	}
	if err != nil {
		return snapshot, err
	}
	snapshot.PodStatus = pod.inspection.State
	if snapshot.PodStatus == "" {
		snapshot.PodStatus = "present"
	}

	var failures []error
	for i := range snapshot.Services {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		entry := &snapshot.Services[i]
		container, err := pod.inspectService(ctx, d.adapter, entry.Name)
		switch {
		case errors.Is(err, podman.ErrContainerMissing):
			entry.Status = "missing"
			continue
		case err != nil:
			failures = append(failures, err)
			continue
		}
		status, err := container.Status()
		if err != nil {
			failures = append(failures, fmt.Errorf("service %q: %w", entry.Name, err))
			continue
		}
		entry.Status = status
	}
	return snapshot, errors.Join(failures...)
}

// Inspect returns one Service's original JSON after fresh ownership and membership checks.
func (d Dashboard) Inspect(ctx context.Context, name string) (json.RawMessage, error) {
	objects, _, err := InspectProjectServices(ctx, d.adapter, d.project, []string{name})
	if err != nil {
		return nil, err
	}
	// A successful explicit selection returns one object per requested Service.
	return objects[0], nil
}
