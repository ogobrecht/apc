package service

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/downloads"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestStartValidatesAllNamesBeforeBackendAccess(t *testing.T) {
	project := &config.Project{Directory: t.TempDir(), Services: map[string]config.Container{"db": {}}}
	err := StartProject(t.Context(), nil, project, []string{"db", "missing", "unknown"}, StartOptions{})
	if err == nil || !strings.Contains(err.Error(), "missing") || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("expected both unknown names, got %v", err)
	}
}

func TestStartPreflightBlocksPreparation(t *testing.T) {
	for _, test := range []struct {
		name, diagnostic string
		change           func(*config.Project, *startBackend)
	}{
		{"ownership", "ownership conflict", func(_ *config.Project, backend *startBackend) {
			delete(backend.containers["project-b"].Config.Labels, "apc.project_id")
		}},
		{"running drift", "service environment differs", func(project *config.Project, backend *startBackend) {
			container := backend.containers["project-b"]
			settings, _ := container.StartSettings()
			settings.State.Status = "running"
			container.JSON = settingsJSON(settings)
			backend.containers["project-b"] = container
			project.Services["b"] = config.Container{Image: "image:b", Environment: []string{"PASSWORD=private-value"}}
		}},
		{"unverifiable command", "could not verify service command", func(_ *config.Project, backend *startBackend) {
			container := backend.containers["project-b"]
			settings, _ := container.StartSettings()
			settings.Config.Command = []byte(`"not an argument array"`)
			container.JSON = settingsJSON(settings)
			backend.containers["project-b"] = container
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			project, backend, id := startProjectFixture(t)
			backend.addContainer("a", "created", project.Services["a"])
			backend.addContainer("b", "created", project.Services["b"])
			test.change(project, backend)
			results := selectedStartResults("a", "b")
			err := startWithLock(t.Context(), backend, project, id, nil, results, downloads.Fetcher{})
			if err == nil || !strings.Contains(err.Error(), test.diagnostic) || strings.Contains(err.Error(), "private-value") {
				t.Fatalf("unexpected error: %v", err)
			}
			want := []string{"inspect pod", "inspect project-a", "inspect project-b"}
			if !slices.Equal(backend.calls, want) {
				t.Fatalf("backend calls = %v, want %v", backend.calls, want)
			}
			if results[0].Status != "skipped" || results[1].Status != "failed preflight" {
				t.Fatalf("results = %+v", results)
			}
		})
	}
}

func TestStartKeepsEarlierMutationsOnFailure(t *testing.T) {
	project, backend, id := startProjectFixture(t)
	backend.addContainer("a", "created", project.Services["a"])
	backend.addContainer("b", "exited", project.Services["b"])
	backend.addContainer("c", "running", project.Services["c"])
	backend.failID = backend.containers["project-b"].ID
	results := selectedStartResults("a", "b", "c")

	err := startWithLock(t.Context(), backend, project, id, nil, results, downloads.Fetcher{})
	if err == nil || !strings.Contains(err.Error(), "service \"b\"") {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"started", "failed to start", "already running"}
	for i, status := range want {
		if results[i].Status != status {
			t.Fatalf("results = %+v, want statuses %v", results, want)
		}
	}
	if backend.status("project-a") != "running" ||
		backend.status("project-b") != "exited" ||
		slices.Contains(backend.calls, "start "+backend.containers["project-c"].ID) {
		t.Fatalf("unexpected mutation sequence: %v", backend.calls)
	}
}

func TestStartReusesArchiveBeforeCheckingBindSources(t *testing.T) {
	project, backend, id := startProjectFixture(t)
	archive := filepath.Join(project.Directory, "existing.zip")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	entry, err := writer.Create("payload")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("bind content")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(writer.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(project.Directory, "extracted")
	project.Downloads = map[string]config.Download{"archive": {
		Source: filepath.Join(project.Directory, "unavailable"), Target: archive, ExtractTo: &destination, FetchAlways: true,
	}}
	project.Services["a"] = config.Container{Image: "image:a", Volumes: []string{filepath.Join(destination, "payload") + ":/payload:ro"}}
	project.Services["b"] = config.Container{Image: "image:b", Volumes: []string{filepath.Join(destination, "missing") + ":/missing"}}
	backend.missingImage = "image:a"
	results := selectedStartResults("a", "b")
	err = startWithLock(t.Context(), backend, project, id, nil, results, downloads.Fetcher{})
	if err == nil || !strings.Contains(err.Error(), "host bind source for volumes[0]") || strings.Contains(err.Error(), destination) {
		t.Fatalf("unexpected bind error: %v", err)
	}
	if results[0].Status != "skipped" || results[1].Status != "failed bind check" {
		t.Fatalf("results = %+v", results)
	}
	content, err := os.ReadFile(filepath.Join(destination, "payload"))
	if err != nil || string(content) != "bind content" {
		t.Fatalf("archive was not extracted before bind checks: %q, %v", content, err)
	}
	want := []string{"inspect pod", "inspect project-a", "inspect project-b", "image image:a", "pull missing image:a", "image image:b"}
	if !reflect.DeepEqual(backend.calls, want) {
		t.Fatalf("calls = %v, want %v", backend.calls, want)
	}
}

func selectedStartResults(names ...string) []StartResult {
	var results []StartResult
	for _, name := range names {
		results = append(results, StartResult{Name: name, Status: "skipped"})
	}
	return results
}

func startProjectFixture(t *testing.T) (*config.Project, *startBackend, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := &config.Project{
		Directory: dir,
		Pod:       config.Pod{Name: "project"},
		Services: map[string]config.Container{
			"a": {Image: "image:a"}, "b": {Image: "image:b"}, "c": {Image: "image:c"},
		},
	}
	var id string
	if err := projectstate.WithLock(t.Context(), project.Directory, func(lock *projectstate.Locked) error {
		snapshot, err := lock.Initialize()
		id = snapshot.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	backend := &startBackend{containers: make(map[string]podman.ContainerInspection)}
	backend.pod = podman.PodInspection{
		Name: project.Pod.Name, ID: "pod", Labels: podLabels(project, id),
		InfraContainerID: "infra", Containers: []podman.PodContainer{{ID: "infra"}},
		JSON: []byte(`{"InfraConfig":{"PortBindings":{}}}`),
	}
	return project, backend, id
}

type startBackend struct {
	pod          podman.PodInspection
	containers   map[string]podman.ContainerInspection
	calls        []string
	failID       string
	missingImage string
}

func (b *startBackend) addContainer(name, status string, service config.Container) {
	container := podman.ContainerInspection{
		Name: b.pod.Name + "-" + name, ID: "id-" + name, PodID: b.pod.ID,
	}
	settings := podman.StartSettings{ImageName: service.Image}
	settings.State.Status = status
	container.Config.Labels = map[string]string{
		"managed_by": "apc", "apc.project_id": b.pod.Labels["apc.project_id"], "apc.role": "service", "apc.name": name,
	}
	settings.Config.CreateCommand = []string{"podman", "create", "--", service.Image}
	settings.Config.Command = []byte(`["image-default"]`)
	settings.Config.Environment = &[]string{"PATH=/usr/bin"}
	container.JSON = settingsJSON(settings)
	b.containers[container.Name] = container
	b.pod.Containers = append(b.pod.Containers, podman.PodContainer{ID: container.ID})
}

func (b *startBackend) InspectPod(context.Context, string) (podman.PodInspection, error) {
	b.calls = append(b.calls, "inspect pod")
	return b.pod, nil
}

func (b *startBackend) InspectContainer(_ context.Context, name string) (podman.ContainerInspection, error) {
	b.calls = append(b.calls, "inspect "+name)
	container, ok := b.containers[name]
	if !ok {
		return container, podman.ErrContainerMissing
	}
	return container, nil
}

func (b *startBackend) ImageExists(_ context.Context, reference string) (bool, error) {
	b.calls = append(b.calls, "image "+reference)
	return reference != b.missingImage, nil
}

func (b *startBackend) PullImage(_ context.Context, reference string, policy podman.PullPolicy) error {
	b.calls = append(b.calls, fmt.Sprintf("pull %s %s", policy, reference))
	return nil
}

func (*startBackend) ImageCommand(context.Context, string) ([]string, error) {
	return nil, errors.New("unexpected image inspection")
}

func (*startBackend) CreatePod(context.Context, string, map[string]string, []string) (string, error) {
	return "", errors.New("unexpected pod creation")
}

func (*startBackend) CreateService(context.Context, string, string, map[string]string, string, []string, []string, []string) (string, error) {
	return "", errors.New("unexpected service creation")
}

func (b *startBackend) StartContainer(_ context.Context, target podman.ContainerInspection) error {
	id := target.ID
	b.calls = append(b.calls, "start "+id)
	if id == b.failID {
		return errors.New("start failed on backend")
	}
	for name, container := range b.containers {
		if container.ID == id {
			settings, _ := container.StartSettings()
			settings.State.Status = "running"
			container.JSON = settingsJSON(settings)
			b.containers[name] = container
			return nil
		}
	}
	return podman.ErrContainerMissing
}

func (b *startBackend) status(name string) string {
	settings, _ := b.containers[name].StartSettings()
	return settings.State.Status
}

func settingsJSON(settings podman.StartSettings) []byte {
	// Fixtures use only types guaranteed to be JSON encodable.
	data, err := json.Marshal(settings)
	if err != nil {
		panic(err)
	}
	return data
}
