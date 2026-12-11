package service

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/downloads"
)

// PullOptions configures the download workflow and optional result callbacks.
type PullOptions struct {
	Fetcher        downloads.Fetcher
	ImageResult    func(ImagePullResult)
	DownloadResult func(name string, result downloads.Result, err error)
}

// PullProject refreshes images and processes every download in a validated
// project. It reports results synchronously and joins all failures.
func PullProject(ctx context.Context, adapter ImagePodman, project *config.Project, options PullOptions) error {
	images, imageErr := PullImages(ctx, adapter, project)
	for _, image := range images {
		if options.ImageResult != nil {
			options.ImageResult(image)
		}
	}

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
