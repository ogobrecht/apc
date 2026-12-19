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
	Stderr         io.Writer
	ImageResult    func(ImagePullResult)
	DownloadResult func(name string, result downloads.Result, err error)
}

// PullProject refreshes images and processes every download in a validated
// project. It reports results synchronously and joins all failures.
func PullProject(ctx context.Context, adapter ImagePodman, project *config.Project, options PullOptions) error {
	failures := []error{pullImages(ctx, adapter, project, options)}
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
