package cli

import (
	"fmt"
	"strings"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/downloads"
	"github.com/ogobrecht/apc/internal/service"
	"github.com/spf13/cobra"
)

func newPullCommand(loadProject func(*cobra.Command) (*config.Project, error), adapter service.ImagePodman) *cobra.Command {
	return &cobra.Command{
		Use:          "pull",
		Short:        "Fetch project images and downloads",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := loadProject(cmd)
			if err != nil {
				return err
			}
			err = service.PullProject(cmd.Context(), adapter, project, service.PullOptions{
				Fetcher: downloadFetcher(cmd, project),
				Stderr:  project.DiagnosticWriter(cmd.ErrOrStderr()),
				ImageResult: func(result service.ImagePullResult) {
					result.Reference = project.DiagnosticText(result.Reference)
					printImagePullResult(cmd, result)
				},
				DownloadResult: func(name string, result downloads.Result, err error) {
					extractionConfigured := project.Downloads[name].ExtractTo != nil
					result.Path = project.DiagnosticText(result.Path)
					printDownloadResult(cmd, name, result, extractionConfigured, err)
				},
			})
			return project.DiagnosticError(err)
		},
	}
}

func printImagePullResult(cmd *cobra.Command, result service.ImagePullResult) {
	var users []string
	if len(result.Services) > 0 {
		users = append(users, "services: "+strings.Join(result.Services, ", "))
	}
	if len(result.Clients) > 0 {
		users = append(users, "clients: "+strings.Join(result.Clients, ", "))
	}
	status := "pulled"
	if result.Err != nil {
		status = "failed"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Image %q (%s): %s\n", result.Reference, strings.Join(users, " / "), status)
}

func printDownloadResult(cmd *cobra.Command, name string, result downloads.Result, extractionConfigured bool, err error) {
	if err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "Download %q: failed\n", name)
		return
	}
	if result.ArchiveMissing {
		fmt.Fprintf(cmd.OutOrStdout(), "Download %q: extraction already present\n", name)
		return
	}
	status := "already present"
	if result.Fetched {
		status = "fetched"
	}
	if result.Extracted {
		status += ", extracted"
	} else if extractionConfigured {
		status += ", extraction already present"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Download %q: %s (%q)\n", name, status, result.Path)
}

func downloadFetcher(cmd *cobra.Command, project *config.Project) downloads.Fetcher {
	return downloads.Fetcher{
		Warn: func(path string) {
			cmd.PrintErrf("Warning: replacing download output %q\n", project.DiagnosticText(path))
		},
		WarnMissingArchive: func(archive, destination string) {
			cmd.PrintErrf("Warning: skipping missing archive %q because extraction destination %q already exists\n",
				project.DiagnosticText(archive), project.DiagnosticText(destination))
		},
		Progress: func(name string) downloads.TransferProgress {
			return reportDownloadProgress(cmd.ErrOrStderr(), name)
		},
	}
}
