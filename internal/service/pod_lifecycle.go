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
	RestartPod(ctx context.Context, id string) error
}

// RemoveProjectPodman is the backend required for pod and Service removal.
type RemoveProjectPodman interface {
	RemovePodman
	podLifecycleInspector
	RemovePod(ctx context.Context, id string) error
}

type podMutation struct {
	allowMissingPod      bool
	allowInactiveClients bool
	successStatus        string
	apply                func(context.Context, string) error
}

// RestartProject restarts the whole project pod or the explicitly selected Services.
func RestartProject(ctx context.Context, adapter RestartProjectPodman, project *config.Project, selected []string, report func(LifecycleResult)) error {
	if len(selected) != 0 {
		return RestartServices(ctx, adapter, project, selected, report)
	}
	return mutateProjectPod(ctx, adapter, project, report, podMutation{
		successStatus: "restarted",
		apply:         adapter.RestartPod,
	})
}

// RemoveProject removes the whole project pod or the explicitly selected Services.
func RemoveProject(ctx context.Context, adapter RemoveProjectPodman, project *config.Project, selected []string, report func(LifecycleResult)) error {
	if len(selected) != 0 {
		return RemoveServices(ctx, adapter, project, selected, report)
	}
	return mutateProjectPod(ctx, adapter, project, report, podMutation{
		allowMissingPod:      true,
		allowInactiveClients: true,
		successStatus:        "removed",
		apply:                adapter.RemovePod,
	})
}

func mutateProjectPod(ctx context.Context, adapter podLifecycleInspector, project *config.Project, report func(LifecycleResult), mutation podMutation) error {
	result := LifecycleResult{Name: project.Pod.Name, Pod: true}
	err := projectstate.WithLifecycle(ctx, project.Directory, func(lifecycle projectstate.Lifecycle) error {
		pod, err := verifyProjectPod(ctx, adapter, project)
		if errors.Is(err, podman.ErrPodMissing) {
			if lifecycle.HasIdentity() {
				if err := checkPendingClientLaunches(ctx, lifecycle); err != nil {
					return err
				}
			}
			if mutation.allowMissingPod {
				result.Status = "missing pod"
				return nil
			}
			return fmt.Errorf("%w; use apc start to create the project pod and Services", err)
		}
		if err != nil {
			return err
		}
		if pod.projectID != lifecycle.ID {
			return errors.New("project identity changed before pod preflight")
		}
		if !podman.IsFullID(pod.inspection.ID) {
			return errors.New("could not verify full project pod ID")
		}
		if _, err := preflightPodMutation(ctx, adapter, lifecycle, pod, mutation.allowInactiveClients); err != nil {
			return err
		}

		// Podman accepts a positional ID. Verify that it still resolves to
		// this exact pod, then repeat member and Client launch checks.
		current, err := adapter.InspectPod(ctx, pod.inspection.ID)
		if err != nil {
			return err
		}
		if current.ID != pod.inspection.ID || current.InfraContainerID != pod.inspection.InfraContainerID {
			return errors.New("verified project pod or its infra container changed during preflight")
		}
		pod, err = checkPodOwnership(current, project.Pod.Name, lifecycle.ID)
		if err != nil {
			return err
		}
		members, err := preflightPodMutation(ctx, adapter, lifecycle, pod, mutation.allowInactiveClients)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := mutation.apply(ctx, current.ID); err != nil {
			return errors.Join(err, observePodMutation(ctx, adapter, current.ID, members))
		}
		result.Status = mutation.successStatus
		return nil
	})
	if report != nil && result.Status != "" {
		report(result)
	}
	return err
}

func checkPendingClientLaunches(ctx context.Context, lifecycle projectstate.Lifecycle) error {
	launches, err := updateClientLaunches(ctx, lifecycle, "", nil)
	if err != nil {
		return err
	}
	var failures []error
	for _, token := range slices.Sorted(maps.Keys(launches)) {
		failures = append(failures, fmt.Errorf("Client launch %q (%s) remains unresolved", launches[token].Name, token))
	}
	return errors.Join(failures...)
}

func preflightPodMutation(ctx context.Context, adapter podLifecycleInspector, lifecycle projectstate.Lifecycle, pod verifiedPod, allowInactiveClients bool) ([]podman.ContainerInspection, error) {
	if err := checkPendingClientLaunches(ctx, lifecycle); err != nil {
		return nil, err
	}
	inspection := pod.inspection
	infraID := inspection.InfraContainerID
	if !podman.IsFullID(infraID) || !slices.ContainsFunc(inspection.Containers, func(member podman.PodContainer) bool {
		return member.ID == infraID
	}) {
		return nil, errors.New("could not verify infra membership in the project pod")
	}

	var members []podman.ContainerInspection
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
			failures = append(failures, fmt.Errorf("could not verify project pod membership for %q (%s)", member.Name, entry.ID))
			continue
		}
		if err := checkPodMember(pod, member, allowInactiveClients); err != nil {
			failures = append(failures, err)
			continue
		}
		members = append(members, member)
	}
	return members, errors.Join(failures...)
}

func checkPodMember(pod verifiedPod, member podman.ContainerInspection, allowInactiveClients bool) error {
	if member.ID == pod.inspection.InfraContainerID {
		return nil
	}

	labels := member.Config.Labels
	name := labels["apc.name"]
	owned := labels["managed_by"] == "apc" && labels["apc.project_id"] == pod.projectID && name != ""
	role := labels["apc.role"]
	isService := role == "service" && member.Name == pod.inspection.Name+"-"+name
	isClient := role == "client"
	switch {
	case owned && isService:
		return nil
	case owned && isClient:
		return checkPodClientState(member, allowInactiveClients)
	default:
		return fmt.Errorf("unrecognized pod member %q (%s)", member.Name, member.ID)
	}
}

func checkPodClientState(member podman.ContainerInspection, allowInactiveClients bool) error {
	// Status returns an empty status on an inspection error.
	status, _ := member.Status()
	switch status {
	case "running":
		return fmt.Errorf("Client %q (%s) is running", member.Name, member.ID)
	case "configured", "created", "initialized", "exited", "stopped":
		if allowInactiveClients {
			return nil
		}
		return fmt.Errorf("inactive Client %q (%s) remains in the pod; remove it before restarting", member.Name, member.ID)
	default:
		return fmt.Errorf("could not verify an inactive state for Client %q (%s)", member.Name, member.ID)
	}
}

// Observe the original IDs after a failed mutation. A missing or unreadable
// member never authorizes another mutation.
func observePodMutation(ctx context.Context, adapter podLifecycleInspector, podID string, members []podman.ContainerInspection) error {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()

	var changes []error
	if _, err := adapter.InspectPod(check, podID); errors.Is(err, podman.ErrPodMissing) {
		changes = append(changes, fmt.Errorf("verified pod %s is now absent", podID))
	}
	for _, before := range members {
		if check.Err() != nil {
			break
		}
		after, err := adapter.InspectExactContainer(check, before.ID)
		switch {
		case errors.Is(err, podman.ErrContainerMissing):
			changes = append(changes, fmt.Errorf("pod member %q (%s) is now absent", before.Name, before.ID))
		case err == nil && after.ID == before.ID && after.PodID == podID:
			oldState, oldErr := before.RuntimeState()
			state, newErr := after.RuntimeState()
			if oldErr != nil || newErr != nil {
				continue
			}
			if state.Status != oldState.Status {
				changes = append(changes, fmt.Errorf("pod member %q (%s) changed state from %s to %s", before.Name, before.ID, oldState.Status, state.Status))
			} else if state.Status == "running" && !oldState.StartedAt.IsZero() && state.StartedAt.After(oldState.StartedAt) {
				changes = append(changes, fmt.Errorf("pod member %q (%s) started again", before.Name, before.ID))
			}
		}
	}
	return errors.Join(changes...)
}
