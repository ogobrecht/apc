package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ogobrecht/apc/internal/service"
)

func TestDashboardAlignsAndScrollsPreview(t *testing.T) {
	for _, size := range []struct {
		width, height, tabHeight int
	}{
		{100, 24, 3},
		{40, 20, 9},
		{25, 21, 9},
		{40, 14, 1},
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
					screen := strings.Split(ansi.Strip(model.View().Content), "\n")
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
					space := model.layoutHeight(model.footer()) - size.tabHeight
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
					for _, row := range screen[listStart:top] {
						if at := strings.Index(row, status); at >= 0 && ansi.StringWidth(row[:at]) != column {
							t.Fatalf("status %q is misaligned: %q versus %q", status, row, title)
						}
						if strings.HasPrefix(row, "› "+wantName) {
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
		{"empty views reserve a message row", 20, 0, 0, 0, 1, 19},
		{"configured ports determine the split", 20, 2, 4, 8, 4, 16},
		{"published ports alone yield one list row", 20, 0, 0, 8, 1, 19},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &dashboardFixture{}
			for i := range tt.imageRows {
				name := fmt.Sprintf("image-%d", i)
				fixture.snapshot.Views[service.ImagesView].Rows = append(fixture.snapshot.Views[service.ImagesView].Rows,
					service.DashboardRow{ID: name, Name: name})
			}
			ports := &fixture.snapshot.Views[service.PortsView]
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
			if list := check(); !strings.HasPrefix(list, "Filter: unmatched") {
				t.Fatalf("missing filter prompt in %q", list)
			}
			model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			check()
			if tt.publishedPorts > 0 {
				model.Update(tea.KeyPressMsg{Code: tea.KeyTab})
				for i := 1; i < len(ports.Rows); i++ {
					model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
				}
				if list := check(); !strings.Contains(list, "› "+ports.Rows[len(ports.Rows)-1].Name) {
					t.Fatalf("could not scroll to the last published port in %q", list)
				}
			}
		})
	}
}
