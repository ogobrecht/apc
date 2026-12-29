package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ogobrecht/apc/internal/service"
)

func TestDashboardSelectionStyling(t *testing.T) {
	fixture := &dashboardFixture{snapshot: serviceFixture("Running", "running", "missing")}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	active := strings.Split(model.tabStrip(), "\n")
	if want := dashboardActive.Render("Services"); !strings.Contains(active[1], want) {
		t.Fatalf("active tab line %q does not contain styled label %q", active[1], want)
	}
	expectSelectedResource(t, model, "db")
	model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	expectSelectedResource(t, model, "web")
	model.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	inactive := strings.Split(model.tabStrip(), "\n")
	for _, line := range []int{0, 2} {
		if active[line] != inactive[line] {
			t.Errorf("switching tabs changed the horizontal borders on line %d", line+1)
		}
	}
}

func TestDashboardAlignsAndScrollsPreview(t *testing.T) {
	for _, size := range []struct {
		width, height, tabHeight int
	}{
		{100, 24, 3},
		{40, 20, 9},
		{25, 21, 9},
		{40, 12, 1},
	} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			fixture := &dashboardFixture{}
			for view := range fixture.snapshot.Views {
				for i := range 7 {
					name := fmt.Sprintf("%d-item", i)
					if i == 0 {
						name += "-with-a-very-long-resource-name"
					}
					status := "present"
					if service.DashboardView(view) == service.CommandsView {
						status = "Service database"
					}
					fixture.snapshot.Views[view].Rows = append(fixture.snapshot.Views[view].Rows,
						service.DashboardRow{ID: name, Name: name, Status: status})
				}
			}
			model := newDashboard(t.Context(), fixture)
			model.Update(model.Init()())
			model.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
			press := func(code rune) {
				model.Update(tea.KeyPressMsg{Code: code})
			}
			for view := range fixture.snapshot.Views {
				rows := fixture.snapshot.Views[view].Rows
				status := rows[0].Status
				listStart := 2 + size.tabHeight
				check := func(wantName string) (int, int) {
					t.Helper()
					content := model.View().Content
					screen := strings.Split(ansi.Strip(content), "\n")
					top, bottom := -1, -1
					for i, line := range screen {
						if strings.Count(line, "─") != size.width-2 {
							continue
						}
						if strings.HasPrefix(line, "╭─") {
							top = i
						}
						if strings.HasPrefix(line, "╰─") {
							bottom = i
						}
					}
					if top <= listStart || bottom <= top {
						t.Fatalf("could not locate list and preview in %s\n%s", dashboardTabs[view], strings.Join(screen, "\n"))
					}
					space := model.resourceLayout().height - size.tabHeight
					if wantList := min(len(rows), space/2); top-listStart != wantList || bottom-top+1 != space-wantList {
						t.Fatalf("list and preview used %d and %d rows, want %d and %d", top-listStart, bottom-top+1, wantList, space-wantList)
					}
					title := screen[top+1]
					at := strings.Index(title, status)
					if at < 0 || !strings.Contains(title, wantName) {
						t.Fatalf("preview did not follow selection %q: %q", wantName, title)
					}
					column := ansi.StringWidth(title[:at])
					selected := false
					stylePrefix, _, _ := strings.Cut(dashboardActive.Render(wantName), wantName)
					for _, rendered := range strings.Split(content, "\n")[listStart:top] {
						row := ansi.Strip(rendered)
						if at := strings.Index(row, status); at >= 0 && ansi.StringWidth(row[:at]) != column {
							t.Fatalf("status %q is misaligned: %q versus %q", status, row, title)
						}
						if strings.HasPrefix(rendered, "  "+stylePrefix+wantName) {
							selected = true
						}
					}
					if !selected {
						t.Fatalf("selected row %q is off screen", wantName)
					}
					if !model.editing && model.views[view].filter == "" && strings.TrimSpace(screen[top-1]) == "" {
						t.Fatal("found a blank line between the full list and preview")
					}
					return top, column
				}
				top, column := check("0-")
				for range len(rows) - 1 {
					press(tea.KeyDown)
				}
				if gotTop, gotColumn := check("6-"); gotTop != top || gotColumn != column {
					t.Fatal("scrolling moved the preview or status column")
				}
				press('/')
				model.Update(tea.PasteMsg{Content: "6-item"})
				if gotTop, gotColumn := check("6-"); gotTop != top || gotColumn != column {
					t.Fatal("editing the filter moved the preview or status column")
				}
				press(tea.KeyEnter)
				if gotTop, gotColumn := check("6-"); gotTop != top || gotColumn != column {
					t.Fatal("applying the filter moved the preview or status column")
				}
				press(tea.KeyTab)
			}
		})
	}
}

func TestDashboardSharesListHeightAcrossViews(t *testing.T) {
	for _, tt := range []struct {
		name                                              string
		space, imageRows, configuredPorts, publishedPorts int
		wantList, wantPreview                             int
	}{
		{"capped at half", 20, 12, 0, 0, 10, 10},
		{"limited by largest view", 20, 7, 0, 0, 7, 13},
		{"odd row goes to preview", 19, 12, 0, 0, 9, 10},
		{"empty views reserve a prompt and message row", 20, 0, 0, 0, 2, 18},
		{"configured ports determine the split", 20, 2, 4, 8, 4, 16},
		{"published ports alone yield the minimum list height", 20, 0, 0, 8, 2, 18},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &dashboardFixture{}
			for i := range tt.imageRows {
				name := fmt.Sprintf("image-%d", i)
				fixture.snapshot.Views[service.ImagesView].Rows = append(fixture.snapshot.Views[service.ImagesView].Rows,
					service.DashboardRow{ID: name, Name: name})
			}
			ports := &fixture.snapshot.Views[service.PortsView]
			fixture.snapshot.ConfiguredPortCount = tt.configuredPorts
			for i := range tt.configuredPorts {
				name := fmt.Sprintf("configured-port-%d", i)
				ports.Rows = append(ports.Rows, service.DashboardRow{ID: name, Name: name, Status: "configured"})
			}
			for i := range tt.publishedPorts {
				name := fmt.Sprintf("published-port-%d", i)
				ports.Rows = append(ports.Rows, service.DashboardRow{ID: name, Name: name, Status: "published"})
			}
			model := newDashboard(t.Context(), fixture)
			model.Update(model.Init()())
			model.Update(tea.WindowSizeMsg{Width: 100, Height: tt.space + 6})
			check := func() string {
				t.Helper()
				screen := strings.Split(ansi.Strip(model.View().Content), "\n")
				const listStart = 5 // Two status lines and three tab lines.
				top := listStart + tt.wantList
				bottom := top + tt.wantPreview - 1
				if len(screen) <= bottom || !strings.HasPrefix(screen[top], "╭─") || !strings.HasPrefix(screen[bottom], "╰─") {
					t.Fatalf("expected preview border at lines %d and %d\n%s", top+1, bottom+1, strings.Join(screen, "\n"))
				}
				return strings.Join(screen[listStart:top], "\n")
			}
			if list := check(); !strings.Contains(list, "No configured Services") {
				t.Fatalf("missing empty list message in %q", list)
			}
			model.Update(tea.KeyPressMsg{Code: tea.KeyTab})
			check()
			model.Update(tea.KeyPressMsg{Code: '/'})
			model.Update(tea.PasteMsg{Content: "unmatched"})
			if list := check(); !strings.HasPrefix(list, "Filter: unmatched") || !strings.Contains(list, "No matching Images") {
				t.Fatalf("missing filter prompt or empty-state message in %q", list)
			}
			model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			if list := check(); !strings.Contains(list, "No matching Images") {
				t.Fatalf("missing applied filter empty-state message in %q", list)
			}
			if tt.publishedPorts > 0 {
				model.Update(tea.KeyPressMsg{Code: tea.KeyTab})
				for i := 1; i < len(ports.Rows); i++ {
					model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
				}
				check()
				expectSelectedResource(t, model, ports.Rows[len(ports.Rows)-1].Name)
			}
		})
	}
}

func TestDashboardFiltersSingleService(t *testing.T) {
	for _, height := range []int{24, 9} {
		t.Run(fmt.Sprint(height), func(t *testing.T) {
			fixture := &dashboardFixture{}
			fixture.snapshot.Views[service.ServicesView].Rows = []service.DashboardRow{
				{ID: "web", Name: "web", Status: "running"},
			}
			model := newDashboard(t.Context(), fixture)
			model.Update(model.Init()())
			model.Update(tea.WindowSizeMsg{Width: 100, Height: height})
			if height == 9 {
				expectView(t, model, "Certificates", "Downloads", "Commands")
				expectSelectedResource(t, model, "web")
			}
			model.Update(tea.KeyPressMsg{Code: '/'})
			model.Update(tea.PasteMsg{Content: "we"})
			expectView(t, model, "Filter: we_")
			expectSelectedResource(t, model, "web")
			model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			expectView(t, model, "Filter: we")
			expectSelectedResource(t, model, "web")
			model.Update(tea.KeyPressMsg{Code: '/'})
			model.Update(tea.PasteMsg{Content: "x"})
			expectView(t, model, "Filter: wex_", "No matching Services")
		})
	}
}

func TestDashboardCompactHelpLeavesBothPanesVisible(t *testing.T) {
	fixture := &dashboardFixture{}
	fixture.snapshot.Views[service.ServicesView].Rows = []service.DashboardRow{
		{ID: "web", Name: "web", Status: "running", Details: map[string]any{"Configured image": "nginx"}},
	}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.WindowSizeMsg{Width: 32, Height: 8})
	model.Update(tea.KeyPressMsg{Code: '?'})
	expectView(t, model, "Services", "Tab ↑/↓")
	expectSelectedResource(t, model, "web")
	for range 3 {
		model.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	expectView(t, model, "Configured image: nginx")
	expectSelectedResource(t, model, "web")
}

func TestDashboardCompactsFooterBeforeCollapsingTabs(t *testing.T) {
	fixture := &dashboardFixture{snapshot: serviceFixture("Running", "running", "missing")}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.WindowSizeMsg{Width: 40, Height: 14})
	expectView(t, model, "Certificates", "Downloads", "Commands", "Tab ↑/↓", "db")
	before := model.View().Content
	model.Update(tea.KeyPressMsg{Code: '?'})
	expectView(t, model, "Certificates", "Downloads", "Commands", "j/k", "Esc", "db")
	expectSelectedResource(t, model, "db")
	if layout := model.resourceLayout(); layout.listHeight != 1 || layout.previewHeight != 1 {
		t.Fatalf("want one row for each pane, got list %d and preview %d", layout.listHeight, layout.previewHeight)
	}
	model.Update(tea.KeyPressMsg{Code: '?'})
	if model.View().Content != before {
		t.Fatal("closing help did not restore the normal view")
	}
}

func TestDashboardFilterKeepsRefreshStatusVisible(t *testing.T) {
	for _, size := range []tea.WindowSizeMsg{{Width: 100, Height: 9}, {Width: 32, Height: 6}, {Width: 25, Height: 6}, {Width: 22, Height: 6}} {
		t.Run(fmt.Sprintf("%dx%d", size.Width, size.Height), func(t *testing.T) {
			fixture := &dashboardFixture{snapshot: serviceFixture("Running", "running", "missing")}
			model := newDashboard(t.Context(), fixture)
			model.Update(model.Init()())
			model.Update(size)
			_, refresh := model.Update(tea.KeyPressMsg{Code: 'r'})
			model.Update(tea.KeyPressMsg{Code: '/'})
			filter := strings.Repeat("x", 120) + "tail"
			model.Update(tea.PasteMsg{Content: filter})
			label := "Filter:"
			if size.Width <= 25 {
				label = "/"
			}
			statusLine := func() string {
				lines := strings.SplitN(ansi.Strip(model.View().Content), "\n", 3)
				return lines[1]
			}
			if status := statusLine(); !strings.Contains(status, "Refreshing") || !strings.Contains(status, "stale") ||
				!strings.Contains(status, label) || !strings.Contains(status, "l_") {
				t.Errorf("status line lost the refresh notice or filter prompt: %q", status)
			}
			model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			fixture.err = fmt.Errorf("backend unavailable with a long diagnostic that competes for space")
			model.Update(refresh())
			diagnostic := "backend"
			if size.Width <= 25 {
				diagnostic = "bac"
			}
			if size.Width <= 32 {
				label = "/"
			}
			if status := statusLine(); !strings.Contains(status, "Error") || !strings.Contains(status, "stale") ||
				!strings.Contains(status, diagnostic) || !strings.Contains(status, label) {
				t.Errorf("status line lost the diagnostic or filter: %q", status)
			}
			if got := model.views[service.ServicesView].filter; got != filter {
				t.Fatalf("filter changed to %q", got)
			}
		})
	}
}

func TestDashboardPagesThroughWideCommandArgument(t *testing.T) {
	var argument strings.Builder
	for i := range 160 {
		argument.WriteRune('一' + rune(i))
	}
	fixture := &dashboardFixture{}
	fixture.snapshot.Views[service.CommandsView].Rows = []service.DashboardRow{
		{ID: "wide", Name: "wide", Status: "Host", Details: map[string]any{
			"Command entries": service.DashboardCommandEntries{"echo", argument.String()},
		}},
	}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.WindowSizeMsg{Width: 41, Height: 12})
	model.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	var rendered strings.Builder
	for {
		rendered.WriteString(ansi.Strip(model.View().Content))
		offset := model.previewOffset
		model.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		if model.previewOffset == offset {
			break
		}
	}
	for _, char := range argument.String() {
		if !strings.ContainsRune(rendered.String(), char) {
			t.Errorf("paging skipped %q", char)
		}
	}
}

func TestDashboardUsesTerminalForegroundForUnselectedText(t *testing.T) {
	fixture := &dashboardFixture{snapshot: serviceFixture("Running", "running", "missing")}
	model := newDashboard(t.Context(), fixture)
	model.Update(model.Init()())
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	screen := model.View().Content
	for _, fragment := range []string{"  Running", "web  missing", " Images "} {
		if !strings.Contains(screen, fragment) {
			t.Errorf("expected %q in the terminal foreground, got:\n%s", fragment, screen)
		}
	}
}
