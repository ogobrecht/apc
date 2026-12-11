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
			return service.PullProject(cmd.Context(), adapter, project, service.PullOptions{
				Fetcher: downloads.Fetcher{
					Warn: func(path string) {
						cmd.PrintErrf("Warning: replacing download output %q\n", path)
					},
					Progress: func(received, total int64) {
						if total < 0 {
							cmd.PrintErrf("Download progress: %d bytes\n", received)
						} else if received < total {
							cmd.PrintErrf("Download progress: %d/%d bytes\n", received, total)
						}
					},
				},
				ImageResult: func(result service.ImagePullResult) {
					printImagePullResult(cmd, result)
				},
				DownloadResult: func(name string, result downloads.Result, err error) {
					printDownloadResult(cmd, name, result, project.Downloads[name].ExtractTo != nil, err)
				},
			})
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

func printDownloadResult(cmd *cobra.Command, name string, result downloads.Result, extract bool, err error) {
	if err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "Download %q: failed\n", name)
		return
	}
	status := "already present"
	if result.Fetched {
		status = "fetched"
	}
	if result.Extracted {
		status += ", extracted"
	} else if extract {
		status += ", extraction already present"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Download %q: %s (%q)\n", name, status, result.Path)
}
