package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

// ClientExecutor observes and runs ephemeral Client invocations in Podman.
type ClientExecutor interface {
	PodInspector
	ImagePodman
	InspectContainer(context.Context, string) (podman.ContainerInspection, error)
	InspectExactContainer(context.Context, string) (podman.ContainerInspection, error)
	ClientBackend(context.Context) (string, error)
	CreateClient(ctx context.Context, podID, name string, labels map[string]string, image string, argv, environment, volumes []string, tty bool) (string, error)
	FindClientContainer(context.Context, string) (string, error)
	AttachClient(context.Context, podman.ContainerInspection, io.Reader, io.Writer, io.Writer) (<-chan error, error)
	RemoveClient(context.Context, podman.ContainerInspection) error
}

type clientInvocation struct {
	adapter   ClientExecutor
	lifecycle projectstate.Lifecycle
	directory string
	token     string
	launch    clientLaunch
	target    podman.ContainerInspection
	attached  <-chan error
}

func runClientCommand(ctx context.Context, adapter ClientExecutor, project *config.Project, clientName string, argv []string, streams CommandStreams) (int, error) {
	attachCtx, cancelAttach := context.WithCancel(ctx)
	defer cancelAttach()
	var code int
	var invocation clientInvocation
	err := projectstate.WithLifecycle(ctx, project.Directory, func(lifecycle projectstate.Lifecycle) error {
		invocation = clientInvocation{
			adapter: adapter, lifecycle: lifecycle, directory: project.Directory,
			launch: clientLaunch{Client: clientName},
		}
		if err := invocation.prepare(ctx, project, argv, streams); err != nil {
			return err
		}
		attached, err := adapter.AttachClient(attachCtx, invocation.target, streams.Stdin, streams.Stdout, streams.Stderr)
		if err != nil {
			return errors.Join(err, invocation.cleanBeforeStart(ctx))
		}
		invocation.attached = attached

		running, attachErr := invocation.observeStartup(attachCtx)
		var recordErr error
		if running {
			// A later whole-pod operation can now observe this running Client.
			recordErr = invocation.clearLaunchRecord(ctx)
			if recordErr == nil {
				return nil
			}
		}
		if invocation.attached != nil {
			cancelAttach()
			<-invocation.attached
			invocation.attached = nil
		}
		code, err = invocation.finish(ctx, attachErr, true)
		return errors.Join(recordErr, err)
	})
	if err != nil || invocation.attached == nil {
		return code, err
	}
	return invocation.finish(ctx, <-invocation.attached, false)
}

// prepare runs under the lifecycle lock and records the verified ID before
// the caller submits an attached start.
func (inv *clientInvocation) prepare(ctx context.Context, project *config.Project, argv []string, streams CommandStreams) error {
	pod, err := verifyProjectPod(ctx, inv.adapter, project)
	if err != nil {
		return err
	}
	if err := checkClientPod(pod.inspection); err != nil {
		return err
	}
	if pod.projectID != inv.lifecycle.ID {
		return errors.New("project identity changed during Client preflight")
	}
	backend, err := inv.adapter.ClientBackend(ctx)
	if err != nil {
		return err
	}
	if err := reconcileClientLaunches(ctx, inv.adapter, backend, inv.lifecycle, streams.Stderr); err != nil {
		return err
	}
	client := project.Clients[inv.launch.Client]
	if err := prepareImage(ctx, inv.adapter, client.Image, streams.Stderr); err != nil {
		return err
	}
	if err := checkBindSources(client.Volumes); err != nil {
		return err
	}

	inv.launch.PodID = pod.inspection.ID
	inv.launch.Backend = backend
	tty := podman.ClientTerminal(streams.Stdin, streams.Stdout)
	if err := inv.create(ctx, pod, client, argv, tty); err != nil {
		return err
	}
	inv.launch.ID = inv.target.ID
	if err := inv.persistLaunchRecord(ctx); err != nil {
		return errors.Join(err, inv.cleanBeforeStart(ctx))
	}
	return nil
}

func checkClientPod(pod podman.PodInspection) error {
	if !podman.IsFullID(pod.ID) || !podman.IsFullID(pod.InfraContainerID) {
		return errors.New("could not verify project pod and infra identity")
	}
	// The infra container holds the shared network namespace. The aggregate
	// pod state can change as Clients are created and exit.
	for _, member := range pod.Containers {
		if member.ID == pod.InfraContainerID {
			if member.State != "running" {
				return errors.New("project pod is not running")
			}
			return nil
		}
	}
	return errors.New("could not verify infra membership in the project pod")
}

func (inv *clientInvocation) create(ctx context.Context, pod verifiedPod, client config.Container, argv []string, tty bool) error {
	base := pod.inspection.Name + "-" + inv.launch.Client
	for suffix := 1; ; suffix++ {
		inv.launch.Name = base
		if suffix > 1 {
			inv.launch.Name = fmt.Sprintf("%s-%d", base, suffix)
		}
		incumbent, err := inv.adapter.InspectContainer(ctx, inv.launch.Name)
		if err == nil {
			if incumbent.Name != inv.launch.Name {
				return fmt.Errorf("could not verify name lookup for Client %q", inv.launch.Name)
			}
			continue
		}
		if !errors.Is(err, podman.ErrContainerMissing) {
			return err
		}
		var token [16]byte
		rand.Read(token[:])
		inv.token = hex.EncodeToString(token[:])
		if err := inv.persistLaunchRecord(ctx); err != nil {
			return err
		}
		if err := inv.checkCurrentPod(ctx, pod); err != nil {
			return errors.Join(err, inv.clearLaunchRecord(ctx))
		}
		id, createErr := inv.adapter.CreateClient(ctx, inv.launch.PodID, inv.launch.Name,
			clientLabels(inv.lifecycle.ID, inv.launch.Client, inv.token), client.Image, argv, client.Environment, client.Volumes, tty)
		switch {
		case errors.Is(createErr, podman.ErrClientNameConflict):
			if err := inv.clearLaunchRecord(ctx); err != nil {
				return err
			}
		case errors.Is(createErr, podman.ErrClientCreateRejected):
			return errors.Join(createErr, inv.clearLaunchRecord(ctx))
		default:
			return inv.verifyCreate(ctx, pod, id, createErr)
		}
	}
}

func (inv *clientInvocation) checkCurrentPod(ctx context.Context, pod verifiedPod) error {
	current, err := inv.adapter.InspectPod(ctx, pod.inspection.Name)
	if err != nil {
		return err
	}
	if current.ID != pod.inspection.ID || current.InfraContainerID != pod.inspection.InfraContainerID {
		return errors.New("verified project pod changed during Client launch")
	}
	if _, err := checkPodOwnership(current, pod.inspection.Name, inv.lifecycle.ID); err != nil {
		return err
	}
	if err := checkClientPod(current); err != nil {
		return err
	}
	if inv.target.ID != "" && !slices.ContainsFunc(current.Containers, func(member podman.PodContainer) bool { return member.ID == inv.target.ID }) {
		return errors.New("could not verify Client membership in the project pod")
	}
	return nil
}

func (inv *clientInvocation) verifyCreate(ctx context.Context, pod verifiedPod, id string, createErr error) error {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), clientRecoveryTimeout)
	defer cancel()
	if id == "" {
		recovered, err := inv.adapter.FindClientContainer(check, inv.token)
		if err != nil {
			return errors.Join(createErr, inv.unresolved(err))
		}
		id = recovered
	}
	target, state, err := inv.inspect(check, id)
	if err != nil {
		return errors.Join(createErr, inv.unresolved(err))
	}
	if !state.Unstarted {
		return inv.unresolved(errors.New("could not verify that the created Client is unstarted"))
	}
	inv.target = target
	if target.PodID != pod.inspection.ID {
		return errors.Join(errors.New("created Client belongs to a different pod than the verified project pod"), inv.cleanBeforeStart(ctx))
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, inv.cleanBeforeStart(ctx))
	}
	if err := inv.checkCurrentPod(ctx, pod); err != nil {
		return errors.Join(err, inv.cleanBeforeStart(ctx))
	}
	return nil
}

// observeStartup clears attached if it consumes the attachment result.
func (inv *clientInvocation) observeStartup(ctx context.Context) (bool, error) {
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-inv.attached:
			inv.attached = nil
			return false, err
		case <-deadline.C:
			return false, errors.New("timed out verifying Client startup")
		case <-tick.C:
			check, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, state, err := inv.inspect(check, inv.target.ID)
			cancel()
			if err == nil && state.Running {
				return true, nil
			}
		}
	}
}

func (inv *clientInvocation) finish(ctx context.Context, attachErr error, launchPending bool) (int, error) {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), clientRecoveryTimeout)
	defer cancel()
	target, state, err := inv.inspect(check, inv.target.ID)
	var cleanupErr error
	switch {
	case errors.Is(err, podman.ErrContainerMissing):
	case err != nil && target.ID == "":
		cleanupErr = err
	case target.PodID != inv.target.PodID:
		cleanupErr = errors.New("verified Client pod membership changed")
	default:
		cleanupErr = inv.removeFinishedClient(check, target, launchPending)
	}
	if cleanupErr != nil {
		cleanupErr = fmt.Errorf("clean up Client %s: %w", inv.target.ID, cleanupErr)
		if launchPending {
			cleanupErr = inv.unresolved(cleanupErr)
		}
	} else if launchPending {
		cleanupErr = inv.clearLaunchRecord(ctx)
	}

	if state.Exited {
		if state.ExitCode == 0 && attachErr != nil && ctx.Err() == nil {
			return 0, errors.Join(fmt.Errorf("attach Client: %w", attachErr), cleanupErr)
		}
		return state.ExitCode, cleanupErr
	}
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case attachErr != nil:
		// Podman's stderr has already been streamed. Treat a CLI exit
		// status as a launch error until inspection confirms workload exit.
		err = fmt.Errorf("attached Client did not report a verified workload exit: %w", attachErr)
	case errors.Is(err, podman.ErrContainerMissing):
		err = errors.New("the verified Client disappeared before its workload exit could be observed")
	case err == nil:
		err = errors.New("could not verify that the Client started and exited")
	}
	return 0, errors.Join(err, cleanupErr)
}

// After a confirmed startup, the launch released the lifecycle lock while
// the workload ran. Reacquire it for cleanup so pod preflight sees stable
// membership. A launch still being resolved already holds the lock.
func (inv *clientInvocation) removeFinishedClient(ctx context.Context, target podman.ContainerInspection, launchPending bool) error {
	if launchPending {
		return inv.adapter.RemoveClient(ctx, target)
	}
	return projectstate.WithLifecycle(ctx, inv.directory, func(lifecycle projectstate.Lifecycle) error {
		if lifecycle.ID != inv.lifecycle.ID {
			return errors.New("project identity changed before Client cleanup")
		}
		return inv.adapter.RemoveClient(ctx, target)
	})
}

func (inv *clientInvocation) cleanBeforeStart(ctx context.Context) error {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), clientRecoveryTimeout)
	defer cancel()
	target, state, err := inv.inspect(check, inv.target.ID)
	switch {
	case errors.Is(err, podman.ErrContainerMissing):
	case err != nil:
		return inv.unresolved(err)
	case !state.Unstarted || target.PodID != inv.target.PodID:
		return inv.unresolved(errors.New("could not verify the Client is still unstarted in the observed pod"))
	default:
		if err := inv.adapter.RemoveClient(check, target); err != nil {
			return inv.unresolved(fmt.Errorf("clean up Client %s: %w", target.ID, err))
		}
	}
	return inv.clearLaunchRecord(ctx)
}

func (inv *clientInvocation) inspect(ctx context.Context, id string) (podman.ContainerInspection, podman.ClientState, error) {
	return inspectClient(ctx, inv.adapter, inv.lifecycle.ID, inv.token, inv.launch, id)
}

func (inv *clientInvocation) persistLaunchRecord(ctx context.Context) error {
	_, err := updateClientLaunches(ctx, inv.lifecycle, inv.token, &inv.launch)
	return err
}

func (inv *clientInvocation) clearLaunchRecord(ctx context.Context) error {
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), clientRecoveryTimeout)
	defer cancel()
	_, err := updateClientLaunches(save, inv.lifecycle, inv.token, nil)
	return err
}

func (inv *clientInvocation) unresolved(err error) error {
	return fmt.Errorf("Client launch %q (%s) remains unresolved; a container may be left behind: %w", inv.launch.Name, inv.token, err)
}
