package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

// ImagePodman is the Podman adapter used to prepare images.
type ImagePodman interface {
	ImageExists(ctx context.Context, reference string) (bool, error)
	PullImage(ctx context.Context, reference string, policy podman.PullPolicy) error
}

// ImagePullResult records the outcome for one reference and the configured entries using it.
type ImagePullResult struct {
	Reference string
	Services  []string
	Clients   []string
	Err       error
}

// PullImages refreshes each distinct Service and Client image. It returns all
// results in reference order and joins any failures for the caller.
func PullImages(ctx context.Context, adapter ImagePodman, project *config.Project) ([]ImagePullResult, error) {
	byReference := make(map[string]ImagePullResult)
	for name, workload := range project.Services {
		result := byReference[workload.Image]
		result.Services = append(result.Services, name)
		byReference[workload.Image] = result
	}
	for name, workload := range project.Clients {
		result := byReference[workload.Image]
		result.Clients = append(result.Clients, name)
		byReference[workload.Image] = result
	}

	results := make([]ImagePullResult, 0, len(byReference))
	var failures []error
	for _, reference := range slices.Sorted(maps.Keys(byReference)) {
		result := byReference[reference]
		result.Reference = reference
		slices.Sort(result.Services)
		slices.Sort(result.Clients)
		if err := adapter.PullImage(ctx, reference, podman.PullAlways); err != nil {
			result.Err = fmt.Errorf("pull image %q: %w", reference, err)
			failures = append(failures, result.Err)
		}
		results = append(results, result)
	}
	return results, errors.Join(failures...)
}

// PrepareServiceImages checks the already-selected Services and fetches missing
// references. It returns on the first failure.
func PrepareServiceImages(ctx context.Context, adapter ImagePodman, selected map[string]config.Container) error {
	references := make(map[string]struct{})
	for _, workload := range selected {
		references[workload.Image] = struct{}{}
	}
	for _, reference := range slices.Sorted(maps.Keys(references)) {
		exists, err := adapter.ImageExists(ctx, reference)
		if err != nil {
			return fmt.Errorf("check image %q: %w", reference, err)
		}
		if exists {
			continue
		}
		if err := adapter.PullImage(ctx, reference, podman.PullMissing); err != nil {
			return fmt.Errorf("pull missing image %q: %w", reference, err)
		}
	}
	return nil
}
