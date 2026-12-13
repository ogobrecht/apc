// Package tui adapts the shared dashboard queries to an interactive terminal.
package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	Refresh(context.Context) (service.DashboardSnapshot, error)
	Inspect(context.Context, string) (json.RawMessage, error)
}

type dashboard struct {
	ctx                  context.Context
	query                dashboardQuery
	snapshot             service.DashboardSnapshot
	hasSuccessfulRefresh bool
	refreshing           bool
	refreshErr           error
	selected             int
	help                 bool
	width                int
	height               int
	detail               *inspection
}

type inspection struct {
	name    string
	loading bool
	loaded  bool
	err     error
	cancel  context.CancelFunc
	body    viewport.Model
}

type refreshResult struct {
	snapshot service.DashboardSnapshot
	err      error
}

type inspectionResult struct {
	target *inspection
	text   string
	err    error
}

func newDashboard(ctx context.Context, query dashboardQuery) *dashboard {
	return &dashboard{
		ctx: ctx, query: query, snapshot: query.Configured(),
		refreshing: true, width: 80, height: 24,
	}
}

func (m *dashboard) Init() tea.Cmd {
	return m.startRefresh()
}

func (m *dashboard) startRefresh() tea.Cmd {
	m.refreshing = true
	ctx, query := m.ctx, m.query
	return func() tea.Msg {
		snapshot, err := query.Refresh(ctx)
		return refreshResult{snapshot: snapshot, err: err}
	}
}

func (m *dashboard) startInspection() tea.Cmd {
	target := m.detail
	if target == nil || target.loading {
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

func (m *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 && msg.Height > 0 {
			m.width, m.height = msg.Width, msg.Height
		}
	case refreshResult:
		m.refreshing, m.refreshErr = false, msg.err
		// Partial observations are useful until the first successful refresh.
		if msg.err == nil || !m.hasSuccessfulRefresh {
			m.snapshot = msg.snapshot
			m.hasSuccessfulRefresh = msg.err == nil
		}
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
	}
	return m, nil
}

func (m *dashboard) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	switch key {
	case "q", "ctrl+c":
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
		if m.detail != nil {
			m.detail.cancel()
			m.detail = nil
		}
		m.help = false
		return nil
	}

	if detail := m.detail; detail != nil {
		m.sizeInspectionViewport(&detail.body, m.detailHeader(detail), m.footer())
		var cmd tea.Cmd
		detail.body, cmd = detail.body.Update(msg)
		return cmd
	}
	if len(m.snapshot.Services) == 0 {
		return nil
	}
	switch key {
	case "up", "k":
		m.selected = max(0, m.selected-1)
	case "down", "j":
		m.selected = min(len(m.snapshot.Services)-1, m.selected+1)
	case "enter":
		body := viewport.New()
		body.SoftWrap = true
		m.detail = &inspection{name: m.snapshot.Services[m.selected].Name, body: body}
		return m.startInspection()
	}
	return nil
}

func (m *dashboard) View() tea.View {
	var content string
	if m.detail == nil {
		content = m.servicesView()
	} else {
		detail := m.detail
		header, footer := m.detailHeader(detail), m.footer()
		body := detail.body
		m.sizeInspectionViewport(&body, header, footer)
		content = header + "\n" + body.View() + "\n" + footer
	}
	view := tea.NewView(lipgloss.NewStyle().MaxWidth(m.width).MaxHeight(m.height).Render(content))
	view.AltScreen = true
	return view
}

func (m *dashboard) servicesView() string {
	title := lipgloss.NewStyle().Bold(true)
	header := title.Render("Pod "+m.snapshot.PodName) + "  " + terminalText(m.snapshot.PodStatus)
	if status := requestStatus(m.refreshing, m.hasSuccessfulRefresh, m.refreshErr); status != "" {
		header += "\n" + status
	}
	header += "\n\n" + title.Render("Services") + "\n"
	footer := m.footer()
	if len(m.snapshot.Services) == 0 {
		return header + "No configured Services\n\n" + footer
	}

	height := max(1, m.height-lipgloss.Height(header)-lipgloss.Height(footer)-1)
	start := min(max(0, m.selected-height+1), max(0, len(m.snapshot.Services)-height))
	var rows strings.Builder
	for i := start; i < min(len(m.snapshot.Services), start+height); i++ {
		entry := m.snapshot.Services[i]
		row := entry.Name + "  " + terminalText(entry.Status)
		if i == m.selected {
			rows.WriteString(title.Render("> "+row) + "\n")
		} else {
			rows.WriteString("  " + row + "\n")
		}
	}
	return header + rows.String() + "\n" + footer
}

func (m *dashboard) detailHeader(detail *inspection) string {
	header := lipgloss.NewStyle().Bold(true).Render("Inspect " + detail.name)
	if status := requestStatus(detail.loading, detail.loaded, detail.err); status != "" {
		header += "\n" + status
	}
	return header
}

func (m *dashboard) sizeInspectionViewport(body *viewport.Model, header, footer string) {
	body.SetWidth(m.width)
	body.SetHeight(max(1, m.height-lipgloss.Height(header)-lipgloss.Height(footer)))
}

func (m *dashboard) footer() string {
	if m.help {
		if m.detail != nil {
			return "↑/↓ or j/k Scroll · PgUp/PgDn Page\nEsc Services · r Refresh · ? Hide help · q or Ctrl+C Quit"
		}
		return "↑/↓ or j/k Select · Enter Inspect\nr Refresh · ? Hide help · q or Ctrl+C Quit"
	}
	if m.detail != nil {
		return "Esc Services · ? Help · q Quit"
	}
	return "? Help · q Quit"
}

func requestStatus(loading, previous bool, err error) string {
	switch {
	case loading && previous:
		return "Refreshing… showing stale data"
	case loading:
		return "Loading…"
	case err != nil:
		message := "Error: " + terminalText(strings.Join(strings.Fields(err.Error()), " "))
		if previous {
			message = "Showing stale data. " + message
		}
		return message
	default:
		return ""
	}
}

func terminalText(text string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}
