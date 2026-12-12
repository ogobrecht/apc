package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/downloads"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

// StartPodman is the backend required to preflight and start Services.
type StartPodman interface {
	ServiceInspector
	ImagePodman
	ImageCommand(ctx context.Context, id string) ([]string, error)
	CreatePod(ctx context.Context, name string, labels map[string]string, ports []string) (string, error)
	CreateService(ctx context.Context, podID, name string, labels map[string]string, image string, command, environment, volumes []string) (string, error)
	StartContainer(ctx context.Context, id string) error
}

// StartResult reports the outcome for one selected Service.
type StartResult struct {
	Name   string
	Status string
	Err    error
}

// StartOptions supplies the shared download workflow and optional reporting.
type StartOptions struct {
	Fetcher downloads.Fetcher
	Report  func(StartResult)
}

// StartProject starts all or selected Services after a project-wide preflight.
func StartProject(ctx context.Context, adapter StartPodman, project *config.Project, selected []string, options StartOptions) error {
	names, err := serviceNames(project, selected)
	if err != nil {
		return err
	}
	results := make([]StartResult, 0, len(names))
	seen := make(map[string]bool)
	for _, name := range names {
		if !seen[name] {
			results = append(results, StartResult{Name: name, Status: "skipped"})
			seen[name] = true
		}
	}

	err = projectstate.WithLifecycle(ctx, project.Directory, func(lifecycle projectstate.Lifecycle) error {
		var initialize func() error
		if !lifecycle.HasIdentity() {
			initialize = func() error { return lifecycle.Initialize(ctx) }
		}
		return startWithLock(ctx, adapter, project, lifecycle.ID, initialize, results, options.Fetcher)
	})
	if options.Report != nil {
		for _, result := range results {
			options.Report(result)
		}
	}
	return err
}

func startWithLock(ctx context.Context, adapter StartPodman, project *config.Project, projectID string, initialize func() error, results []StartResult, fetcher downloads.Fetcher) error {
	ports := allPublishedPorts(project)
	pod, err := preflightStartPod(ctx, adapter, project, projectID, initialize == nil, ports)
	if err != nil {
		return err
	}
	containers, err := preflightStartServices(ctx, adapter, project, pod, results)
	if err != nil {
		return err
	}
	if initialize != nil {
		if err := initialize(); err != nil {
			return err
		}
	}
	if err := prepareStart(ctx, adapter, project, containers, results, fetcher); err != nil {
		return err
	}

	current, err := projectstate.Read(project.Directory)
	if err != nil {
		return err
	}
	if current.ID != projectID {
		return errors.New("project identity changed during start")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pod.inspection.ID == "" {
		id, err := adapter.CreatePod(ctx, project.Pod.Name, podLabels(project, projectID), ports)
		if err != nil {
			return fmt.Errorf("create project pod %q: %w", project.Pod.Name, err)
		}
		pod, err = preflightStartPod(ctx, adapter, project, projectID, true, ports)
		if err != nil {
			return err
		}
		if pod.inspection.ID != id {
			return errors.New("created project pod was replaced before startup")
		}
	}

	var failures []error
	for i, container := range containers {
		result := &results[i]
		switch {
		case container.running:
			result.Status = "already running"
		case ctx.Err() != nil:
			recordStartFailure(result, "skipped", ctx.Err())
		case container.id == "":
			result.Status, err = createAndStartService(ctx, adapter, project, pod, result.Name)
			if err != nil {
				recordStartFailure(result, result.Status, err)
			}
		default:
			if err := adapter.StartContainer(ctx, container.id); err != nil {
				recordStartFailure(result, "failed to start", err)
			} else {
				result.Status = "started"
			}
		}
		failures = append(failures, result.Err)
	}
	return errors.Join(failures...)
}

func allPublishedPorts(project *config.Project) []string {
	var ports []string
	for _, group := range []map[string]config.Container{project.Services, project.Clients} {
		for _, name := range slices.Sorted(maps.Keys(group)) {
			ports = append(ports, group[name].Ports...)
		}
	}
	return ports
}

func podLabels(project *config.Project, id string) map[string]string {
	labels := map[string]string{"managed_by": "apc", "apc.project_id": id}
	maps.Copy(labels, project.Pod.Labels)
	return labels
}

func preflightStartPod(ctx context.Context, adapter PodInspector, project *config.Project, projectID string, hasIdentity bool, ports []string) (verifiedPod, error) {
	name := project.Pod.Name
	inspection, err := adapter.InspectPod(ctx, name)
	if errors.Is(err, podman.ErrPodMissing) {
		return verifiedPod{inspection: podman.PodInspection{Name: name}, projectID: projectID}, nil
	}
	if err != nil {
		return verifiedPod{}, err
	}
	if !hasIdentity {
		return verifiedPod{}, fmt.Errorf("verify pod %q: %w; if project identity is lost, remove the old pod directly with Podman before creating a new one with APC", name, projectstate.ErrMissing)
	}
	pod, err := checkPodOwnership(inspection, name, projectID)
	if err != nil {
		return verifiedPod{}, err
	}
	if inspection.ID == "" || inspection.InfraContainerID == "" ||
		!slices.ContainsFunc(inspection.Containers, func(member podman.PodContainer) bool { return member.ID == inspection.InfraContainerID }) {
		return verifiedPod{}, fmt.Errorf("pod %q: %w", name, unverifiable("pod and infra identity"))
	}
	if !maps.Equal(inspection.Labels, podLabels(project, projectID)) {
		return verifiedPod{}, fmt.Errorf("pod %q: %w", name, drift("pod labels"))
	}
	if err := verifyPodPorts(inspection, ports); err != nil {
		return verifiedPod{}, fmt.Errorf("pod %q: %w", name, err)
	}
	return pod, nil
}

type startTarget struct {
	id      string
	running bool
}

func preflightStartServices(ctx context.Context, adapter StartPodman, project *config.Project, pod verifiedPod, results []StartResult) ([]startTarget, error) {
	containers := make([]startTarget, len(results))
	var failures []error
	for i := range results {
		result := &results[i]
		container, err := pod.inspectService(ctx, adapter, result.Name)
		if errors.Is(err, podman.ErrContainerMissing) {
			continue
		}
		var settings podman.StartSettings
		if err == nil {
			settings, err = container.StartSettings()
		}
		if err == nil {
			err = verifyServiceSettings(ctx, adapter, settings, project.Services[result.Name])
		}
		if err == nil {
			switch settings.State.Status {
			case "configured", "created", "initialized", "exited", "stopped", "running":
			default:
				err = unverifiable("a startable service container state")
			}
		}
		if err != nil {
			recordStartFailure(result, "failed preflight", err)
			failures = append(failures, result.Err)
		}
		containers[i] = startTarget{id: container.ID, running: settings.State.Status == "running"}
	}
	return containers, errors.Join(failures...)
}

func prepareStart(ctx context.Context, adapter StartPodman, project *config.Project, containers []startTarget, results []StartResult, fetcher downloads.Fetcher) error {
	selected := make(map[string]config.Container, len(results))
	for _, result := range results {
		selected[result.Name] = project.Services[result.Name]
	}
	if err := PrepareServiceImages(ctx, adapter, selected); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(project.Downloads)) {
		if _, err := fetcher.Fetch(ctx, project, name, downloads.Startup); err != nil {
			return err
		}
	}
	var failures []error
	for i, container := range containers {
		if container.running {
			continue
		}
		result := &results[i]
		var bindErrors []error
		for index, value := range project.Services[result.Name].Volumes {
			volume := splitVolume(value)
			if !volume.bind() {
				continue
			}
			if _, err := os.Stat(volume.source); err != nil {
				// Report the config index, keeping paths out of diagnostics.
				cause := err
				var pathErr *os.PathError
				if errors.As(err, &pathErr) {
					cause = pathErr.Err
				}
				bindErrors = append(bindErrors, fmt.Errorf("host bind source for volumes[%d]: %w", index, cause))
			}
		}
		if err := errors.Join(bindErrors...); err != nil {
			recordStartFailure(result, "failed bind check", err)
			failures = append(failures, result.Err)
		}
	}
	return errors.Join(failures...)
}

func createAndStartService(ctx context.Context, adapter StartPodman, project *config.Project, pod verifiedPod, name string) (string, error) {
	checkCurrentPod := func() (verifiedPod, error) {
		current, err := adapter.InspectPod(ctx, pod.inspection.Name)
		if err != nil {
			return verifiedPod{}, err
		}
		if current.ID != pod.inspection.ID {
			return verifiedPod{}, errors.New("verified project pod changed during start")
		}
		return checkPodOwnership(current, pod.inspection.Name, pod.projectID)
	}
	if _, err := checkCurrentPod(); err != nil {
		return "failed to create", err
	}
	labels := map[string]string{
		"managed_by": "apc", "apc.project_id": pod.projectID, "apc.role": "service", "apc.name": name,
	}
	service := project.Services[name]
	id, err := adapter.CreateService(ctx, pod.inspection.ID, pod.inspection.Name+"-"+name, labels, service.Image, service.Command, service.Environment, service.Volumes)
	if err != nil {
		return "failed to create", err
	}
	current, err := checkCurrentPod()
	if err != nil {
		return "created, failed to verify", err
	}
	container, err := current.inspectService(ctx, adapter, name)
	if err != nil {
		return "created, failed to verify", err
	}
	if container.ID != id {
		return "created, failed to verify", errors.New("created container was replaced before startup")
	}
	if err := adapter.StartContainer(ctx, id); err != nil {
		return "created, failed to start", err
	}
	return "created and started", nil
}

func recordStartFailure(result *StartResult, status string, err error) {
	result.Status = status
	result.Err = fmt.Errorf("service %q: %w", result.Name, err)
}
