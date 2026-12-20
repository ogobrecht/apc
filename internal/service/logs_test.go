package service

import (
	"context"
	"io"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

func TestLogsFollowInterruptAtEndOfSelection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sending os.Interrupt to a process is unsupported on Windows")
	}
	deadline, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx, stopSignals := podman.CommandContext(deadline)
	defer stopSignals()
	project := &config.Project{
		Pod:      config.Pod{Name: "project"},
		Services: map[string]config.Container{"a": {}, "b": {}},
	}
	backend := &interruptingLogBackend{dashboardInspector: dashboardInspector{
		pod: podman.PodInspection{
			Name: "project", ID: "pod", Labels: map[string]string{"managed_by": "apc"},
			Containers: []podman.PodContainer{{ID: "b"}},
		},
		container: podman.ContainerInspection{Name: "project-b", ID: "b", PodID: "pod"},
	}}
	err := LogProjectServices(ctx, backend, project, nil, LogOptions{
		Follow: true,
		Skipped: func(name string) {
			t.Errorf("reported skipped service %q after Ctrl+C", name)
		},
		StyleName: func(name string, _ int, _ bool) string {
			t.Errorf("prepared log output for %q after Ctrl+C", name)
			return name
		},
	})
	if err != nil || !podman.Interrupted(ctx) {
		t.Fatalf("interrupted = %t, error = %v, want quiet success", podman.Interrupted(ctx), err)
	}
}

type interruptingLogBackend struct {
	dashboardInspector
}

func (b *interruptingLogBackend) InspectContainer(ctx context.Context, name string) (podman.ContainerInspection, error) {
	container, err := b.dashboardInspector.InspectContainer(ctx, name)
	if err != nil {
		return container, err
	}
	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		return container, err
	}
	if err := process.Signal(os.Interrupt); err != nil {
		return container, err
	}
	<-ctx.Done()
	return container, nil
}

func (b *interruptingLogBackend) ContainerLogs(ctx context.Context, _ string, _ bool, _, _ io.Writer) error {
	return ctx.Err()
}
