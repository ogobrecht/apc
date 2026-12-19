package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"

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

type imageUsers struct {
	services []string
	clients  []string
}

func projectImageUsers(project *config.Project) map[string]imageUsers {
	usersByReference := make(map[string]imageUsers)
	for name, container := range project.Services {
		reference := container.Image
		users := usersByReference[reference]
		users.services = append(users.services, name)
		usersByReference[reference] = users
	}
	for name, container := range project.Clients {
		reference := container.Image
		users := usersByReference[reference]
		users.clients = append(users.clients, name)
		usersByReference[reference] = users
	}

	for _, users := range usersByReference {
		slices.Sort(users.services)
		slices.Sort(users.clients)
	}
	return usersByReference
}

func pullProjectImages(ctx context.Context, adapter ImagePodman, project *config.Project, stderr io.Writer, report func(ImagePullResult)) error {
	usersByReference := projectImageUsers(project)
	var failures []error
	for _, reference := range slices.Sorted(maps.Keys(usersByReference)) {
		users := usersByReference[reference]
		result := ImagePullResult{
			Reference: reference,
			Services:  users.services,
			Clients:   users.clients,
		}
		if err := pullImageWithAnnouncement(ctx, adapter, reference, podman.PullAlways, stderr); err != nil {
			result.Err = fmt.Errorf("pull image %q: %w", reference, err)
			failures = append(failures, result.Err)
		}
		if report != nil {
			report(result)
		}
	}
	return errors.Join(failures...)
}

// PrepareServiceImages checks the already-selected Services and fetches missing
// references. It returns on the first failure.
func PrepareServiceImages(ctx context.Context, adapter ImagePodman, selected map[string]config.Container, stderr io.Writer) error {
	references := make(map[string]struct{})
	for _, container := range selected {
		references[container.Image] = struct{}{}
	}
	for _, reference := range slices.Sorted(maps.Keys(references)) {
		if err := prepareImage(ctx, adapter, reference, stderr); err != nil {
			return err
		}
	}
	return nil
}

func prepareImage(ctx context.Context, adapter ImagePodman, reference string, stderr io.Writer) error {
	exists, err := adapter.ImageExists(ctx, reference)
	if err != nil {
		return fmt.Errorf("check image %q: %w", reference, err)
	}
	if exists {
		return nil
	}
	if err := pullImageWithAnnouncement(ctx, adapter, reference, podman.PullMissing, stderr); err != nil {
		return fmt.Errorf("pull missing image %q: %w", reference, err)
	}
	return nil
}

func pullImageWithAnnouncement(ctx context.Context, adapter ImagePodman, reference string, policy podman.PullPolicy, stderr io.Writer) error {
	if stderr != nil {
		quoted := strconv.Quote(reference)
		// Strip the surrounding quotes while keeping the escapes.
		displayReference := quoted[1 : len(quoted)-1]
		fmt.Fprintf(stderr, "Pulling %s…\n", displayReference)
	}
	return adapter.PullImage(ctx, reference, policy)
}
