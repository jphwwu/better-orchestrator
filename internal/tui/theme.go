package tui

import (
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type theme struct {
	id      local.TUITheme
	name    string
	palette palette

	text, muted, bold, accent, border, active               lipgloss.Style
	failure, warning, success, bar, brand, tab, selectedTab lipgloss.Style
	key, keyLabel, allow, deny, cursor, code                lipgloss.Style
}

func newTheme(id local.TUITheme, name string, colors palette) theme {
	style := lipgloss.NewStyle()
	badge := func(background lipgloss.TerminalColor) lipgloss.Style {
		return style.Background(background).Foreground(colors.ink).Bold(true)
	}

	return theme{
		id: id, name: name, palette: colors,
		text:        style.Foreground(colors.text),
		muted:       style.Foreground(colors.muted),
		bold:        style.Foreground(colors.text).Bold(true),
		accent:      style.Foreground(colors.accent).Bold(true),
		border:      style.Foreground(colors.border),
		active:      style.Foreground(colors.accent),
		failure:     style.Foreground(colors.failure),
		warning:     style.Foreground(colors.warning).Bold(true),
		success:     style.Foreground(colors.success),
		bar:         style.Background(colors.bar).Foreground(colors.text),
		brand:       badge(colors.accent),
		tab:         style.Background(colors.tab).Foreground(colors.muted),
		selectedTab: badge(colors.selection),
		key:         style.Background(colors.tab).Foreground(colors.accent).Bold(true),
		keyLabel:    style.Background(colors.bar).Foreground(colors.muted),
		allow:       badge(colors.success),
		deny:        badge(colors.failure),
		cursor:      style.Background(colors.cursor).Foreground(colors.base),
		code:        style.Foreground(colors.code),
	}
}

func (m model) theme() *theme {
	if m.settingsDialog != nil {
		return &themes[m.settingsDialog.themeIndex]
	}
	if m.settings != nil {
		return &themes[themeIndex(m.settings.Theme)]
	}

	return &themes[0]
}

func themeIndex(id local.TUITheme) int {
	for i := range themes {
		if themes[i].id == id {
			return i
		}
	}

	return 0
}

func (s *theme) statusColor(status string) lipgloss.TerminalColor {
	switch status {
	case "ready", "completed", "allowed":
		return s.palette.success
	case "working", "running", "inProgress":
		return s.palette.running
	case "awaiting approval", "awaiting answer", "pending":
		return s.palette.warning
	case "failed", "denied", "declined":
		return s.palette.failure
	case "canceling", "canceled", "interrupted", "closing":
		return s.palette.interrupted
	default:
		return s.palette.muted
	}
}

func statusGlyph(status string) string {
	switch status {
	case "ready", "completed":
		return "●"
	case "working", "running", "inProgress":
		return "●"
	case "awaiting approval", "pending":
		return "◆"
	case "awaiting answer":
		return "?"
	case "failed":
		return "✕"
	default:
		return "○"
	}
}

func (s *theme) styledStatus(status string) string {
	return lipgloss.NewStyle().Foreground(s.statusColor(status)).Render(statusGlyph(status) + " " + status)
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func spinner() string {
	return spinnerFrames[int(time.Now().UnixMilli()/100)%len(spinnerFrames)]
}

// fit truncates a styled line to width and pads it with spaces.
func fit(line string, width int) string {
	if width <= 0 {
		return ""
	}
	line = ansi.Truncate(line, width, "…")
	if gap := width - lipgloss.Width(line); gap > 0 {
		line += strings.Repeat(" ", gap)
	}
	return line
}

// separator is a body line that box draws as a horizontal divider.
const separator = "\x00separator"

// box draws a rounded frame of exactly width × height cells. The title sits
// in the top border. Body lines are clipped and padded to the inner width,
// leaving one column of padding on each side.
func (s *theme) box(title string, body []string, width, height int, active bool) []string {
	if width < 4 || height < 2 {
		return nil
	}

	if title == "" {
		return s.framed("", body, width, height, active)
	}

	titleStyle := s.muted.Bold(true)
	if active {
		titleStyle = s.accent
	}

	label := ansi.Truncate(" "+title+" ", max(0, width-4), "…")
	return s.framed(titleStyle.Render(label), body, width, height, active)
}

// framed is box with a title that the caller has already styled, so that the
// title can carry several colors. The styled title must fit between the
// corners: at most width-4 cells, which leaves the padding to the caller.
func (s *theme) framed(styledTitle string, body []string, width, height int, active bool) []string {
	if width < 4 || height < 2 {
		return nil
	}
	border := s.border
	if active {
		border = s.active
	}

	inner := width - 2
	top := border.Render(strings.Repeat("─", inner))
	if styledTitle != "" {
		styledTitle = ansi.Truncate(styledTitle, max(0, inner-2), "…")
		top = border.Render("─") + styledTitle + border.Render(strings.Repeat("─", max(0, inner-1-lipgloss.Width(styledTitle))))
	}
	lines := []string{border.Render("╭") + top + border.Render("╮")}
	for row := range height - 2 {
		if row < len(body) && body[row] == separator {
			lines = append(lines, border.Render("├"+strings.Repeat("─", inner)+"┤"))
			continue
		}
		content := ""
		if row < len(body) {
			content = body[row]
		}
		lines = append(lines, border.Render("│")+" "+fit(content, inner-2)+" "+border.Render("│"))
	}
	return append(lines, border.Render("╰"+strings.Repeat("─", inner)+"╯"))
}

// joinColumns places blocks of equal height side by side.
func joinColumns(left, right []string) []string {
	lines := make([]string, max(len(left), len(right)))
	for index := range lines {
		if index < len(left) {
			lines[index] = left[index]
		}
		if index < len(right) {
			lines[index] += right[index]
		}
	}
	return lines
}

// paintBase supplies the selected theme's default foreground and background, so the interface
// keeps its look in any terminal theme. Set BETTER_ORCHESTRATOR_BACKGROUND to
// "terminal" to keep the terminal's own background.
func (s *theme) paintBase(line string, width int) string {
	if os.Getenv("BETTER_ORCHESTRATOR_BACKGROUND") == "terminal" {
		return line
	}
	sample := lipgloss.NewStyle().Foreground(s.palette.text).Background(s.palette.base).Render("x")
	prefix, _, found := strings.Cut(sample, "x")
	if !found || prefix == "" {
		return line
	}
	if gap := width - lipgloss.Width(line); gap > 0 {
		line += strings.Repeat(" ", gap)
	}
	return prefix + strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+prefix) + "\x1b[0m"
}
