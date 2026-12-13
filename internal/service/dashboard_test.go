package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
	got, err := query.Refresh(t.Context())
	want := []DashboardService{{Name: "base", Status: "missing"}, {Name: "db", Status: "missing"}}
	if err != nil || got.PodStatus != "missing" || !reflect.DeepEqual(got.Services, want) || backend.containerCalls != 0 {
		t.Fatalf("absent pod = %+v, %v; container lookups = %d", got, err, backend.containerCalls)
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
	got, err = query.Refresh(t.Context())
	want[0].Status = "running"
	if err != nil || got.PodStatus != "Running" || !reflect.DeepEqual(got.Services, want) {
		t.Fatalf("verified pod = %+v, %v; want services %+v", got, err, want)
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
	got, err = query.Refresh(t.Context())
	if err == nil || got.Services[0].Status != "unknown" || got.Services[1].Status != "missing" {
		t.Fatalf("conflicting member = %+v, %v", got, err)
	}
}

type dashboardInspector struct {
	pod            podman.PodInspection
	podErr         error
	container      podman.ContainerInspection
	containerCalls int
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
