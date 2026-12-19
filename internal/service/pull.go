package service

import (
	"context"
	"errors"
	"io"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/downloads"
)

// PullOptions configures downloads, image pull announcements, and result callbacks.
type PullOptions struct {
	Fetcher        downloads.Fetcher
	Stderr         io.Writer // Optional writer for image pull announcements.
	ImageResult    func(ImagePullResult)
	DownloadResult func(name string, result downloads.Result, err error)
}

// PullProject refreshes images and processes every download in a validated
// project. Both result callbacks run after their operation completes and before
// the next operation begins. PullProject joins all failures.
func PullProject(ctx context.Context, adapter ImagePodman, project *config.Project, options PullOptions) error {
	imageErr := pullProjectImages(ctx, adapter, project, options.Stderr, options.ImageResult)
	failures := []error{imageErr}
	for _, name := range slices.Sorted(maps.Keys(project.Downloads)) {
		result, err := options.Fetcher.Fetch(ctx, project, name, downloads.ExplicitPull)
		if options.DownloadResult != nil {
			options.DownloadResult(name, result, err)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
