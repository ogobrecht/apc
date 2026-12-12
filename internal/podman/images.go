package podman

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"time"
)

// PullPolicy selects when Podman fetches an image.
type PullPolicy string

const (
	// PullAlways refreshes an image even if it is already present.
	PullAlways PullPolicy = "always"
	// PullMissing fetches an image only if it is absent from local storage.
	PullMissing PullPolicy = "missing"
)

// podman image exists returns 1 for an absent image.
const imageMissingExitCode = 1

// ImageExists reports whether Podman can find the reference in local storage.
func (cli CLI) ImageExists(ctx context.Context, reference string) (bool, error) {
	_, err := cli.run(ctx, 30*time.Second, "image", "exists", "--", reference)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == imageMissingExitCode {
		return false, nil
	}
	return false, err
}

// PullImage asks Podman to fetch the reference according to policy.
func (cli CLI) PullImage(ctx context.Context, reference string, policy PullPolicy) error {
	_, err := cli.run(ctx, 30*time.Minute, "pull", "--policy="+string(policy), "--", reference)
	return err
}

// ImageCommand reads the default command from a container's original image ID.
func (cli CLI) ImageCommand(ctx context.Context, id string) ([]string, error) {
	if !fullID.MatchString(id) {
		return nil, errors.New("could not verify original image ID")
	}
	output, err := cli.run(ctx, inspectionTimeout, "image", "inspect", "--", id)
	if err != nil {
		return nil, err
	}
	var image struct {
		ID     string `json:"Id"`
		Config struct {
			Command json.RawMessage `json:"Cmd"`
		} `json:"Config"`
	}
	if _, err := decodeInspection(output, "image", &image); err != nil {
		return nil, errors.New("could not decode original image inspection")
	}
	var command []string
	if image.ID != id || json.Unmarshal(image.Config.Command, &command) != nil {
		return nil, errors.New("could not verify original image command")
	}
	return command, nil
}
