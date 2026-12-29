package tui

import (
	"errors"
	"strings"
	"testing"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/ogobrecht/apc/internal/service"
)

func TestDashboardFilterNavigationAndPreview(t *testing.T) {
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
	expectView(t, model, "Images")
	expectSelectedResource(t, model, "db")
	key(tea.KeyDown)
	key('/')
	for _, letter := range "WEB" {
		key(letter)
	}
	key(tea.KeyEnter)
	expectView(t, model, "WEB")
	expectSelectedResource(t, model, "web")
	if strings.Contains(model.View().Content, "db") {
		t.Fatal("filter kept nonmatching image")
	}
	expectView(t, model, "Services: frontend", "missing")

	fixture.snapshot.Views[service.ImagesView].Err = errors.New("image backend failed")
	fixture.snapshot.Views[service.ImagesView].Rows[1].Status = "unknown"
	fixture.snapshot.Views[service.DownloadsView].Rows[0].Status = "present"
	model.Update(key('r')())
	expectView(t, model, "stale", "image backend failed", "  web  missing")
	expectSelectedResource(t, model, "web")
	for range 3 {
		key(tea.KeyTab)
	}
	expectView(t, model, "Downloads", "  archive  present")
	expectSelectedResource(t, model, "archive")
	if strings.Contains(model.View().Content, "stale") {
		t.Fatal("unrelated image error marked downloads stale")
	}
	for range 3 {
		model.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	}
	expectView(t, model, "WEB")
	expectSelectedResource(t, model, "web")
	key('/')
	key('x')
	expectView(t, model, "No matching")
	key(tea.KeyEscape)
	expectView(t, model, "WEB")
	expectSelectedResource(t, model, "web")
	key(tea.KeyEscape)
	expectView(t, model, "db")
	expectSelectedResource(t, model, "web")
}

func TestDashboardRendersCommandDetails(t *testing.T) {
	tests := []struct {
		name    string
		details map[string]any
		want    []string
	}{
		{
			name: "description and argument labels are readable",
			details: map[string]any{
				"Description":     "Check the endpoint.",
				"Argument labels": service.DashboardArgumentLabels{"<request path>", "[extra options]"},
			},
			want: []string{"Check the endpoint.", "<request path>", "[extra options]"},
		},
		{
			name: "control characters are escaped",
			details: map[string]any{
				"Command entries": service.DashboardCommandEntries{"printf", "two words", "A\u0085B\u007fC\nD"},
			},
			want: []string{`"two words"`, `"A\u0085B\x7fC\nD"`},
		},
		{
			name: "literal quote, backslash, and empty arguments retain their boundaries",
			details: map[string]any{
				"Command entries": service.DashboardCommandEntries{"echo", "\"two", "words\"", `a\b`, ""},
			},
			want: []string{`Command entries: echo "\"two" "words\"" "a\\b" ""`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &dashboardFixture{snapshot: service.DashboardSnapshot{PodName: "demo"}}
			fixture.snapshot.Views[service.CommandsView].Rows = []service.DashboardRow{
				{ID: "check", Name: "check", Status: "Host", Details: tt.details},
			}
			model := newDashboard(t.Context(), fixture)
			model.Update(model.Init()())
			model.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
			expectSelectedResource(t, model, "check")
			expectView(t, model, tt.want...)
		})
	}
}
