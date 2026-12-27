package tui

import (
	"errors"
	"strings"
	"testing"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/ogobrecht/apc/internal/service"
)

func TestDashboardFilterNavigationAndInspection(t *testing.T) {
	fixture := &dashboardFixture{snapshot: service.DashboardSnapshot{PodName: "demo", PodStatus: "Running"}}
	fixture.snapshot.Views[service.ImagesView].Rows = []service.DashboardRow{
		{ID: "db", Name: "db", Status: "present"},
		{ID: "web", Name: "web", Status: "missing", Details: map[string]any{"Services": []string{"frontend"}}},
	}
	fixture.snapshot.Views[service.DownloadsView].Rows = []service.DashboardRow{{ID: "archive", Name: "archive", Status: "missing"}}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	key := func(code rune) tea.Cmd {
		msg := tea.KeyPressMsg{Code: code}
		if code < tea.KeyExtended && unicode.IsPrint(code) {
			msg.Text = string(code)
		}
		_, cmd := model.Update(msg)
		return cmd
	}
	key(tea.KeyTab)
	expectView(t, model, "Images", "> db")
	key(tea.KeyDown)
	key('/')
	for _, letter := range "WEB" {
		key(letter)
	}
	key(tea.KeyEnter)
	expectView(t, model, "WEB", "> web")
	if strings.Contains(model.View().Content, "db") {
		t.Fatal("filter kept nonmatching image")
	}
	key(tea.KeyEnter)
	expectView(t, model, "Inspect web", "frontend", "missing")
	key(tea.KeyEscape)

	fixture.snapshot.Views[service.ImagesView].Err = errors.New("image backend failed")
	fixture.snapshot.Views[service.ImagesView].Rows[1].Status = "unknown"
	fixture.snapshot.Views[service.DownloadsView].Rows[0].Status = "present"
	model.Update(key('r')())
	expectView(t, model, "stale", "image backend failed", "> web  missing")
	for range 3 {
		key(tea.KeyTab)
	}
	expectView(t, model, "Downloads", "> archive  present")
	if strings.Contains(model.View().Content, "stale") {
		t.Fatal("unrelated image error marked downloads stale")
	}
	for range 3 {
		model.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	}
	expectView(t, model, "WEB", "> web")
	key('/')
	key('x')
	expectView(t, model, "No matching")
	key(tea.KeyEscape)
	expectView(t, model, "WEB", "> web")
	key(tea.KeyEscape)
	expectView(t, model, "db", "> web")
}

func TestDashboardDisplaysCommandArgumentLabels(t *testing.T) {
	fixture := &dashboardFixture{snapshot: service.DashboardSnapshot{PodName: "demo"}}
	fixture.snapshot.Views[service.CommandsView].Rows = []service.DashboardRow{
		{ID: "check", Name: "check", Status: "Host", Details: map[string]any{
			"Description":     "Check the endpoint.",
			"Argument labels": []string{"<request path>", "[extra options]"},
		}},
	}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	expectView(t, model, "Inspect check", "Check the endpoint.", "<request path>", "[extra options]")
}

func TestDashboardEscapesControlCharactersInCommandEntries(t *testing.T) {
	fixture := &dashboardFixture{snapshot: service.DashboardSnapshot{PodName: "demo"}}
	fixture.snapshot.Views[service.CommandsView].Rows = []service.DashboardRow{
		{ID: "check", Name: "check", Status: "Host", Details: map[string]any{
			"Command entries": []string{"printf", "A\u0085B\u007fC\nD"},
		}},
	}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	expectView(t, model, `"A\u0085B\u007fC\nD"`)
}
