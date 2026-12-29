package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ogobrecht/apc/internal/service"
)

func TestDashboardRefresh(t *testing.T) {
	fixture := &dashboardFixture{
		snapshot: serviceFixture("Running", "running", "missing"),
	}
	model := newDashboard(t.Context(), fixture)
	run := model.Init()
	expectView(t, model, "demo", "Loading", "unknown", "db", "web")
	if fixture.refreshes != 0 {
		t.Fatal("Init performed I/O before running its command")
	}
	model.Update(run())
	expectView(t, model, "Running", "running", "missing")
	expectSelectedResource(t, model, "db")

	_, run = model.Update(tea.KeyPressMsg{Code: 'r'})
	expectView(t, model, "Refreshing", "stale", "running")
	fixture.err = errors.New("backend unavailable")
	fixture.snapshot.PodStatus = "unknown"
	fixture.snapshot.Views[service.ServicesView].Rows[0].Status = "unknown"
	if _, duplicate := model.Update(tea.KeyPressMsg{Code: 'r'}); duplicate != nil {
		t.Fatal("refresh started a duplicate request")
	}
	model.Update(run())
	expectView(t, model, "backend unavailable", "stale", "running")

	fixture.err = nil
	fixture.snapshot.PodStatus = "missing"
	fixture.snapshot.Views[service.ServicesView].Rows[0].Status = "missing"
	_, run = model.Update(tea.KeyPressMsg{Code: 'r'})
	model.Update(run())
	expectView(t, model, "demo", "missing")
	expectSelectedResource(t, model, "db")
	if strings.Contains(model.View().Content, "stale") {
		t.Fatal("successful refresh did not clear the stale indication")
	}
}

func TestDashboardPreviewAndKeys(t *testing.T) {
	fixture := &dashboardFixture{snapshot: serviceFixture("present", "running", "exited")}
	fixture.snapshot.Views[service.ServicesView].Rows[1].Details = map[string]any{
		"Configured image":  "web-image",
		"Configured mounts": service.DashboardMounts{"mount-1", "mount-2", "mount-3", "mount-4", "mount-5", "mount-6", "mount-7", "mount-8"},
	}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	for _, code := range []rune{'j', 'k', tea.KeyDown} {
		model.Update(tea.KeyPressMsg{Code: code})
	}
	expectView(t, model, "web-image", "Configured mounts")
	expectSelectedResource(t, model, "web")
	if _, cmd := model.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("Enter started a command outside filter editing")
	}
	model.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	expectView(t, model, "mount-8")
	expectSelectedResource(t, model, "web")
	model.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	expectView(t, model, "Configured image")
	model.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	expectSelectedResource(t, model, "db")
	model.Update(tea.KeyPressMsg{Code: '?'})
	expectView(t, model, "j/k", "r Refresh")
	_, quit := model.Update(tea.KeyPressMsg{Code: 'q'})
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("q did not quit")
	}
	_, quit = model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("Ctrl+C did not quit")
	}
}

func TestDashboardPreservesScrollForSelectedResource(t *testing.T) {
	fixture := &dashboardFixture{snapshot: serviceFixture("Running", "running", "missing")}
	mounts := make(service.DashboardMounts, 24)
	for i := range mounts {
		mounts[i] = "/project/mount:/container/mount"
	}
	fixture.snapshot.Views[service.ServicesView].Rows[0].Details = map[string]any{"Configured mounts": mounts}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.WindowSizeMsg{Width: 40, Height: 11})
	model.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	offset := model.previewOffset
	if offset <= 0 {
		t.Fatal("PgDn did not scroll the preview")
	}
	for _, key := range []rune{'x', '?', tea.KeyUp, 'r'} {
		_, command := model.Update(tea.KeyPressMsg{Code: key})
		if command != nil {
			model.Update(command())
		}
		if model.previewOffset != offset {
			t.Fatalf("key %q changed preview offset from %d to %d", key, offset, model.previewOffset)
		}
	}
	model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if model.previewOffset != 0 {
		t.Fatal("changing the selection did not reset the preview")
	}
	model.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	model.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	_, refresh := model.Update(tea.KeyPressMsg{Code: 'r'})
	fixture.snapshot.Views[service.ServicesView].Rows[0].Details = nil
	model.Update(refresh())
	if model.previewOffset >= offset {
		t.Fatalf("shorter refreshed preview did not clamp offset %d", model.previewOffset)
	}
}

func TestDashboardEmptyAndInitialError(t *testing.T) {
	fixture := &dashboardFixture{
		snapshot: service.DashboardSnapshot{PodName: "demo", PodStatus: "unknown"},
		err:      errors.New("backend unavailable"),
	}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	expectView(t, model, "No configured Services", "backend unavailable")
}

func expectView(t *testing.T, model *dashboard, fragments ...string) {
	t.Helper()
	view := ansi.Strip(model.View().Content)
	for _, fragment := range fragments {
		if !strings.Contains(view, fragment) {
			t.Errorf("view does not contain %q:\n%s", fragment, view)
		}
	}
}

func expectSelectedResource(t *testing.T, model *dashboard, name string) {
	t.Helper()
	for line := range strings.SplitSeq(model.View().Content, "\n") {
		if strings.HasPrefix(line, "  "+dashboardActive.Render(name)) {
			return
		}
	}
	t.Errorf("no list row starts with highlighted resource %q", name)
}

type dashboardFixture struct {
	snapshot  service.DashboardSnapshot
	err       error
	refreshes int
}

func serviceFixture(podStatus, dbStatus, webStatus string) service.DashboardSnapshot {
	snapshot := service.DashboardSnapshot{PodName: "demo", PodStatus: podStatus}
	snapshot.Views[service.ServicesView].Rows = []service.DashboardRow{
		{ID: "db", Name: "db", Status: dbStatus}, {ID: "web", Name: "web", Status: webStatus},
	}
	return snapshot
}

func (f *dashboardFixture) Configured() service.DashboardSnapshot {
	snapshot := f.snapshot
	snapshot.PodStatus = "unknown"
	for view, observation := range snapshot.Views {
		snapshot.Views[view].Rows = slices.Clone(observation.Rows)
		if view != int(service.CommandsView) && view != int(service.PortsView) {
			for i := range snapshot.Views[view].Rows {
				snapshot.Views[view].Rows[i].Status = "unknown"
			}
		}
	}
	return snapshot
}

func (f *dashboardFixture) Refresh(context.Context) service.DashboardSnapshot {
	f.refreshes++
	snapshot := f.snapshot
	for view, observation := range snapshot.Views {
		snapshot.Views[view].Rows = slices.Clone(observation.Rows)
	}
	snapshot.Views[service.ServicesView].Err = f.err
	snapshot.PodErr = f.err
	return snapshot
}
