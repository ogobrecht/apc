package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/ogobrecht/apc/internal/certs"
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
	StartContainer(ctx context.Context, target podman.ContainerInspection) error
}

// StartResult reports the outcome for one selected Service.
type StartResult struct {
	Name   string
	Status string
	Err    error
}

// StartOptions configures downloads, image pull announcements, and result reporting.
type StartOptions struct {
	Fetcher           downloads.Fetcher
	Stderr            io.Writer // Optional writer for warnings and image pull announcements.
	ReportCertificate func(certs.Event)
	Report            func(StartResult)
}

// StartProject starts all or selected Services after checking the project pod
// and every selected Service.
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

	err = projectstate.WithLifecycle(ctx, project.Pod.Name, func(_ projectstate.Lifecycle) error {
		return startWithLock(ctx, adapter, project, results, options)
	})
	if options.Report != nil {
		for _, result := range results {
			options.Report(result)
		}
	}
	return err
}

func startWithLock(ctx context.Context, adapter StartPodman, project *config.Project, results []StartResult, options StartOptions) error {
	ports := allPublishedPorts(project)
	pod, err := preflightStartPod(ctx, adapter, project, ports, options.Stderr)
	if err != nil {
		return err
	}
	targets, err := preflightStartServices(ctx, adapter, project, pod, results, options.Stderr)
	if err != nil {
		return err
	}
	if err := prepareStart(ctx, adapter, project, targets, results, options); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if pod.inspection.ID == "" {
		id, err := adapter.CreatePod(ctx, project.Pod.Name, podLabels(project), ports)
		if err != nil {
			return fmt.Errorf("create project pod %q: %w", project.Pod.Name, err)
		}
		pod, err = preflightStartPod(ctx, adapter, project, ports, options.Stderr)
		if err != nil {
			return err
		}
		if pod.inspection.ID != id {
			return errors.New("created project pod was replaced before startup")
		}
	}

	var failures []error
	for i, target := range targets {
		result := &results[i]
		status, err := startService(ctx, adapter, project, pod, result.Name, target)
		if err != nil {
			recordStartFailure(result, status, err)
		} else {
			result.Status = status
		}
		failures = append(failures, result.Err)
	}
	return errors.Join(failures...)
}

func startService(ctx context.Context, adapter StartPodman, project *config.Project, pod verifiedPod, name string, target startTarget) (string, error) {
	if target.running {
		return "already running", nil
	}
	if err := ctx.Err(); err != nil {
		return "skipped", err
	}
	if target.container.ID == "" {
		return createAndStartService(ctx, adapter, project, pod, name)
	}
	if err := adapter.StartContainer(ctx, target.container); err != nil {
		return "failed to start", err
	}
	return "started", nil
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

func podLabels(project *config.Project) map[string]string {
	labels := map[string]string{"managed_by": "apc"}
	maps.Copy(labels, project.Pod.Labels)
	return labels
}

func preflightStartPod(ctx context.Context, adapter PodInspector, project *config.Project, ports []string, stderr io.Writer) (verifiedPod, error) {
	name := project.Pod.Name
	inspection, err := adapter.InspectPod(ctx, name)
	if errors.Is(err, podman.ErrPodMissing) {
		return verifiedPod{inspection: podman.PodInspection{Name: name}}, nil
	}
	if err != nil {
		return verifiedPod{}, err
	}
	pod, err := checkProjectPod(inspection, name)
	if err != nil {
		return verifiedPod{}, err
	}
	if inspection.ID == "" || inspection.InfraContainerID == "" ||
		!slices.ContainsFunc(inspection.Containers, func(member podman.PodContainer) bool { return member.ID == inspection.InfraContainerID }) {
		return verifiedPod{}, fmt.Errorf("pod %q: %w", name, unverifiable("pod and infra identity"))
	}
	for key, value := range project.Pod.Labels {
		if actual, exists := inspection.Labels[key]; !exists || actual != value {
			return verifiedPod{}, fmt.Errorf("pod %q: %w", name, drift("pod labels"))
		}
	}
	err = verifyPodPorts(inspection, ports)
	if err != nil {
		if ctx.Err() != nil {
			return verifiedPod{}, ctx.Err()
		}
		if err := reportUnverified(stderr, fmt.Sprintf("pod %q", name), err); err != nil {
			return verifiedPod{}, err
		}
	}
	return pod, nil
}

type startTarget struct {
	container podman.ContainerInspection
	running   bool
}

func preflightStartServices(ctx context.Context, adapter StartPodman, project *config.Project, pod verifiedPod, results []StartResult, stderr io.Writer) ([]startTarget, error) {
	targets := make([]startTarget, len(results))
	var failures []error
	for i := range results {
		result := &results[i]
		target, err := inspectStartTarget(ctx, adapter, pod, result.Name, project.Services[result.Name], stderr)
		if err != nil {
			recordStartFailure(result, "failed preflight", err)
			failures = append(failures, result.Err)
		}
		targets[i] = target
	}
	return targets, errors.Join(failures...)
}

func inspectStartTarget(ctx context.Context, adapter StartPodman, pod verifiedPod, name string, desired config.Container, stderr io.Writer) (startTarget, error) {
	container, err := pod.inspectService(ctx, adapter, name)
	if errors.Is(err, podman.ErrContainerMissing) {
		return startTarget{}, nil
	}
	if err != nil {
		return startTarget{}, err
	}
	status, err := container.Status()
	if err != nil {
		return startTarget{}, err
	}
	settings, err := container.StartSettings()
	if err != nil {
		err = unverifiable("service configuration")
	} else {
		err = verifyServiceSettings(ctx, adapter, settings, desired)
	}
	if ctx.Err() != nil {
		return startTarget{}, ctx.Err()
	}
	if err != nil {
		if err := reportUnverified(stderr, fmt.Sprintf("service %q", name), err); err != nil {
			return startTarget{}, err
		}
	}
	switch status {
	case "running":
		return startTarget{container: container, running: true}, nil
	case "configured", "created", "initialized", "exited", "stopped":
		return startTarget{container: container}, nil
	default:
		return startTarget{}, unverifiable("a startable service container state")
	}
}

func prepareStart(ctx context.Context, adapter StartPodman, project *config.Project, targets []startTarget, results []StartResult, options StartOptions) error {
	selected := make(map[string]config.Container, len(results))
	for _, result := range results {
		selected[result.Name] = project.Services[result.Name]
	}
	if err := PrepareServiceImages(ctx, adapter, selected, options.Stderr); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(project.Downloads)) {
		if _, err := options.Fetcher.Fetch(ctx, project, name, downloads.Startup); err != nil {
			return err
		}
	}
	if len(project.Certificates) != 0 {
		if err := MaintainCertificates(ctx, project, CertificateOptions{ReportEvent: options.ReportCertificate}); err != nil {
			return err
		}
	}
	var failures []error
	for i, target := range targets {
		if target.running {
			continue
		}
		result := &results[i]
		if err := checkBindSources(project.Services[result.Name].Volumes); err != nil {
			recordStartFailure(result, "failed bind check", err)
			failures = append(failures, result.Err)
		}
	}
	return errors.Join(failures...)
}

func checkBindSources(volumes []string) error {
	var failures []error
	for index, value := range volumes {
		volume := splitVolume(value)
		if !volume.bind() {
			continue
		}
		if _, err := os.Stat(volume.source); err != nil {
			// Report the config index, keeping paths out of diagnostics.
			var pathErr *os.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err
			}
			failures = append(failures, fmt.Errorf("host bind source for volumes[%d]: %w", index, err))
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
		return checkProjectPod(current, pod.inspection.Name)
	}
	if _, err := checkCurrentPod(); err != nil {
		return "failed to create", err
	}
	labels := map[string]string{
		"managed_by": "apc", "apc.role": "service", "apc.name": name,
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
	if err := adapter.StartContainer(ctx, container); err != nil {
		return "created, failed to start", err
	}
	return "created and started", nil
}

func recordStartFailure(result *StartResult, status string, err error) {
	result.Status = status
	result.Err = fmt.Errorf("service %q: %w", result.Name, err)
}
