package podman

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

const mutationTimeout = 2 * time.Minute

var fullID = regexp.MustCompile(`^[a-f0-9]{64}$`)

// IsFullID reports whether id is a complete Podman resource ID.
func IsFullID(id string) bool { return fullID.MatchString(id) }

// CreatePod creates the infra container and publishes ports on the shared namespace.
func (cli CLI) CreatePod(ctx context.Context, name string, labels map[string]string, ports []string) (string, error) {
	args := appendLabels([]string{"pod", "create", "--name", name, "--infra-name", name + "-infra"}, labels)
	for _, port := range ports {
		args = append(args, "--publish", port)
	}
	output, err := cli.runMutation(ctx, "create pod", args...)
	if err != nil {
		return "", err
	}
	return reportedID(output, "create pod")
}

// CreateService creates a container in the given pod without starting or pulling.
func (cli CLI) CreateService(ctx context.Context, podID, name string, labels map[string]string, image string, command, environment, volumes []string) (string, error) {
	if !fullID.MatchString(podID) {
		return "", errors.New("create container: could not verify pod ID")
	}
	args := containerCreateArgs(nil, podID, name, labels, image, command, environment, volumes)
	output, err := cli.runMutation(ctx, "create container", args...)
	if err != nil {
		return "", err
	}
	return reportedID(output, "create container")
}

func containerCreateArgs(options []string, podID, name string, labels map[string]string, image string, command, environment, volumes []string) []string {
	args := []string{"create", "--pull=never", "--name", name, "--pod", podID}
	args = append(args, options...)
	args = appendLabels(args, labels)
	for _, entry := range environment {
		args = append(args, "--env", entry)
	}
	for _, volume := range volumes {
		args = append(args, "--volume", volume)
	}
	args = append(args, "--", image)
	return append(args, command...)
}

// StartContainer starts only the verified Service container. Podman can report
// success with empty output if the filter no longer selects any container.
func (cli CLI) StartContainer(ctx context.Context, target ContainerInspection) error {
	output, err := cli.mutateService(ctx, target, "start")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(output)) != target.ID {
		return errors.New("start container: Podman did not report starting the verified container ID (the container may have disappeared)")
	}
	return nil
}

func reportedID(output []byte, action string) (string, error) {
	id := strings.TrimSpace(string(output))
	if !fullID.MatchString(id) {
		return "", fmt.Errorf("%s: Podman did not return a full ID", action)
	}
	return id, nil
}

func appendLabels(args []string, labels map[string]string) []string {
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		args = append(args, "--label", key+"="+labels[key])
	}
	return args
}

// Podman can echo the command, environment, and mount paths on stderr.
// Keep the exit status and classify known failures without quoting that output.
func (cli CLI) runMutation(ctx context.Context, action string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, mutationTimeout)
	defer cancel()
	output, err := cli.newCommand(ctx, args...).Output()
	if err == nil {
		return output, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("podman %s: %w", action, ctx.Err())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return nil, fmt.Errorf("podman %s: %w", action, err)
	}

	stderr := strings.ToLower(string(exit.Stderr))
	reason := "backend failed"
	switch {
	case strings.Contains(stderr, "apc: could not verify guest account"):
		reason = "could not verify guest account"
	case strings.Contains(stderr, "apc: could not verify guest store"):
		reason = "could not verify guest store"
	case strings.Contains(stderr, "apc: could not verify guest container"):
		role := "Service"
		if strings.Contains(action, "Client") {
			role = "Client"
		}
		reason = "could not verify the owned " + role + " container in the guest (the container may have disappeared)"
	case strings.Contains(stderr, "bind source"),
		strings.Contains(stderr, "statfs"),
		strings.Contains(stderr, "mount source"),
		strings.Contains(stderr, "mounting"):
		reason = "backend rejected a mount; check that each configured bind source is accessible to the selected Podman backend"
	case strings.Contains(stderr, "address already in use"), strings.Contains(stderr, "port is already"):
		reason = "backend could not bind a port because it is already in use"
	case strings.Contains(stderr, "no such container"), strings.Contains(stderr, "container not found"):
		reason = "verified container may have disappeared"
	case strings.Contains(stderr, "no such pod"), strings.Contains(stderr, "pod not found"):
		reason = "verified pod may have disappeared"
	case strings.Contains(stderr, "name is already in use"), strings.Contains(stderr, "already exists"):
		reason = "backend reported a name conflict"
	case strings.Contains(stderr, "permission denied"), strings.Contains(stderr, "operation not permitted"):
		reason = "backend denied the operation"
	case strings.Contains(stderr, "unknown flag"):
		reason = "backend or CLI does not support a required flag"
	}
	return nil, fmt.Errorf("podman %s: %s (%w)", action, reason, exit)
}
