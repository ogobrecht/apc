package tui

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ogobrecht/apc/internal/service"
)

var dashboardTabs = [service.DashboardViewCount]string{"Services", "Images", "Ports", "Certificates", "Downloads", "Commands"}

var dashboardBorder = lipgloss.Color("#53657A")
var dashboardAccent = lipgloss.NewStyle().Foreground(lipgloss.Color("#87D7FF"))
var dashboardMuted = lipgloss.NewStyle().Foreground(lipgloss.Color("#9CA8B7"))
var dashboardActive = lipgloss.NewStyle().Bold(true).
	Foreground(lipgloss.Color("#101C30")).Background(lipgloss.Color("#87D7FF"))
var dashboardLabel = lipgloss.NewStyle().Bold(true)

func (m *dashboard) View() tea.View {
	pod := dashboardLabel.Render("Pod "+singleLine(m.snapshot.PodName)) + "  " + dashboardAccent.Render(singleLine(m.snapshot.PodStatus))
	if m.podLoaded && (m.refreshing || m.snapshot.PodErr != nil) {
		pod += " (stale)"
	}
	status := m.viewStatus()
	footer := m.footer()
	height := m.layoutHeight(footer)
	content, _ := m.bottomPreview(height)
	lines := []string{
		ansi.Truncate(pod, m.width, "…"),
		ansi.Truncate(status, m.width, "…"),
		lipgloss.NewStyle().Height(height).MaxHeight(height).Render(content),
		footer,
	}
	view := tea.NewView(lipgloss.NewStyle().MaxWidth(m.width).MaxHeight(m.height).Render(strings.Join(lines, "\n")))
	view.AltScreen = true
	return view
}

func (m *dashboard) footer() string {
	help := "Tab/Shift+Tab Switch · ↑/↓ or j/k Select · PgUp/PgDn Scroll preview\n/ Filter · Esc Clear filter · r Refresh · ? Hide help · q Quit"
	footer := "Tab Switch · ↑/↓ Select · PgUp/PgDn Preview · ? Help · q Quit"
	if m.help {
		footer = help
	}
	style := lipgloss.NewStyle().Width(m.width)
	formatted := style.Render(footer)
	if m.editing {
		return style.Height(lipgloss.Height(formatted)).Render("Enter Apply · Esc Cancel · Ctrl+C Quit")
	}
	return formatted
}

func (m *dashboard) layoutHeight(footer string) int {
	return max(1, m.height-2-lipgloss.Height(footer))
}

func (m *dashboard) filterLine() string {
	const label = "Filter: "
	if m.editing {
		input := string(m.filterDraft)
		limit := max(0, m.width-len(label)-1)
		if cut := lipgloss.Width(input) - limit; cut > 0 {
			input = ansi.TruncateLeft(input, cut, "")
		}
		return ansi.Truncate(label+input+"_", m.width, "…")
	}
	if filter := m.views[m.current].filter; filter != "" {
		return ansi.Truncate(label+singleLine(filter), m.width, "…")
	}
	return ""
}

func (m *dashboard) emptyList() string {
	name := dashboardTabs[m.current]
	switch {
	case m.editing || m.views[m.current].filter != "":
		return "No matching " + name
	case m.current == service.PortsView:
		return "No configured or observed Ports"
	default:
		return "No configured " + name
	}
}

func (m *dashboard) bottomPreview(height int) (string, viewport.Model) {
	const borderHeight = 2
	tabs := m.tabStrip()
	// Wrapped tabs can fill a short terminal. Keep the active view and leave room for both panes.
	if m.width < lipgloss.Width(tabs) || height-lipgloss.Height(tabs) < 4 {
		tabs = ansi.Truncate(dashboardActive.Render(" "+dashboardTabs[m.current]+" "), m.width, "…")
	}
	remaining := max(0, height-lipgloss.Height(tabs))
	// Reserve room for an empty-state message and keep the preview steady
	// when switching views or filtering.
	listDemand := 1
	for i, view := range m.snapshot.Views {
		rowCount := len(view.Rows)
		if i == int(service.PortsView) {
			// Published bindings can add multiple rows per configured mapping.
			rowCount = 0
			for _, row := range view.Rows {
				if row.Status == "configured" {
					rowCount++
				}
			}
		}
		listDemand = max(listDemand, rowCount)
	}
	listHeight := min(listDemand, remaining/2)
	detailsHeight := remaining - listHeight
	sections := []string{tabs}
	rowLimit := listHeight
	if filter := m.filterLine(); filter != "" && rowLimit > 0 {
		sections = append(sections, filter)
		rowLimit--
	}

	width := max(1, m.width-4)
	nameWidth, statusWidth := 0, 0
	for _, row := range m.snapshot.Views[m.current].Rows {
		nameWidth = max(nameWidth, lipgloss.Width(singleLine(row.Name)))
		statusWidth = max(statusWidth, lipgloss.Width(singleLine(row.Status)))
	}
	columnGap := min(2, width-1)
	nameWidth = min(nameWidth, max(1, width-columnGap-statusWidth))
	statusWidth = max(0, width-nameWidth-columnGap)
	columns := func(row service.DashboardRow, nameStyle lipgloss.Style) string {
		name := ansi.Truncate(singleLine(row.Name), nameWidth, "…")
		status := ansi.Truncate(singleLine(row.Status), statusWidth, "…")
		return nameStyle.Render(name) + strings.Repeat(" ", nameWidth-lipgloss.Width(name)+columnGap) +
			dashboardMuted.Render(status)
	}

	rows, selected := m.visibleRows()
	var lines []string
	if rowLimit > 0 {
		if len(rows) == 0 {
			lines = append(lines, ansi.Truncate(m.emptyList(), m.width, "…"))
		}
		start := max(0, selected-rowLimit+1)
		selectedStyle := dashboardAccent.Bold(true)
		for i := start; i < min(len(rows), start+rowLimit); i++ {
			if i == selected {
				lines = append(lines, selectedStyle.Render("› ")+columns(rows[i], selectedStyle))
			} else {
				lines = append(lines, "  "+columns(rows[i], lipgloss.NewStyle()))
			}
		}
		sections = append(sections, lipgloss.NewStyle().Height(rowLimit).Render(strings.Join(lines, "\n")))
	}

	body := "No resource selected"
	if len(rows) > 0 {
		row := rows[selected]
		body = columns(row, dashboardLabel) + "\n\n" + dashboardFields(row.Details)
	}
	frame := lipgloss.NewStyle().Padding(0, 2)
	previewHeight := detailsHeight
	if detailsHeight > borderHeight {
		frame = frame.Padding(0, 1).Border(lipgloss.RoundedBorder()).
			BorderForeground(dashboardBorder)
		previewHeight -= borderHeight
	}
	preview := viewport.New(viewport.WithWidth(width), viewport.WithHeight(previewHeight))
	preview.SoftWrap = true
	preview.SetContent(body)
	preview.SetYOffset(m.previewOffset)
	if detailsHeight > 0 {
		sections = append(sections, frame.Render(preview.View()))
	}
	return strings.Join(sections, "\n"), preview
}

func (m *dashboard) tabStrip() string {
	var lines []string
	line := ""
	for i, label := range dashboardTabs {
		active := i == int(m.current)
		style := dashboardMuted.BorderForeground(dashboardBorder)
		if active {
			style = dashboardActive.BorderForeground(lipgloss.Color("#87D7FF"))
		}
		style = style.Padding(0, 1).Border(lipgloss.RoundedBorder())
		cell := style.Render(label)
		if line != "" && lipgloss.Width(line)+lipgloss.Width(cell) > m.width {
			lines = append(lines, line)
			line = ""
		}
		if line == "" {
			line = cell
		} else {
			line = lipgloss.JoinHorizontal(lipgloss.Top, line, cell)
		}
	}
	return strings.Join(append(lines, line), "\n")
}

func dashboardFields(fields map[string]any) string {
	if len(fields) == 0 {
		return "No details"
	}
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		label := "- " + dashboardLabel.Render(key) + ":"
		switch value := fields[key].(type) {
		case []string:
			if key == "Configured mounts" {
				lines = append(lines, label)
				for _, mount := range value {
					lines = append(lines, "  - "+dashboardValue(mount))
				}
				continue
			}
			entries := make([]string, len(value))
			for i, entry := range value {
				entries[i] = dashboardValue(entry)
				if entries[i] == entry && (key == "Command entries" || key == "Configured command") &&
					strings.ContainsFunc(entry, unicode.IsSpace) {
					entries[i] = strconv.Quote(entry)
				}
			}
			separator := ", "
			switch key {
			case "Command entries", "Configured command", "Argument labels":
				separator = " "
			}
			lines = append(lines, label+" "+strings.Join(entries, separator))
		default:
			lines = append(lines, label+" "+dashboardValue(fmt.Sprint(value)))
		}
	}
	return strings.Join(lines, "\n")
}

func dashboardValue(value string) string {
	if value == "" || strings.ContainsRune(value, '\n') || terminalText(value) != value {
		return strconv.Quote(value)
	}
	return value
}
