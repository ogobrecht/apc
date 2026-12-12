package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

// StopPodman is the backend required to verify and stop Services.
type StopPodman interface {
	ServiceInspector
	StopContainer(ctx context.Context, target podman.ContainerInspection) error
}

// StopResult reports the outcome for one selected Service.
type StopResult struct {
	Name   string
	Status string
}

// StopProject stops all or selected Services after checking project and container ownership.
func StopProject(ctx context.Context, adapter StopPodman, project *config.Project, selected []string, report func(StopResult)) error {
	names, err := serviceNames(project, selected)
	if err != nil {
		return err
	}
	results := make([]StopResult, 0, len(names))
	seen := make(map[string]bool)
	for _, name := range names {
		if !seen[name] {
			results = append(results, StopResult{Name: name, Status: "skipped"})
			seen[name] = true
		}
	}
	err = projectstate.WithLifecycle(ctx, project.Directory, func(lifecycle projectstate.Lifecycle) error {
		return stopWithLock(ctx, adapter, project, lifecycle.ID, results)
	})
	if report != nil {
		for _, result := range results {
			report(result)
		}
	}
	return err
}

func stopWithLock(ctx context.Context, adapter StopPodman, project *config.Project, projectID string, results []StopResult) error {
	pod, err := verifyProjectPod(ctx, adapter, project)
	if errors.Is(err, podman.ErrPodMissing) {
		for i := range results {
			results[i].Status = "missing pod"
		}
		return nil
	}
	if err != nil {
		return err
	}
	if pod.projectID != projectID {
		return errors.New("project identity changed before stop")
	}

	targets := make([]podman.ContainerInspection, len(results))
	var failures []error
	for i := range results {
		result := &results[i]
		target, status, err := inspectStopTarget(ctx, adapter, pod, result.Name)
		if err != nil {
			result.Status = "failed preflight"
			failures = append(failures, fmt.Errorf("service %q: %w", result.Name, err))
			continue
		}
		result.Status = status
		targets[i] = target
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	if !slices.ContainsFunc(targets, podman.ContainerInspection.HasFullID) {
		return nil
	}
	current, err := projectstate.Read(project.Directory)
	if err != nil {
		return err
	}
	if current.ID != projectID {
		return errors.New("project identity changed during stop")
	}

	for i, target := range targets {
		if target.ID == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		result := &results[i]
		if err := adapter.StopContainer(ctx, target); err != nil {
			result.Status = "failed to stop"
			failures = append(failures, fmt.Errorf("service %q: %w", result.Name, err))
		} else {
			result.Status = "stopped"
		}
	}
	return errors.Join(failures...)
}

func inspectStopTarget(ctx context.Context, adapter ServiceInspector, pod verifiedPod, name string) (podman.ContainerInspection, string, error) {
	container, err := pod.inspectService(ctx, adapter, name)
	if errors.Is(err, podman.ErrContainerMissing) {
		return podman.ContainerInspection{}, "missing container", nil
	}
	if err != nil {
		return podman.ContainerInspection{}, "", err
	}
	if !container.HasFullID() {
		return podman.ContainerInspection{}, "", errors.New("could not verify full container ID")
	}
	status, err := container.Status()
	if err != nil {
		return podman.ContainerInspection{}, "", err
	}
	switch status {
	case "running", "stopping":
		return container, "skipped", nil
	case "configured", "created", "initialized", "exited", "stopped":
		return podman.ContainerInspection{}, "already stopped", nil
	case "paused":
		return podman.ContainerInspection{}, "", errors.New("container is paused; unpause it with Podman before stopping it")
	default:
		return podman.ContainerInspection{}, "", errors.New("could not verify a stoppable container state")
	}
}
