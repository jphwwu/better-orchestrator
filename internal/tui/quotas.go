package tui

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/quotaview"
)

// quotasLoadTimeout bounds one load of the Quotas view. The service bounds
// each read it starts to 30 seconds; this leaves room for the lock of
// another service that reads at the same time.
const quotasLoadTimeout = 45 * time.Second

// quotasView is the Quotas view: every account quota on one screen.
type quotasView struct {
	report  *core.AccountQuotaReport
	err     error
	loading bool
	offset  int
	load    uint64
}

type quotasLoaded struct {
	view   *quotasView
	load   uint64
	report core.AccountQuotaReport
	err    error
}

// quotaClient answers account_quotas; a *local.Client does.
type quotaClient interface {
	AccountQuotas(context.Context) (core.AccountQuotaReport, error)
}

// quotasClient is the client that answers the view: the shared service's,
// else the current session's. Every service of the state root shows the same
// values.
func (m model) quotasClient() quotaClient {
	if m.quotaReader != nil {
		return m.quotaReader
	}
	for _, tab := range m.sessions {
		if tab.info.ID == local.SharedSessionID && tab.client != nil {
			return tab.client
		}
	}
	if m.client != nil {
		return m.client
	}
	return nil
}

func (m *model) openQuotas() tea.Cmd {
	m.quotas = &quotasView{loading: true}
	return m.loadQuotas()
}

// loadQuotas asks the service. The service reads a source again only when its
// last read is five minutes old, so opening the view often asks no provider.
func (m *model) loadQuotas() tea.Cmd {
	view := m.quotas
	if view == nil {
		return nil
	}
	view.load++
	view.loading = true
	load := view.load
	client := m.quotasClient()
	return func() tea.Msg {
		if client == nil {
			return quotasLoaded{view: view, load: load, err: errors.New("no service to ask: start a session or the shared service")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), quotasLoadTimeout)
		defer cancel()
		report, err := client.AccountQuotas(ctx)
		return quotasLoaded{view: view, load: load, report: report, err: err}
	}
}

func (m *model) finishQuotasLoad(msg quotasLoaded) {
	view := m.quotas
	if view == nil || msg.view != view || msg.load != view.load {
		return
	}
	view.loading, view.err = false, msg.err
	if msg.err == nil {
		report := msg.report
		view.report = &report
	}
}

func (m model) quotasKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	actions := map[string]string{
		"ctrl+a": "quotas", "esc": "esc", "ctrl+c": "quit", "r": "quotas-refresh",
		"up": "up", "down": "down", "pgup": "pgup", "pgdown": "pgdown", "ctrl+u": "pgup", "ctrl+d": "pgdown",
	}
	if msg.Paste {
		return m, nil
	}
	return m.quotasAction(actions[msg.String()])
}

func (m model) quotasAction(action string) (tea.Model, tea.Cmd) {
	switch {
	case action == "quit":
		return m, tea.Quit
	case action == "quotas" || action == "esc":
		m.quotas = nil
	case action == "quotas-refresh":
		cmd := m.loadQuotas()
		return m, cmd
	case action == "up" || action == "down" || action == "pgup" || action == "pgdown":
		step := 1
		if action == "pgup" || action == "pgdown" {
			step = m.quotasHeight()
		}
		if action == "up" || action == "pgup" {
			step = -step
		}
		m.scrollQuotas(step)
	case action == "archive" || action == "inbox" || action == "scope" || action == "attention" || strings.HasPrefix(action, "session:"):
		// Another header button leaves the view for its own.
		m.quotas = nil
		return m.trigger(action)
	}
	return m, nil
}

func (m model) quotasWidth() int {
	return max(1, m.geometry().body.w-4)
}

func (m model) quotasHeight() int {
	return max(1, m.geometry().body.h-2)
}

func (m *model) scrollQuotas(delta int) {
	lines := m.quotasLines()
	m.quotas.offset = min(max(m.quotas.offset+delta, 0), max(0, len(lines)-m.quotasHeight()))
}

func (m model) quotasBody() []string {
	lines := m.quotasLines()
	start := min(m.quotas.offset, max(0, len(lines)-m.quotasHeight()))
	return lines[start:min(len(lines), start+m.quotasHeight())]
}

// quotasLines are all lines of the view: per provider a heading with its
// status, a line per window or balance, and the reasons. A wide terminal
// shows the columns side by side; a narrow one puts the reset, the age and
// the status on a second line.
func (m model) quotasLines() []string {
	view, s, width := m.quotas, m.theme(), m.quotasWidth()
	if view.report == nil {
		switch {
		case view.err != nil:
			return wrapStyled(clean(view.err.Error()), width, s.failure)
		default:
			return []string{s.muted.Render("Reading the quotas… a source read in the last five minutes is not asked again.")}
		}
	}

	now := m.now()
	var lines []string
	if view.loading {
		lines = append(lines, s.muted.Render("Refreshing…"))
	}
	if view.err != nil {
		lines = append(lines, wrapStyled(clean(view.err.Error()), width, s.failure)...)
	}
	groups := quotaview.Groups(*view.report, now, time.Local)
	columns := quotaColumns(groups)
	for index, group := range groups {
		if index > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, s.accent.Render(clean(group.Label))+s.muted.Render(" · ")+m.quotaStatusStyle(group.Status).Render(group.Status))
		for _, row := range group.Rows {
			lines = append(lines, m.quotaRowLines(row, columns, width)...)
		}
		if group.Reason != "" {
			lines = append(lines, wrapIndented(clean(group.Reason), width, "  ", s.muted)...)
		}
	}
	for _, note := range view.report.Notes {
		lines = append(lines, wrapIndented(clean(note), width, "", s.muted)...)
	}
	return lines
}

// quotaColumns are the widths of the name, left and reset columns over every
// row, so the columns line up across the providers.
func quotaColumns(groups []quotaview.Group) [3]int {
	var widths [3]int
	for _, group := range groups {
		for _, row := range group.Rows {
			widths[0] = max(widths[0], ansi.StringWidth(clean(row.Name)))
			widths[1] = max(widths[1], ansi.StringWidth(row.Left))
			widths[2] = max(widths[2], ansi.StringWidth(row.Reset))
		}
	}
	return widths
}

func (m model) quotaRowLines(row quotaview.Row, columns [3]int, width int) []string {
	s := m.theme()
	pad := func(text string, size int) string {
		return text + strings.Repeat(" ", max(0, size-ansi.StringWidth(text)))
	}
	reset := row.Reset
	if reset != "" {
		reset = "resets " + reset
	}
	age := "read " + row.Age + " ago"
	if row.Age == "" {
		age = ""
	}

	var lines []string
	wide := "  " + pad(clean(row.Name), columns[0]) + "  " + pad(row.Left, columns[1]) + "  " + pad(reset, columns[2]+7) + "  " + pad(age, 16) + "  " + row.Status
	if !m.isNarrow() && ansi.StringWidth(wide) <= width {
		lines = append(lines, s.text.Render(strings.TrimRight(wide, " ")))
	} else {
		lines = append(lines, ansi.Truncate(s.text.Render("  "+clean(row.Name)+"  "+row.Left), width, "…"))
		details := strings.Join(nonEmpty(reset, age, row.Status), " · ")
		lines = append(lines, wrapIndented(details, width, "    ", s.muted)...)
	}
	if row.Reason != "" {
		lines = append(lines, wrapIndented(clean(row.Reason), width, "    ", s.muted)...)
	}
	return lines
}

func nonEmpty(values ...string) []string {
	var kept []string
	for _, value := range values {
		if value != "" {
			kept = append(kept, value)
		}
	}
	return kept
}

// wrapIndented wraps text to width behind indent, every line styled. It
// breaks only at spaces, so a command in a reason keeps its options whole; a
// word longer than the line is cut.
func wrapIndented(text string, width int, indent string, style lipgloss.Style) []string {
	room := max(1, width-len(indent))
	var lines []string
	line := ""
	flush := func() {
		lines = append(lines, style.Render(indent+line))
		line = ""
	}
	for _, word := range strings.Fields(text) {
		for ansi.StringWidth(word) > room {
			if line != "" {
				flush()
			}
			line = ansi.Truncate(word, room, "")
			word = strings.TrimPrefix(word, line)
			flush()
		}
		switch {
		case word == "":
		case line == "":
			line = word
		case ansi.StringWidth(line)+1+ansi.StringWidth(word) <= room:
			line += " " + word
		default:
			flush()
			line = word
		}
	}
	if line != "" || len(lines) == 0 {
		flush()
	}
	return lines
}

func (m model) quotaStatusStyle(status string) lipgloss.Style {
	s := m.theme()
	switch status {
	case core.QuotaAvailable:
		return s.text
	case core.QuotaStale:
		return s.warning
	}
	return s.muted
}

// quotasButton opens the Quotas view. In a narrow terminal it is its name
// alone, like the Inbox and archive buttons; the key help names its key.
func (m model) quotasButton() button {
	if m.isNarrow() {
		return button{label: "%", action: "quotas", style: m.theme().tab}
	}
	return button{key: m.keys.ctrl("A"), label: "quotas", action: "quotas", compact: m.width < 100}
}
