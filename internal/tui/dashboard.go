// Package tui adapts the shared dashboard queries to an interactive terminal.
package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/ogobrecht/apc/internal/service"
)

// RunDashboard opens the read-only dashboard using the caller's terminal streams.
func RunDashboard(ctx context.Context, query service.Dashboard, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	program := tea.NewProgram(newDashboard(ctx, query), tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out))
	if _, err := program.Run(); err != nil {
		return fmt.Errorf("run dashboard: %w", err)
	}
	return nil
}

type dashboardQuery interface {
	Configured() service.DashboardSnapshot
	Refresh(context.Context) service.DashboardSnapshot
	Inspect(context.Context, string) (json.RawMessage, error)
}

type viewState struct {
	selectedID string
	filter     string
	loaded     bool
}

type dashboard struct {
	ctx         context.Context
	query       dashboardQuery
	snapshot    service.DashboardSnapshot
	podLoaded   bool
	refreshing  bool
	current     service.DashboardView
	views       [service.DashboardViewCount]viewState
	editing     bool
	filterDraft []rune
	help        bool
	width       int
	height      int
	detail      *inspection
}

type inspection struct {
	id      string
	name    string
	loading bool
	loaded  bool
	err     error
	cancel  context.CancelFunc
	body    viewport.Model
}

type refreshResult struct {
	snapshot service.DashboardSnapshot
}

type inspectionResult struct {
	target *inspection
	text   string
	err    error
}

func newDashboard(ctx context.Context, query dashboardQuery) *dashboard {
	model := &dashboard{
		ctx: ctx, query: query, snapshot: query.Configured(),
		refreshing: true, width: 80, height: 24,
	}
	model.rememberSelection()
	return model
}

func (m *dashboard) Init() tea.Cmd {
	return m.startRefresh()
}

func (m *dashboard) startRefresh() tea.Cmd {
	m.refreshing = true
	ctx, query := m.ctx, m.query
	return func() tea.Msg {
		return refreshResult{snapshot: query.Refresh(ctx)}
	}
}

func (m *dashboard) startInspection() tea.Cmd {
	target := m.detail
	if m.current != service.ServicesView || target == nil || target.loading {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	target.cancel = cancel
	target.loading = true
	query, name := m.query, target.name
	return func() tea.Msg {
		defer cancel()
		raw, err := query.Inspect(ctx, name)
		var formatted bytes.Buffer
		if err == nil {
			err = json.Indent(&formatted, raw, "", "  ")
		}
		return inspectionResult{target: target, text: terminalText(formatted.String()), err: err}
	}
}

func (m *dashboard) applyRefresh(snapshot service.DashboardSnapshot) {
	m.refreshing = false
	// Keep the most recent complete observation for each view independently.
	if snapshot.PodErr == nil {
		m.podLoaded = true
	} else if m.podLoaded {
		snapshot.PodStatus = m.snapshot.PodStatus
	}
	for view, observation := range snapshot.Views {
		state := &m.views[view]
		if observation.Err == nil {
			state.loaded = true
		} else if state.loaded {
			snapshot.Views[view].Rows = m.snapshot.Views[view].Rows
		}
	}
	m.snapshot = snapshot
	if !m.editing {
		m.rememberSelection()
	}
	m.updateResourceInspection()
}

func (m *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 && msg.Height > 0 {
			m.width, m.height = msg.Width, msg.Height
		}
	case refreshResult:
		m.applyRefresh(msg.snapshot)
	case inspectionResult:
		// A canceled inspection may still finish after its view closes.
		if m.detail != msg.target {
			break
		}
		detail := m.detail
		detail.loading, detail.err = false, msg.err
		if msg.err == nil {
			detail.loaded = true
			detail.body.SetContent(msg.text)
			detail.body.GotoTop()
		}
	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	case tea.PasteMsg:
		if m.editing {
			m.appendFilter(msg.Content)
		}
	}
	return m, nil
}

func (m *dashboard) appendFilter(text string) {
	for _, r := range text {
		if len(m.filterDraft) >= 256 {
			break
		}
		if unicode.IsPrint(r) {
			m.filterDraft = append(m.filterDraft, r)
		}
	}
}

func (m *dashboard) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if key == "ctrl+c" {
		return tea.Quit
	}
	if m.editing {
		m.handleFilterKey(key, msg.Text)
		return nil
	}

	switch key {
	case "q":
		return tea.Quit
	case "?":
		m.help = !m.help
		return nil
	case "r":
		var refresh tea.Cmd
		if !m.refreshing {
			refresh = m.startRefresh()
		}
		return tea.Batch(refresh, m.startInspection())
	case "esc":
		state := &m.views[m.current]
		switch {
		case m.detail != nil:
			if m.detail.cancel != nil {
				m.detail.cancel()
			}
			m.detail = nil
		case state.filter != "":
			state.filter = ""
			m.rememberSelection()
		default:
			m.help = false
		}
		return nil
	}

	if detail := m.detail; detail != nil {
		m.sizeInspectionViewport(&detail.body, m.detailHeader(), m.footer())
		var cmd tea.Cmd
		detail.body, cmd = detail.body.Update(msg)
		return cmd
	}
	return m.handleListKey(key)
}

func (m *dashboard) handleFilterKey(key, input string) {
	switch key {
	case "enter", "esc":
		if key == "enter" {
			m.views[m.current].filter = strings.TrimSpace(string(m.filterDraft))
		}
		m.editing = false
		m.rememberSelection()
	case "backspace":
		m.filterDraft = m.filterDraft[:max(0, len(m.filterDraft)-1)]
	case "ctrl+u":
		m.filterDraft = nil
	default:
		m.appendFilter(input)
	}
}

func (m *dashboard) handleListKey(key string) tea.Cmd {
	switch key {
	case "tab":
		m.current = (m.current + 1) % service.DashboardViewCount
		m.rememberSelection()
	case "shift+tab":
		m.current = (m.current + service.DashboardViewCount - 1) % service.DashboardViewCount
		m.rememberSelection()
	case "/":
		m.filterDraft = []rune(m.views[m.current].filter)
		m.editing = true
	case "up", "k":
		m.moveSelection(-1)
	case "down", "j":
		m.moveSelection(1)
	case "enter":
		rows, selected := m.visibleRows()
		if len(rows) == 0 {
			return nil
		}
		row := rows[selected]
		m.views[m.current].selectedID = row.ID
		body := viewport.New()
		body.SoftWrap = true
		m.detail = &inspection{id: row.ID, name: row.Name, body: body}
		m.updateResourceInspection()
		return m.startInspection()
	}
	return nil
}

func (m *dashboard) visibleRows() ([]service.DashboardRow, int) {
	state := m.views[m.current]
	filter := state.filter
	if m.editing {
		filter = strings.TrimSpace(string(m.filterDraft))
	}
	rows := m.snapshot.Views[m.current].Rows
	if filter != "" {
		filter = strings.ToLower(filter)
		var matches []service.DashboardRow
		for _, row := range rows {
			if strings.Contains(strings.ToLower(row.Name+" "+row.Status), filter) {
				matches = append(matches, row)
			}
		}
		rows = matches
	}
	selected := slices.IndexFunc(rows, func(row service.DashboardRow) bool { return row.ID == state.selectedID })
	return rows, max(0, selected)
}

func (m *dashboard) rememberSelection() {
	m.moveSelection(0)
}

func (m *dashboard) moveSelection(offset int) {
	rows, selected := m.visibleRows()
	if len(rows) != 0 {
		next := min(len(rows)-1, max(0, selected+offset))
		m.views[m.current].selectedID = rows[next].ID
	}
}

func (m *dashboard) updateResourceInspection() {
	if m.detail == nil || m.current == service.ServicesView {
		return
	}
	detail := m.detail
	for _, row := range m.snapshot.Views[m.current].Rows {
		if row.ID != detail.id {
			continue
		}
		var data bytes.Buffer
		encoder := json.NewEncoder(&data)
		encoder.SetIndent("", "  ")
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(row.Details); err != nil {
			detail.body.SetContent("Could not display resource details")
			return
		}
		body := escapeJSONForTerminal(strings.TrimSuffix(data.String(), "\n"))
		detail.body.SetContent(terminalText(row.Status) + "\n\n" + body)
		return
	}
	detail.body.SetContent("Resource is no longer observed")
}

func (m *dashboard) View() tea.View {
	var content string
	if m.detail == nil {
		content = m.listView()
	} else {
		header, footer := m.detailHeader(), m.footer()
		body := m.detail.body
		m.sizeInspectionViewport(&body, header, footer)
		content = header + "\n" + body.View() + "\n" + footer
	}
	view := tea.NewView(lipgloss.NewStyle().MaxWidth(m.width).MaxHeight(m.height).Render(content))
	view.AltScreen = true
	return view
}

func (m *dashboard) listView() string {
	title := lipgloss.NewStyle().Bold(true)
	header := title.Render("Pod "+m.snapshot.PodName) + "  " + singleLine(m.snapshot.PodStatus)
	if m.podLoaded && (m.refreshing || m.snapshot.PodErr != nil) {
		header += " (stale)"
	}
	tabs := [service.DashboardViewCount]string{
		service.ServicesView:     "Services",
		service.ImagesView:       "Images",
		service.PortsView:        "Ports",
		service.CertificatesView: "Certificates",
		service.DownloadsView:    "Downloads",
		service.CommandsView:     "Commands",
	}
	viewName := tabs[m.current]
	tabs[m.current] = "[" + viewName + "]"
	tabBar := strings.Join(tabs[:], "  ")
	if lipgloss.Width(tabBar) > m.width {
		tabBar = tabs[m.current]
	}
	header += "\n" + title.Render(tabBar)
	if status := m.viewStatus(); status != "" {
		header += "\n" + status
	}
	if m.editing {
		input := m.filterDraft
		for len(input) > 0 && lipgloss.Width(string(input)) > m.width-len("Filter: _") {
			input = input[1:]
		}
		header += "\nFilter: " + string(input) + "_"
	} else if filter := m.views[m.current].filter; filter != "" {
		header += "\nFilter: " + singleLine(filter)
	}

	footer := m.footer()
	rows, selected := m.visibleRows()
	if len(rows) == 0 {
		empty := "No configured " + viewName
		switch {
		case m.editing || m.views[m.current].filter != "":
			empty = "No matching " + viewName
		case m.current == service.PortsView:
			empty = "No configured or observed Ports"
		}
		return header + "\n" + empty + "\n" + footer
	}

	height := max(1, m.height-lipgloss.Height(header)-lipgloss.Height(footer))
	start := min(max(0, selected-height+1), max(0, len(rows)-height))
	var content strings.Builder
	content.WriteString(header + "\n")
	for i := start; i < min(len(rows), start+height); i++ {
		name, status := singleLine(rows[i].Name), singleLine(rows[i].Status)
		name = lipgloss.NewStyle().MaxWidth(max(1, m.width-lipgloss.Width(status)-4)).Render(name)
		row := name + "  " + status
		if i == selected {
			content.WriteString(title.Render("> "+row) + "\n")
		} else {
			content.WriteString("  " + row + "\n")
		}
	}
	content.WriteString(footer)
	return content.String()
}

func (m *dashboard) viewStatus() string {
	if m.current == service.CommandsView {
		return ""
	}
	return requestStatus(m.refreshing, m.views[m.current].loaded, m.snapshot.Views[m.current].Err)
}

func (m *dashboard) detailHeader() string {
	header := lipgloss.NewStyle().Bold(true).Render("Inspect " + singleLine(m.detail.name))
	status := m.viewStatus()
	if m.current == service.ServicesView {
		status = requestStatus(m.detail.loading, m.detail.loaded, m.detail.err)
	}
	if status != "" {
		header += "\n" + status
	}
	return header
}

func (m *dashboard) sizeInspectionViewport(body *viewport.Model, header, footer string) {
	body.SetWidth(m.width)
	body.SetHeight(max(1, m.height-lipgloss.Height(header)-lipgloss.Height(footer)))
}

func (m *dashboard) footer() string {
	switch {
	case m.editing:
		return "Enter Apply · Esc Cancel · Ctrl+C Quit"
	case m.detail != nil && m.help:
		return "↑/↓ or j/k Scroll · PgUp/PgDn Page\nEsc Back · r Refresh · ? Hide help · q or Ctrl+C Quit"
	case m.detail != nil:
		return "Esc Back · ? Help · q Quit"
	case m.help:
		return "Tab/Shift+Tab Switch · ↑/↓ or j/k Select · Enter Inspect\n/ Filter · Esc Clear · r Refresh · ? Hide help · q or Ctrl+C Quit"
	default:
		return "? Help · Tab Switch · / Filter · q Quit"
	}
}

func requestStatus(loading, previous bool, err error) string {
	switch {
	case loading && previous:
		return "Refreshing… showing stale data"
	case loading:
		return "Loading…"
	case err != nil:
		message := "Error: " + singleLine(err.Error())
		if previous {
			message = "Showing stale data. " + message
		}
		return message
	default:
		return ""
	}
}

func singleLine(text string) string {
	return strings.Join(strings.Fields(terminalText(text)), " ")
}

// escapeJSONForTerminal quotes controls that encoding/json leaves literal inside strings.
func escapeJSONForTerminal(text string) string {
	var escaped strings.Builder
	escaped.Grow(len(text))
	for _, r := range text {
		if isTerminalControl(r) {
			fmt.Fprintf(&escaped, "\\u%04x", r)
		} else {
			escaped.WriteRune(r)
		}
	}
	return escaped.String()
}

func terminalText(text string) string {
	return strings.Map(func(r rune) rune {
		if isTerminalControl(r) {
			return -1
		}
		return r
	}, text)
}

func isTerminalControl(r rune) bool {
	return r != '\n' && unicode.IsControl(r)
}
