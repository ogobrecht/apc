package service_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/service"
)

func TestPullProjectImages(t *testing.T) {
	const shared = "example.org/shared:latest"
	const clientOnly = "example.org/shared:stable"
	const serviceOnly = "example.org/web:1"
	registryErr := errors.New("registry unavailable")
	accessErr := errors.New("access denied")
	adapter := &fakeImages{pullErrors: map[string]error{shared: registryErr, serviceOnly: accessErr}}
	project := &config.Project{
		Services: map[string]config.Container{
			"db":  {Image: shared},
			"api": {Image: shared},
			"web": {Image: serviceOnly},
		},
		Clients: map[string]config.Container{
			"shell": {Image: shared},
			"admin": {Image: shared},
			"tool":  {Image: clientOnly},
		},
	}

	var results []service.ImagePullResult
	err := service.PullProject(t.Context(), adapter, project, service.PullOptions{
		ImageResult: func(result service.ImagePullResult) {
			results = append(results, result)
			if got, want := len(adapter.calls), len(results); got != want {
				t.Errorf("reporting %q after %d Podman calls, want %d", result.Reference, got, want)
			}
		},
	})
	if !errors.Is(err, registryErr) || !errors.Is(err, accessErr) {
		t.Fatalf("PullProject error = %v, want both pull errors", err)
	}
	wantCalls := []imageCall{
		{"pull", shared, podman.PullAlways},
		{"pull", clientOnly, podman.PullAlways},
		{"pull", serviceOnly, podman.PullAlways},
	}
	if !slices.Equal(adapter.calls, wantCalls) {
		t.Fatalf("Podman calls = %v, want %v", adapter.calls, wantCalls)
	}
	wantResults := []service.ImagePullResult{
		{Reference: shared, Services: []string{"api", "db"}, Clients: []string{"admin", "shell"}, Err: registryErr},
		{Reference: clientOnly, Clients: []string{"tool"}},
		{Reference: serviceOnly, Services: []string{"web"}, Err: accessErr},
	}
	if len(results) != len(wantResults) {
		t.Fatalf("got %d results, want %d: %+v", len(results), len(wantResults), results)
	}
	for i, want := range wantResults {
		result := results[i]
		if result.Reference != want.Reference {
			t.Errorf("result %d reference = %q, want %q", i, result.Reference, want.Reference)
		}
		if !reflect.DeepEqual(result.Services, want.Services) {
			t.Errorf("%s services = %#v, want %#v", want.Reference, result.Services, want.Services)
		}
		if !reflect.DeepEqual(result.Clients, want.Clients) {
			t.Errorf("%s clients = %#v, want %#v", want.Reference, result.Clients, want.Clients)
		}
		if !errors.Is(result.Err, want.Err) {
			t.Errorf("%s result error = %v, want %v", want.Reference, result.Err, want.Err)
		}
	}
}

func TestPullProjectEscapesImageAnnouncement(t *testing.T) {
	const reference = "example.org/tool:1\n\x1b[2J\r\u202e"
	var stderr strings.Builder
	adapter := &fakeImages{}
	project := &config.Project{
		Clients: map[string]config.Container{"tool": {Image: reference}},
	}

	if err := service.PullProject(t.Context(), adapter, project, service.PullOptions{Stderr: &stderr}); err != nil {
		t.Fatal(err)
	}
	want := `Pulling example.org/tool:1\n\x1b[2J\r\u202e…` + "\n"
	if got := stderr.String(); got != want {
		t.Errorf("announcement = %q, want %q", got, want)
	}
	wantCalls := []imageCall{{"pull", reference, podman.PullAlways}}
	if !slices.Equal(adapter.calls, wantCalls) {
		t.Errorf("Podman calls = %q, want %q", adapter.calls, wantCalls)
	}
}

func TestPrepareServiceImages(t *testing.T) {
	const local = "example.org/local:latest"
	const missing = "example.org/missing:latest"
	const unselected = "example.org/unselected:1"
	project := config.Project{
		Services: map[string]config.Container{
			"api": {Image: local},
			"db":  {Image: missing},
			"web": {Image: missing},
			"job": {Image: unselected},
		},
		Clients: map[string]config.Container{"tool": {Image: "example.org/tool:1"}},
	}
	selected := map[string]config.Container{
		"api": project.Services["api"],
		"db":  project.Services["db"],
		"web": project.Services["web"],
	}
	adapter := &fakeImages{local: map[string]bool{local: true}}

	if err := service.PrepareServiceImages(t.Context(), adapter, selected, nil); err != nil {
		t.Fatal(err)
	}
	wantCalls := []imageCall{
		{"exists", local, ""},
		{"exists", missing, ""},
		{"pull", missing, podman.PullMissing},
	}
	if !slices.Equal(adapter.calls, wantCalls) {
		t.Fatalf("Podman calls = %v, want %v", adapter.calls, wantCalls)
	}
}

func TestPrepareServiceImagesStopsOnFailure(t *testing.T) {
	const first = "example.org/a:1"
	const second = "example.org/b:1"
	selected := map[string]config.Container{"db": {Image: first}, "web": {Image: second}}
	failure := errors.New("Podman failure")
	for _, tc := range []struct {
		name      string
		adapter   *fakeImages
		wantCalls []imageCall
	}{
		{
			name:      "lookup",
			adapter:   &fakeImages{lookupErrors: map[string]error{first: failure}},
			wantCalls: []imageCall{{"exists", first, ""}},
		},
		{
			name:      "pull",
			adapter:   &fakeImages{pullErrors: map[string]error{first: failure}},
			wantCalls: []imageCall{{"exists", first, ""}, {"pull", first, podman.PullMissing}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := service.PrepareServiceImages(t.Context(), tc.adapter, selected, nil)
			if !errors.Is(err, failure) || !strings.Contains(err.Error(), first) {
				t.Fatalf("PrepareServiceImages error = %v, want %s and %v", err, first, failure)
			}
			if !slices.Equal(tc.adapter.calls, tc.wantCalls) {
				t.Fatalf("Podman calls = %v, want %v", tc.adapter.calls, tc.wantCalls)
			}
		})
	}
}

type imageCall struct {
	operation string
	reference string
	policy    podman.PullPolicy
}

type fakeImages struct {
	calls        []imageCall
	local        map[string]bool
	lookupErrors map[string]error
	pullErrors   map[string]error
}

func (f *fakeImages) ImageExists(_ context.Context, reference string) (bool, error) {
	f.calls = append(f.calls, imageCall{"exists", reference, ""})
	return f.local[reference], f.lookupErrors[reference]
}

func (f *fakeImages) PullImage(_ context.Context, reference string, policy podman.PullPolicy) error {
	f.calls = append(f.calls, imageCall{"pull", reference, policy})
	return f.pullErrors[reference]
}
