package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

func TestDashboardObservations(t *testing.T) {
	data, err := os.ReadFile("../../docs/experiments/fixtures/podman-inspect-linux-arm64-4.3.1.json")
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		Pods, Containers []json.RawMessage
	}
	if err := json.Unmarshal(data, &capture); err != nil {
		t.Fatal(err)
	}
	var backend dashboardInspector
	if err := json.Unmarshal(capture.Pods[0], &backend.pod); err != nil {
		t.Fatal(err)
	}
	backend.pod.JSON = capture.Pods[0]
	for _, raw := range capture.Containers {
		var container podman.ContainerInspection
		if err := json.Unmarshal(raw, &container); err != nil {
			t.Fatal(err)
		}
		if container.Name == backend.pod.Name+"-base" {
			raw = bytes.Replace(raw, []byte(`"apc.name": "service"`), []byte(`"apc.name": "base"`), 1)
			container.JSON = bytes.Replace(raw, []byte("{"), []byte(`{"State":{"Status":"running"},`), 1)
			if err := json.Unmarshal(container.JSON, &container); err != nil {
				t.Fatal(err)
			}
			backend.container = container
			break
		}
	}
	dir := t.TempDir()
	project := &config.Project{
		Directory: dir,
		Pod:       config.Pod{Name: backend.pod.Name},
		Services:  map[string]config.Container{"db": {}, "base": {}},
	}
	query := NewDashboard(&backend, project)

	backend.podErr = podman.ErrPodMissing
	got := query.Refresh(t.Context())
	assertDashboardRows(t, got, ServicesView, "base=missing", "db=missing")
	assertDashboardRows(t, got, PortsView)
	if got.PodErr != nil || got.PodStatus != "missing" || backend.containerCalls != 0 {
		t.Fatalf("absent pod = %+v; container lookups = %d", got, backend.containerCalls)
	}
	if _, err := os.Stat(filepath.Join(dir, ".apc")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dashboard created project state: %v", err)
	}

	if err := os.Mkdir(filepath.Join(dir, ".apc"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"version":1,"project_id":"` + backend.pod.Labels["apc.project_id"] + `"}`
	if err := os.WriteFile(filepath.Join(dir, ".apc", "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	backend.podErr = nil
	backend.pod.State = "Running"
	got = query.Refresh(t.Context())
	assertDashboardRows(t, got, ServicesView, "base=running", "db=missing")
	assertDashboardRows(t, got, PortsView, "127.0.0.1:18081:8081/udp=published", "18080:8080/tcp=published")
	if got.PodErr != nil || got.PodStatus != "Running" || got.Views[ServicesView].Err != nil || got.Views[PortsView].Err != nil {
		t.Fatalf("verified pod = %+v", got)
	}

	inspection, err := query.Inspect(t.Context(), "base")
	if err != nil || string(inspection) != string(backend.container.JSON) {
		t.Fatalf("verified inspection differs from capture: %v", err)
	}
	backend.container.PodID = "another-pod"
	inspection, err = query.Inspect(t.Context(), "base")
	if err == nil || len(inspection) != 0 {
		t.Fatalf("unverified inspection returned data or no error: %v", err)
	}
	got = query.Refresh(t.Context())
	assertDashboardRows(t, got, ServicesView, "base=unknown", "db=missing")
	if got.Views[ServicesView].Err == nil || got.Views[PortsView].Err != nil {
		t.Fatalf("conflicting member = %+v", got)
	}

	backend.pod.Labels["apc.project_id"] = "different"
	got = query.Refresh(t.Context())
	assertDashboardRows(t, got, PortsView)
	if got.Views[PortsView].Err == nil {
		t.Fatal("expected a port observation error for a pod with conflicting ownership")
	}
}

type dashboardInspector struct {
	pod            podman.PodInspection
	podErr         error
	container      podman.ContainerInspection
	containerCalls int
	images         map[string]bool
}

func (f *dashboardInspector) InspectPod(context.Context, string) (podman.PodInspection, error) {
	return f.pod, f.podErr
}

func (f *dashboardInspector) InspectContainer(_ context.Context, name string) (podman.ContainerInspection, error) {
	f.containerCalls++
	if name == f.container.Name {
		return f.container, nil
	}
	return podman.ContainerInspection{}, podman.ErrContainerMissing
}

func (f *dashboardInspector) ImageExists(_ context.Context, image string) (bool, error) {
	return f.images[image], nil
}
