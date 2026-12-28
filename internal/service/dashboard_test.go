package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
		Services: map[string]config.Container{
			"base": {
				Image: "base:latest", Command: []string{"serve", "two words"},
				Volumes: []string{"data:/data"}, Ports: []string{"9000:80", "20000:80"},
			},
			"db": {},
		},
		Clients: map[string]config.Container{
			"probe": {Ports: []string{"19000:80"}},
		},
	}
	query := NewDashboard(&backend, project)
	configuredPorts := []string{"19000:80=configured", "20000:80=configured", "9000:80=configured"}
	assertDashboardRows(t, query.Configured(), PortsView, configuredPorts...)

	backend.podErr = podman.ErrPodMissing
	got := query.Refresh(t.Context())
	assertDashboardRows(t, got, ServicesView, "base=missing", "db=missing")
	details := got.Views[ServicesView].Rows[0].Details
	if details["Configured image"] != "base:latest" ||
		!slices.Equal(details["Configured command"].(DashboardCommandEntries), []string{"serve", "two words"}) ||
		!slices.Equal(details["Configured mounts"].(DashboardMounts), []string{"data:/data"}) {
		t.Fatalf("missing Service lost configured details: %v", details)
	}

	assertDashboardRows(t, got, PortsView, configuredPorts...)
	if got.PodErr != nil || got.PodStatus != "missing" || backend.containerCalls != 0 {
		t.Fatalf("absent pod = %+v; container lookups = %d", got, backend.containerCalls)
	}
	if _, err := os.Stat(filepath.Join(dir, ".apc/state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dashboard created project state: %v", err)
	}

	backend.podErr = nil
	backend.pod.State = "Running"
	got = query.Refresh(t.Context())
	assertDashboardRows(t, got, ServicesView, "base=running", "db=missing")
	assertDashboardRows(t, got, PortsView, append(configuredPorts,
		"127.0.0.1:18081:8081/udp=published", "18080:8080/tcp=published")...)
	for i, row := range got.Views[PortsView].Rows {
		if row.PublishedBinding != (i >= len(configuredPorts)) {
			t.Errorf("port %q has incorrect published binding flag", row.Name)
		}
	}
	if got.PodErr != nil || got.PodStatus != "Running" || got.Views[ServicesView].Err != nil || got.Views[PortsView].Err != nil {
		t.Fatalf("verified pod = %+v", got)
	}

	inspection, _, err := InspectProjectServices(t.Context(), &backend, project, []string{"base"})
	if err != nil || len(inspection) != 1 || string(inspection[0]) != string(backend.container.JSON) {
		t.Fatalf("verified inspection differs from capture: %v", err)
	}
	backend.container.PodID = "another-pod"
	inspection, _, err = InspectProjectServices(t.Context(), &backend, project, []string{"base"})
	if err == nil || len(inspection) != 0 {
		t.Fatalf("unverified inspection returned data or no error: %v", err)
	}
	got = query.Refresh(t.Context())
	assertDashboardRows(t, got, ServicesView, "base=unknown", "db=missing")
	if got.Views[ServicesView].Err == nil || got.Views[PortsView].Err != nil {
		t.Fatalf("conflicting member = %+v", got)
	}

	backend.pod.Labels["managed_by"] = "manual"
	got = query.Refresh(t.Context())
	assertDashboardRows(t, got, PortsView, configuredPorts...)
	if got.Views[PortsView].Err == nil {
		t.Fatal("expected a port observation error for a pod missing the APC label")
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
