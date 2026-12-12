package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

// StopPodman is the backend required to verify and stop Services.
type StopPodman interface {
	ServiceInspector
	StopContainer(ctx context.Context, target podman.ContainerInspection) error
}

// RestartPodman is the backend required to verify and restart Services.
type RestartPodman interface {
	ServiceInspector
	RestartContainer(ctx context.Context, target podman.ContainerInspection) error
	StartContainer(ctx context.Context, target podman.ContainerInspection) error
}

// RemovePodman is the backend required to verify and remove Services.
type RemovePodman interface {
	ServiceInspector
	RemoveContainer(ctx context.Context, target podman.ContainerInspection) error
}

// LifecycleResult reports the outcome for one selected Service.
type LifecycleResult struct {
	Name   string
	Status string
}

// StopResult reports the outcome for one selected Service.
type StopResult = LifecycleResult

// StopProject stops all or selected Services after checking project and container ownership.
func StopProject(ctx context.Context, adapter StopPodman, project *config.Project, selected []string, report func(StopResult)) error {
	return mutateServices(ctx, adapter, project, selected, report, serviceMutation{"stop", "stopped", adapter.StopContainer})
}

// RestartServices restarts explicitly selected Services after verifying every target.
func RestartServices(ctx context.Context, adapter RestartPodman, project *config.Project, selected []string, report func(LifecycleResult)) error {
	restart := func(ctx context.Context, target podman.ContainerInspection) error {
		running, err := target.IsRunning()
		if err != nil {
			return err
		}
		if running {
			return adapter.RestartContainer(ctx, target)
		}
		// Podman restart requires dependencies such as the infra container
		// to be running already. Podman start brings up those dependencies.
		return adapter.StartContainer(ctx, target)
	}
	return mutateServices(ctx, adapter, project, selected, report, serviceMutation{"restart", "restarted", restart})
}

// RemoveServices removes explicitly selected Service containers after verifying every target.
func RemoveServices(ctx context.Context, adapter RemovePodman, project *config.Project, selected []string, report func(LifecycleResult)) error {
	return mutateServices(ctx, adapter, project, selected, report, serviceMutation{"remove", "removed", adapter.RemoveContainer})
}

type serviceMutation struct {
	verb, completed string
	apply           func(context.Context, podman.ContainerInspection) error
}

func mutateServices(ctx context.Context, adapter ServiceInspector, project *config.Project, selected []string, report func(LifecycleResult), mutation serviceMutation) error {
	if mutation.verb != "stop" && len(selected) == 0 {
		return fmt.Errorf("%s requires at least one service name", mutation.verb)
	}
	names, err := serviceNames(project, selected)
	if err != nil {
		return err
	}
	results := make([]LifecycleResult, 0, len(names))
	seen := make(map[string]bool)
	for _, name := range names {
		if !seen[name] {
			results = append(results, LifecycleResult{Name: name, Status: "skipped"})
			seen[name] = true
		}
	}
	err = projectstate.WithLifecycle(ctx, project.Directory, func(lifecycle projectstate.Lifecycle) error {
		return mutateServicesWithLock(ctx, adapter, project, lifecycle.ID, results, mutation)
	})
	if report != nil {
		for _, result := range results {
			report(result)
		}
	}
	return err
}

func mutateServicesWithLock(ctx context.Context, adapter ServiceInspector, project *config.Project, projectID string, results []LifecycleResult, mutation serviceMutation) error {
	pod, err := verifyProjectPod(ctx, adapter, project)
	switch {
	case errors.Is(err, podman.ErrPodMissing):
		if mutation.verb == "remove" {
			// Check the selected names for conflicts even when there is no pod.
			// With no pod ID, no existing container can pass the membership check.
			pod.inspection.Name = project.Pod.Name
		} else {
			for i := range results {
				results[i].Status = "missing pod"
			}
			if mutation.verb == "restart" {
				return fmt.Errorf("%w; use apc start to create the project pod and Services", err)
			}
			return nil
		}
	case err != nil:
		return err
	case pod.projectID != projectID:
		return fmt.Errorf("project identity changed before %s", mutation.verb)
	case mutation.verb != "stop" && !podman.IsFullID(pod.inspection.ID):
		return errors.New("could not verify full project pod ID")
	}

	targets, err := preflightServiceMutation(ctx, adapter, pod, results, mutation.verb)
	if err != nil || len(targets) == 0 {
		return err
	}
	current, err := projectstate.Read(project.Directory)
	if err != nil {
		return err
	}
	if current.ID != projectID {
		return fmt.Errorf("project identity changed during %s", mutation.verb)
	}

	var failures []error
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		result := target.result
		if err := mutation.apply(ctx, target.container); err != nil {
			result.Status = "failed to " + mutation.verb
			failures = append(failures, fmt.Errorf("service %q: %w", result.Name, err))
		} else {
			result.Status = mutation.completed
		}
	}
	return errors.Join(failures...)
}

type lifecycleTarget struct {
	container podman.ContainerInspection
	result    *LifecycleResult
}

func preflightServiceMutation(ctx context.Context, adapter ServiceInspector, pod verifiedPod, results []LifecycleResult, operation string) ([]lifecycleTarget, error) {
	var targets []lifecycleTarget
	var failures []error
	for i := range results {
		result := &results[i]
		container, err := pod.inspectService(ctx, adapter, result.Name)
		switch {
		case errors.Is(err, podman.ErrContainerMissing):
			result.Status = "missing container"
			if pod.inspection.ID == "" {
				result.Status = "missing pod"
			}
			if operation == "restart" {
				failures = append(failures, err)
			}
		case err != nil:
			result.Status = "failed preflight"
			failures = append(failures, fmt.Errorf("service %q: %w", result.Name, err))
		default:
			status, err := serviceMutationStatus(container, operation)
			if err != nil {
				result.Status = "failed preflight"
				failures = append(failures, fmt.Errorf("service %q: %w", result.Name, err))
				continue
			}
			if status == "" {
				targets = append(targets, lifecycleTarget{container: container, result: result})
			} else {
				result.Status = status
			}
		}
	}
	return targets, errors.Join(failures...)
}

// serviceMutationStatus returns an empty status when the container needs mutation.
func serviceMutationStatus(container podman.ContainerInspection, operation string) (string, error) {
	if !container.HasFullID() {
		return "", errors.New("could not verify full container ID")
	}
	if operation == "remove" {
		return "", nil
	}
	status, err := container.Status()
	if err != nil {
		return "", err
	}
	switch status {
	case "running":
		return "", nil
	case "stopping":
		if operation == "stop" {
			return "", nil
		}
	case "configured", "created", "initialized", "exited", "stopped":
		if operation == "stop" {
			return "already stopped", nil
		}
		return "", nil
	case "paused":
		if operation == "stop" {
			return "", errors.New("container is paused; unpause it with Podman before stopping it")
		}
		return "", errors.New("container is paused; unpause it with Podman before restarting it")
	}
	if operation == "stop" {
		return "", errors.New("could not verify a stoppable container state")
	}
	return "", errors.New("could not verify a restartable container state")
}
