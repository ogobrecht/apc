package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

type podLifecycleInspector interface {
	PodInspector
	InspectExactContainer(context.Context, string) (podman.ContainerInspection, error)
}

// RestartProjectPodman is the backend required for pod and Service restart.
type RestartProjectPodman interface {
	RestartPodman
	podLifecycleInspector
	ClientBackend(context.Context) (string, error)
	RestartPod(ctx context.Context, id string) error
}

// RemoveProjectPodman is the backend required for pod and Service removal.
type RemoveProjectPodman interface {
	RemovePodman
	podLifecycleInspector
	RemovePod(ctx context.Context, id string) error
}

type podMutation struct {
	allowMissingPod bool
	successStatus   string
	preflight       func(context.Context, projectstate.Lifecycle, verifiedPod) ([]podMemberState, error)
	apply           func(context.Context, string) error
}

// RestartProject restarts the whole project pod or the explicitly selected Services.
func RestartProject(ctx context.Context, adapter RestartProjectPodman, project *config.Project, selected []string, report func(LifecycleResult)) error {
	if len(selected) != 0 {
		return RestartServices(ctx, adapter, project, selected, report)
	}
	return mutateProjectPod(ctx, adapter, project, report, podMutation{
		successStatus: "restarted",
		preflight: func(ctx context.Context, lifecycle projectstate.Lifecycle, pod verifiedPod) ([]podMemberState, error) {
			return preflightPodRestart(ctx, adapter, lifecycle, pod)
		},
		apply: adapter.RestartPod,
	})
}

// RemoveProject removes the whole project pod or the explicitly selected Services.
func RemoveProject(ctx context.Context, adapter RemoveProjectPodman, project *config.Project, selected []string, report func(LifecycleResult)) error {
	if len(selected) != 0 {
		return RemoveServices(ctx, adapter, project, selected, report)
	}
	return mutateProjectPod(ctx, adapter, project, report, podMutation{
		allowMissingPod: true,
		successStatus:   "removed",
		apply:           adapter.RemovePod,
	})
}

func mutateProjectPod(ctx context.Context, adapter podLifecycleInspector, project *config.Project, report func(LifecycleResult), mutation podMutation) error {
	result := LifecycleResult{Name: project.Pod.Name, Pod: true}
	err := projectstate.WithLifecycle(ctx, project.Pod.Name, func(lifecycle projectstate.Lifecycle) error {
		pod, err := verifyProjectPod(ctx, adapter, project)
		if errors.Is(err, podman.ErrPodMissing) {
			if mutation.allowMissingPod {
				result.Status = "missing pod"
				return nil
			}
			return fmt.Errorf("%w; use apc start to create the project pod and Services", err)
		}
		if err != nil {
			return err
		}
		if !podman.IsFullID(pod.inspection.ID) {
			return errors.New("could not verify full project pod ID")
		}
		if mutation.preflight != nil {
			if _, err := mutation.preflight(ctx, lifecycle, pod); err != nil {
				return err
			}
		}

		// Podman accepts a positional ID. Verify that it still resolves to
		// this exact pod, then repeat member and Client launch checks.
		current, err := adapter.InspectPod(ctx, pod.inspection.ID)
		if err != nil {
			return err
		}
		if current.ID != pod.inspection.ID {
			return errors.New("verified project pod changed during preflight")
		}
		pod, err = checkProjectPod(current, project.Pod.Name)
		if err != nil {
			return err
		}
		var members []podMemberState
		if mutation.preflight != nil {
			members, err = mutation.preflight(ctx, lifecycle, pod)
			if err != nil {
				return err
			}
		} else {
			for _, entry := range current.Containers {
				if podman.IsFullID(entry.ID) {
					members = append(members, podMemberState{
						id: entry.ID, name: entry.Name, before: podman.RuntimeState{Status: entry.State},
					})
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := mutation.apply(ctx, current.ID); err != nil {
			return errors.Join(err, observePodMutation(ctx, adapter, current, members))
		}
		result.Status = mutation.successStatus
		return nil
	})
	if report != nil && result.Status != "" {
		report(result)
	}
	return err
}

func preflightPodRestart(ctx context.Context, adapter RestartProjectPodman, lifecycle projectstate.Lifecycle, pod verifiedPod) ([]podMemberState, error) {
	if err := checkPendingClientLaunches(ctx, lifecycle, adapter.ClientBackend); err != nil {
		return nil, err
	}
	return inspectPodMembers(ctx, adapter, pod)
}

func checkPendingClientLaunches(ctx context.Context, lifecycle projectstate.Lifecycle, identifyBackend func(context.Context) (string, error)) error {
	launches, err := updateClientLaunches(ctx, lifecycle, "", nil)
	if err != nil {
		return err
	}
	if len(launches) == 0 {
		return nil
	}
	backend, err := identifyBackend(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, token := range slices.Sorted(maps.Keys(launches)) {
		if launch := launches[token]; launch.Backend == backend {
			failures = append(failures, fmt.Errorf("Client launch %q (%s) remains unresolved", launch.Name, token))
		}
	}
	return errors.Join(failures...)
}

type podMemberState struct {
	id, name string
	before   podman.RuntimeState
}

func inspectPodMembers(ctx context.Context, adapter podLifecycleInspector, pod verifiedPod) ([]podMemberState, error) {
	inspection := pod.inspection

	var members []podMemberState
	var failures []error
	seen := make(map[string]bool, len(inspection.Containers))
	for _, entry := range inspection.Containers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !podman.IsFullID(entry.ID) || seen[entry.ID] {
			failures = append(failures, fmt.Errorf("could not verify unique full ID for pod member %q", entry.ID))
			continue
		}
		seen[entry.ID] = true
		member, err := adapter.InspectExactContainer(ctx, entry.ID)
		if err != nil {
			failures = append(failures, fmt.Errorf("inspect pod member %s: %w", entry.ID, err))
			continue
		}
		if member.ID != entry.ID || member.PodID != inspection.ID || member.Name == "" {
			failures = append(failures, fmt.Errorf("could not verify project pod membership for %q (%s)", member.Name, member.ID))
			continue
		}
		labels := member.Config.Labels
		if member.ID != inspection.InfraContainerID && labels["managed_by"] == "apc" && labels["apc.role"] == "client" {
			failures = append(failures, checkPodClientState(member))
		}
		state, _ := member.RuntimeState()
		members = append(members, podMemberState{id: member.ID, name: member.Name, before: state})
	}
	return members, errors.Join(failures...)
}

func checkPodClientState(member podman.ContainerInspection) error {
	// Status returns an empty status on an inspection error.
	status, _ := member.Status()
	switch status {
	case "running":
		return fmt.Errorf("Client %q (%s) is running", member.Name, member.ID)
	case "configured", "created", "initialized", "exited", "stopped":
		return fmt.Errorf("inactive Client %q (%s) remains in the pod; remove it before restarting", member.Name, member.ID)
	default:
		return fmt.Errorf("could not verify an inactive state for Client %q (%s)", member.Name, member.ID)
	}
}

// Observe the original IDs after a failed mutation. A missing or unreadable
// member never authorizes another mutation.
func observePodMutation(ctx context.Context, adapter podLifecycleInspector, pod podman.PodInspection, members []podMemberState) error {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()

	var changes []error
	current, err := adapter.InspectPod(check, pod.ID)
	switch {
	case errors.Is(err, podman.ErrPodMissing):
		changes = append(changes, fmt.Errorf("verified pod %s is now absent", pod.ID))
	case err == nil && current.ID == pod.ID && pod.State != "" && current.State != "" && current.State != pod.State:
		changes = append(changes, fmt.Errorf("pod %q (%s) changed state from %s to %s", pod.Name, pod.ID, pod.State, current.State))
	}
	for _, before := range members {
		if check.Err() != nil {
			break
		}
		after, err := adapter.InspectExactContainer(check, before.id)
		switch {
		case errors.Is(err, podman.ErrContainerMissing):
			changes = append(changes, fmt.Errorf("pod member %q (%s) is now absent", before.name, before.id))
		case err == nil && after.ID == before.id && after.PodID == pod.ID:
			oldState := before.before
			state, newErr := after.RuntimeState()
			if oldState.Status == "" || newErr != nil {
				continue
			}
			if state.Status != oldState.Status {
				changes = append(changes, fmt.Errorf("pod member %q (%s) changed state from %s to %s", before.name, before.id, oldState.Status, state.Status))
			} else if state.Status == "running" && !oldState.StartedAt.IsZero() && state.StartedAt.After(oldState.StartedAt) {
				changes = append(changes, fmt.Errorf("pod member %q (%s) started again", before.name, before.id))
			}
		}
	}
	return errors.Join(changes...)
}
