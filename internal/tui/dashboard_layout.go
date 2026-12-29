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
var dashboardActive = lipgloss.NewStyle().Bold(true).
	Foreground(lipgloss.Color("#101C30")).Background(lipgloss.Color("#87D7FF"))
var dashboardLabel = lipgloss.NewStyle().Bold(true)

const filterLabel = "Filter: "

func (m *dashboard) View() tea.View {
	pod := dashboardLabel.Render("Pod "+singleLine(m.snapshot.PodName)) + "  " + singleLine(m.snapshot.PodStatus)
	if m.podLoaded && (m.refreshing || m.snapshot.PodErr != nil) {
		pod += " (stale)"
	}
	layout := m.resourceLayout()
	filter := m.filterLine(m.width)
	shareStatus := filter != "" && layout.listHeight < 2
	status := m.statusLine(shareStatus)
	if shareStatus {
		filter = ""
	}
	resources := m.resourceSelection()
	sections := []string{layout.tabs}
	if layout.listHeight > 0 {
		sections = append(sections, m.resourceList(layout.listHeight, filter, resources))
	}
	if layout.previewHeight > 0 {
		preview, frame := m.resourcePreview(layout.previewHeight, resources)
		sections = append(sections, frame.Render(preview.View()))
	}
	lines := []string{
		ansi.Truncate(pod, m.width, "…"),
		ansi.Truncate(status, m.width, "…"),
		lipgloss.NewStyle().Height(layout.height).MaxHeight(layout.height).Render(strings.Join(sections, "\n")),
		layout.footer,
	}
	view := tea.NewView(lipgloss.NewStyle().MaxWidth(m.width).MaxHeight(m.height).Render(strings.Join(lines, "\n")))
	view.AltScreen = true
	return view
}

func (m *dashboard) statusLine(shareFilter bool) string {
	notice, diagnostic := m.viewStatus(false)
	status := notice
	if diagnostic != "" {
		status += ": " + diagnostic
	}
	if !shareFilter && lipgloss.Width(status) <= m.width {
		return status
	}
	if status == "" {
		return m.filterLine(m.width)
	}
	const separator = " · "
	if space := m.width - lipgloss.Width(status+separator); shareFilter && space > len(filterLabel) {
		return status + separator + m.filterLine(space)
	}

	notice, diagnostic = m.viewStatus(true)
	status = notice
	minStatusWidth := lipgloss.Width(notice)
	if diagnostic != "" {
		status += ": " + diagnostic
		// Keep room for the start of the reason after the notice.
		minStatusWidth += len(": ") + 2
	}
	const compactSeparator = " "
	const minFilterWidth = 2 // The slash and a character or editing cursor.
	budget := m.width - len(compactSeparator) - minFilterWidth
	if !shareFilter || budget < minStatusWidth {
		return status
	}
	status = ansi.Truncate(status, budget, "…")
	space := m.width - lipgloss.Width(status+compactSeparator)
	return status + compactSeparator + m.filterLine(space)
}

func (m *dashboard) footer(tabHeight int) string {
	footer := "Tab Switch · ↑/↓ Select · PgUp/PgDn Preview · ? Help · q Quit"
	hints := "Tab ↑/↓ PgUp/PgDn / r ? q"
	if m.help {
		footer = "Tab/Shift+Tab Switch · ↑/↓ or j/k Select · PgUp/PgDn Scroll preview\n/ Filter · Esc Clear filter · r Refresh · ? Hide help · q Quit"
		hints = "Help · Tab ↑/↓ j/k PgUp/PgDn / Esc r ? q"
	}
	style := lipgloss.NewStyle().Width(m.width)
	formatted := style.Render(footer)
	// Try compact hints before collapsing the tabs. Reserve two header rows and both panes.
	maxHeight := max(1, m.height-5)
	fullTabBudget := m.height - 4 - tabHeight
	compact := style.Render(ansi.Truncate(hints, m.width, "…"))
	if lipgloss.Height(formatted) > fullTabBudget && lipgloss.Height(compact) <= fullTabBudget {
		formatted = compact
	}
	if lipgloss.Height(formatted) > maxHeight {
		formatted = compact
	}
	if m.editing {
		height := lipgloss.Height(formatted)
		hints := "Enter Apply · Esc Cancel · Ctrl+C Quit"
		if lipgloss.Height(style.Render(hints)) > height {
			hints = "Enter Esc Ctrl+C"
		}
		return style.Height(height).MaxHeight(height).Render(hints)
	}
	return formatted
}

func (m *dashboard) filterLine(width int) string {
	label := filterLabel
	if width <= len(label) {
		label = "/"
	}
	if m.editing {
		input := string(m.filterDraft)
		limit := max(0, width-len(label)-1)
		if cut := lipgloss.Width(input) - limit; cut > 0 {
			input = ansi.TruncateLeft(input, cut, "")
		}
		return ansi.Truncate(label+input+"_", width, "…")
	}
	if filter := m.views[m.current].filter; filter != "" {
		return ansi.Truncate(label+singleLine(filter), width, "…")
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

type resourceLayout struct {
	tabs          string
	footer        string
	height        int
	listHeight    int
	previewHeight int
}

func (m *dashboard) resourceLayout() resourceLayout {
	tabs := m.tabStrip()
	footer := m.footer(lipgloss.Height(tabs))
	height := max(1, m.height-2-lipgloss.Height(footer))
	if m.width < lipgloss.Width(tabs) || height-lipgloss.Height(tabs) < 2 {
		tabs = ansi.Truncate(dashboardActive.Render(" "+dashboardTabs[m.current]+" "), m.width, "…")
	}
	remaining := max(0, height-lipgloss.Height(tabs))
	// Keep room for the filter prompt and a match or empty-state message.
	listDemand := 2
	for i, view := range m.snapshot.Views {
		rowCount := len(view.Rows)
		if i == int(service.PortsView) {
			rowCount = m.snapshot.ConfiguredPortCount
		}
		listDemand = max(listDemand, rowCount)
	}
	listHeight := min(listDemand, remaining/2)
	return resourceLayout{tabs: tabs, footer: footer, height: height, listHeight: listHeight, previewHeight: remaining - listHeight}
}

func (m *dashboard) resourceColumns() func(service.DashboardRow, lipgloss.Style) string {
	width := max(1, m.width-4)
	nameWidth, statusWidth := 0, 0
	for _, row := range m.snapshot.Views[m.current].Rows {
		nameWidth = max(nameWidth, lipgloss.Width(singleLine(row.Name)))
		statusWidth = max(statusWidth, lipgloss.Width(singleLine(row.Status)))
	}
	columnGap := min(2, width-1)
	nameWidth = min(nameWidth, max(1, width-columnGap-statusWidth))
	statusWidth = max(0, width-nameWidth-columnGap)
	return func(row service.DashboardRow, nameStyle lipgloss.Style) string {
		name := ansi.Truncate(singleLine(row.Name), nameWidth, "…")
		status := ansi.Truncate(singleLine(row.Status), statusWidth, "…")
		return nameStyle.Render(name) + strings.Repeat(" ", nameWidth-lipgloss.Width(name)+columnGap) + status
	}
}

type resourceSelection struct {
	rows     []service.DashboardRow
	selected int
	columns  func(service.DashboardRow, lipgloss.Style) string
}

func (m *dashboard) resourceSelection() resourceSelection {
	rows, selected := m.visibleRows()
	return resourceSelection{rows: rows, selected: selected, columns: m.resourceColumns()}
}

func (m *dashboard) resourceList(height int, filter string, resources resourceSelection) string {
	rowLimit := height
	var lines []string
	if filter != "" {
		lines = append(lines, filter)
		rowLimit--
	}
	if len(resources.rows) == 0 {
		lines = append(lines, ansi.Truncate(m.emptyList(), m.width, "…"))
	}
	start := max(0, resources.selected-rowLimit+1)
	for i := start; i < min(len(resources.rows), start+rowLimit); i++ {
		nameStyle := lipgloss.NewStyle()
		if i == resources.selected {
			nameStyle = dashboardActive
		}
		lines = append(lines, "  "+resources.columns(resources.rows[i], nameStyle))
	}
	return lipgloss.NewStyle().Height(height).Render(strings.Join(lines, "\n"))
}

func (m *dashboard) previewViewport(layout resourceLayout) viewport.Model {
	preview, _ := m.resourcePreview(layout.previewHeight, m.resourceSelection())
	return preview
}

func (m *dashboard) resourcePreview(height int, resources resourceSelection) (viewport.Model, lipgloss.Style) {
	body := "No resource selected"
	if len(resources.rows) > 0 {
		row := resources.rows[resources.selected]
		body = resources.columns(row, dashboardLabel) + "\n\n" + dashboardFields(row.Details)
	}
	frame := lipgloss.NewStyle().Padding(0, 2)
	const borderHeight = 2
	if height > borderHeight {
		frame = frame.Padding(0, 1).Border(lipgloss.RoundedBorder()).
			BorderForeground(dashboardBorder)
		height -= borderHeight
	}
	width := max(1, m.width-4)
	preview := viewport.New(viewport.WithWidth(width), viewport.WithHeight(height))
	// Page through the same physical lines that the terminal displays.
	preview.SetContent(ansi.Hardwrap(body, width, true))
	preview.SetYOffset(m.previewOffset)
	return preview, frame
}

func (m *dashboard) tabStrip() string {
	var lines []string
	line := ""
	for i, label := range dashboardTabs {
		style := lipgloss.NewStyle()
		if i == int(m.current) {
			style = dashboardActive
		}
		style = style.Padding(0, 1).Border(lipgloss.RoundedBorder()).BorderForeground(dashboardBorder)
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
		case service.DashboardMounts:
			lines = append(lines, label)
			for _, mount := range value {
				lines = append(lines, "  - "+dashboardValue(mount))
			}
		case service.DashboardCommandEntries:
			entries := make([]string, len(value))
			for i, entry := range value {
				entries[i] = dashboardValue(entry)
				if entries[i] == entry && (strings.ContainsFunc(entry, unicode.IsSpace) || strings.ContainsAny(entry, "'\"\\")) {
					entries[i] = strconv.Quote(entry)
				}
			}
			lines = append(lines, label+" "+strings.Join(entries, " "))
		case service.DashboardArgumentLabels:
			lines = append(lines, label+" "+strings.Join(dashboardValues(value), " "))
		case []string:
			lines = append(lines, label+" "+strings.Join(dashboardValues(value), ", "))
		default:
			lines = append(lines, label+" "+dashboardValue(fmt.Sprint(value)))
		}
	}
	return strings.Join(lines, "\n")
}

func dashboardValues(values []string) []string {
	entries := make([]string, len(values))
	for i, value := range values {
		entries[i] = dashboardValue(value)
	}
	return entries
}

func dashboardValue(value string) string {
	if value == "" || strings.ContainsRune(value, '\n') || terminalText(value) != value {
		return strconv.Quote(value)
	}
	return value
}
