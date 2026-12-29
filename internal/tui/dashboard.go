// Package tui adapts the shared dashboard queries to an interactive terminal.
package tui

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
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
}

type viewState struct {
	selectedID string
	filter     string
	loaded     bool
}

type dashboard struct {
	ctx           context.Context
	query         dashboardQuery
	snapshot      service.DashboardSnapshot
	podLoaded     bool
	refreshing    bool
	current       service.DashboardView
	views         [service.DashboardViewCount]viewState
	editing       bool
	filterDraft   []rune
	help          bool
	width         int
	height        int
	previewOffset int
}

type refreshResult struct {
	snapshot service.DashboardSnapshot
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
}

func (m *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.previewOffset > 0 {
		view, id := m.current, m.previewResourceID()
		width, height, help := m.width, m.height, m.help
		defer func() {
			_, refreshed := msg.(refreshResult)
			switch {
			case m.current != view || m.previewResourceID() != id:
				m.previewOffset = 0
			case refreshed || m.width != width || m.height != height || m.help != help:
				layout := m.resourceLayout()
				if layout.previewHeight > 0 {
					preview := m.previewViewport(layout)
					m.previewOffset = preview.YOffset()
				}
			}
		}()
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 && msg.Height > 0 {
			m.width, m.height = msg.Width, msg.Height
		}
	case refreshResult:
		m.applyRefresh(msg.snapshot)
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
	if key == "enter" {
		return nil
	}

	if key == "pgup" || key == "pgdown" {
		layout := m.resourceLayout()
		if layout.previewHeight == 0 {
			return nil
		}
		preview := m.previewViewport(layout)
		if key == "pgup" {
			preview.PageUp()
		} else {
			preview.PageDown()
		}
		m.previewOffset = preview.YOffset()
		return nil
	}

	switch key {
	case "q":
		return tea.Quit
	case "?":
		m.help = !m.help
	case "r":
		if !m.refreshing {
			return m.startRefresh()
		}
	case "esc":
		state := &m.views[m.current]
		if state.filter != "" {
			state.filter = ""
			m.rememberSelection()
		} else {
			m.help = false
		}
	default:
		m.handleListKey(key)
	}
	return nil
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

func (m *dashboard) handleListKey(key string) {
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
	}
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

func (m *dashboard) previewResourceID() string {
	rows, selected := m.visibleRows()
	if len(rows) == 0 {
		return ""
	}
	return rows[selected].ID
}

func (m *dashboard) moveSelection(offset int) {
	rows, selected := m.visibleRows()
	if len(rows) != 0 {
		next := min(len(rows)-1, max(0, selected+offset))
		m.views[m.current].selectedID = rows[next].ID
	}
}

func (m *dashboard) viewStatus(compact bool) (notice, diagnostic string) {
	if m.current == service.CommandsView {
		return "", ""
	}
	loading, previous, err := m.refreshing, m.views[m.current].loaded, m.snapshot.Views[m.current].Err
	switch {
	case loading && previous && compact:
		return "Refreshing (stale)", ""
	case loading && previous:
		return "Refreshing… showing stale data", ""
	case loading:
		return "Loading…", ""
	case err != nil && previous && compact:
		return "Error (stale)", singleLine(err.Error())
	case err != nil && previous:
		return "Showing stale data. Error", singleLine(err.Error())
	case err != nil:
		return "Error", singleLine(err.Error())
	default:
		return "", ""
	}
}

func singleLine(text string) string {
	return strings.Join(strings.Fields(terminalText(text)), " ")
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
