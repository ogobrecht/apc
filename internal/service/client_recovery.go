package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

const (
	clientLaunchesKey     = "client_launches"
	clientRecoveryTimeout = 12 * time.Second
)

// The map key is the invocation label. An empty ID means create may still
// commit. A recorded ID means a start may have been submitted for that ID.
type clientLaunch struct {
	Backend string `json:"backend"`
	PodID   string `json:"pod_id"`
	Name    string `json:"name"`
	Client  string `json:"client"`
	ID      string `json:"id,omitempty"`
}

func pendingClientLaunches(snapshot projectstate.Snapshot) (map[string]clientLaunch, error) {
	raw, exists := snapshot.Recovery[clientLaunchesKey]
	if !exists {
		return make(map[string]clientLaunch), nil
	}
	var launches map[string]clientLaunch
	if err := json.Unmarshal(raw, &launches); err != nil || len(launches) == 0 {
		return nil, errors.New("invalid pending Client launch records")
	}
	for token, launch := range launches {
		decoded, err := hex.DecodeString(token)
		if err != nil || len(decoded) != 16 || hex.EncodeToString(decoded) != token ||
			!podman.IsFullID(launch.PodID) || !podman.IsFullID(launch.Backend) ||
			launch.Name == "" || launch.Client == "" || launch.ID != "" && !podman.IsFullID(launch.ID) {
			return nil, errors.New("invalid pending Client launch record")
		}
	}
	return launches, nil
}

// Call under the lifecycle lock, acquiring the state lock only for publication.
func saveClientLaunch(ctx context.Context, directory, projectID, token string, launch *clientLaunch) error {
	return projectstate.WithLock(ctx, directory, func(lock *projectstate.Locked) error {
		snapshot, err := lock.Read()
		if err != nil {
			return err
		}
		if snapshot.ID != projectID {
			return errors.New("project identity changed during Client launch")
		}
		launches, err := pendingClientLaunches(snapshot)
		if err != nil {
			return err
		}
		if launch == nil {
			delete(launches, token)
		} else {
			launches[token] = *launch
		}
		if len(launches) == 0 {
			delete(snapshot.Recovery, clientLaunchesKey)
		} else {
			data, err := json.Marshal(launches)
			if err != nil {
				return err
			}
			if snapshot.Recovery == nil {
				snapshot.Recovery = make(map[string]json.RawMessage)
			}
			snapshot.Recovery[clientLaunchesKey] = data
		}
		return lock.Publish(snapshot.Records)
	})
}

func clientLabels(projectID, client, token string) map[string]string {
	return map[string]string{
		"managed_by":                 "apc",
		"apc.project_id":             projectID,
		"apc.role":                   "client",
		"apc.name":                   client,
		podman.ClientInvocationLabel: token,
	}
}

// inspectClient returns a verified target even if launch state cannot be read.
func inspectClient(ctx context.Context, adapter ClientExecutor, projectID, token string, launch clientLaunch, id string) (podman.ContainerInspection, podman.ClientState, error) {
	target, err := adapter.InspectExactContainer(ctx, id)
	if err != nil {
		return podman.ContainerInspection{}, podman.ClientState{}, err
	}
	if target.ID != id || !podman.IsFullID(target.ID) || !podman.IsFullID(target.PodID) || target.Name != launch.Name {
		return podman.ContainerInspection{}, podman.ClientState{}, errors.New("could not verify Client invocation identity")
	}
	for key, expected := range clientLabels(projectID, launch.Client, token) {
		if target.Config.Labels[key] != expected {
			return podman.ContainerInspection{}, podman.ClientState{}, errors.New("could not verify Client invocation ownership")
		}
	}
	state, err := target.ClientState()
	return target, state, err
}

func reconcileClientLaunches(ctx context.Context, adapter ClientExecutor, directory, backend string, snapshot projectstate.Snapshot, stderr io.Writer) error {
	launches, err := pendingClientLaunches(snapshot)
	if err != nil {
		return err
	}
	for _, token := range slices.Sorted(maps.Keys(launches)) {
		launch := launches[token]
		if err := ctx.Err(); err != nil {
			return err
		}
		check, cancel := context.WithTimeout(ctx, clientRecoveryTimeout)
		running, err := reconcileClientLaunch(check, adapter, snapshot.ID, backend, token, launch)
		cancel()
		if err != nil {
			fmt.Fprintf(stderr, "Client launch %q (%s) remains unresolved: %v\n", launch.Name, token, err)
			continue
		}
		if running {
			fmt.Fprintf(stderr, "Client launch %q (%s) is running; leaving it running\n", launch.Name, token)
		}
		if err := saveClientLaunch(ctx, directory, snapshot.ID, token, nil); err != nil {
			return err
		}
	}
	return nil
}

func reconcileClientLaunch(ctx context.Context, adapter ClientExecutor, projectID, backend, token string, launch clientLaunch) (bool, error) {
	if backend != launch.Backend {
		return false, errors.New("the selected Podman store has changed")
	}
	id := launch.ID
	if id == "" {
		var err error
		id, err = adapter.FindClientContainer(ctx, token)
		if errors.Is(err, podman.ErrContainerMissing) {
			return false, errors.New("create may still commit")
		}
		if err != nil {
			return false, err
		}
	}
	target, state, err := inspectClient(ctx, adapter, projectID, token, launch, id)
	if errors.Is(err, podman.ErrContainerMissing) && launch.ID != "" {
		// A pending start cannot recreate a vanished container ID.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if state.Running {
		if target.PodID != launch.PodID {
			return false, errors.New("Client is running in a different pod; leaving it running")
		}
		return true, nil
	}
	if state.Exited || (launch.ID == "" && state.Unstarted) {
		if err := adapter.RemoveClient(ctx, target); err != nil {
			return false, fmt.Errorf("clean up Client %s: %w", id, err)
		}
		return false, nil
	}
	return false, errors.New("could not establish whether the Client has finished launching")
}
