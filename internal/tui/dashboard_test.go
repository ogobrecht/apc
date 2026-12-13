package tui

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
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
	expectView(t, model, "Running", "running", "missing", "> db")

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
	expectView(t, model, "demo", "missing", "> db")
	if strings.Contains(model.View().Content, "stale") {
		t.Fatal("successful refresh did not clear the stale indication")
	}
}

func TestDashboardInspectAndKeys(t *testing.T) {
	fixture := &dashboardFixture{snapshot: serviceFixture("present", "running", "exited")}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	for _, code := range []rune{'j', 'k', tea.KeyDown} {
		model.Update(tea.KeyPressMsg{Code: code})
	}
	expectView(t, model, "> web")
	_, run := model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	expectView(t, model, "Inspect web", "Loading")
	if fixture.inspected != "" {
		t.Fatal("Enter performed I/O before running its command")
	}
	model.Update(run())
	expectView(t, model, `"Name": "web"`, "Esc")
	model.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	model.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	expectView(t, model, "> db")
	model.Update(tea.KeyPressMsg{Code: '?'})
	expectView(t, model, "j/k", "Enter", "r Refresh")
	_, quit := model.Update(tea.KeyPressMsg{Code: 'q'})
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("q did not quit")
	}
	_, quit = model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("Ctrl+C did not quit")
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

func TestDashboardIgnoresInspectionAfterLeaving(t *testing.T) {
	fixture := &dashboardFixture{snapshot: serviceFixture("present", "running", "missing")}
	model := newDashboard(t.Context(), fixture)
	_, inspectDB := model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, inspectWeb := model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model.Update(inspectDB())
	expectView(t, model, "Inspect web", "Loading")
	if !errors.Is(fixture.inspectContextErr, context.Canceled) {
		t.Fatalf("abandoned inspection context error = %v", fixture.inspectContextErr)
	}
	fixture.inspectErr = errors.New("missing service containers")
	model.Update(inspectWeb())
	expectView(t, model, "Inspect web", "missing service containers")
}

func expectView(t *testing.T, model *dashboard, fragments ...string) {
	t.Helper()
	view := model.View().Content
	for _, fragment := range fragments {
		if !strings.Contains(view, fragment) {
			t.Errorf("view does not contain %q:\n%s", fragment, view)
		}
	}
}

type dashboardFixture struct {
	snapshot          service.DashboardSnapshot
	err               error
	refreshes         int
	inspected         string
	inspectContextErr error
	inspectErr        error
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

func (f *dashboardFixture) Inspect(ctx context.Context, name string) (json.RawMessage, error) {
	f.inspected = name
	f.inspectContextErr = ctx.Err()
	if f.inspectErr != nil {
		return nil, f.inspectErr
	}
	return json.Marshal(map[string]string{"Name": name})
}
