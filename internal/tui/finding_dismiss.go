package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// dismissDialog dismisses one finding of the selected worker's current
// review before a correction round sends it. The reason is the draft.
type dismissDialog struct {
	requestID string
	findings  []core.ReviewFinding
	selected  int
	draft
}

type dismissResult struct {
	dialog *dismissDialog
	err    error
}

type findingDismisser interface {
	DismissFinding(ctx context.Context, input core.DismissFindingInput) (core.FindingDismissal, error)
}

const noFindingToDismiss = "No review finding to dismiss"

// openDismiss opens the dialog on the open findings of the latest review of
// the selected worker. A reviewer's request leads to its writer's panel.
func (m *model) openDismiss() {
	worker := m.data.Workers[m.selected]
	reviewed := core.LatestReviewedRequest(worker.RequestIDs, func(id string) core.Request { return m.data.Requests[id] })
	if review := reviewed.Review; review != nil && review.WriterRequestID != reviewed.RequestID {
		if writer, ok := m.data.Requests[review.WriterRequestID]; ok && writer.Review != nil {
			reviewed = writer
		}
	}

	review := reviewed.Review
	var findings []core.ReviewFinding
	if review != nil {
		findings = slices.DeleteFunc(slices.Clone(review.Findings), func(f core.ReviewFinding) bool {
			_, dismissed := review.Dismissal(f.ID)
			return dismissed || f.ID == ""
		})
	}
	if len(findings) == 0 {
		m.attentionNotice = noFindingToDismiss
		return
	}

	m.dismiss = &dismissDialog{requestID: reviewed.RequestID, findings: findings}
}

func (m model) dismissKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.trigger("quit")
	case tea.KeyEsc:
		return m.trigger("esc")
	case tea.KeyEnter:
		return m.trigger("dismiss-finding-confirm")
	case tea.KeyUp:
		return m.trigger("up")
	case tea.KeyDown:
		return m.trigger("down")
	}

	if !m.dismiss.pending {
		if msg.Type == tea.KeyCtrlU {
			m.dismiss.text, m.dismiss.cursor = nil, 0
		} else {
			if msg.Paste {
				msg.Runes = []rune(ansi.Strip(string(msg.Runes)))
			}
			m.dismiss.editText(msg)
		}
	}

	return m, nil
}

func (m model) updateDismiss(action string) (tea.Model, tea.Cmd) {
	if action == "quit" {
		return m, tea.Quit
	}

	if m.dismiss.pending {
		return m, nil
	}

	dialog := m.dismiss
	switch action {
	case "esc":
		m.dismiss = nil
	case "up":
		dialog.selected = max(0, dialog.selected-1)
	case "down":
		dialog.selected = min(len(dialog.findings)-1, dialog.selected+1)
	case "dismiss-finding-confirm":
		input, err := dialog.input()
		if err != nil {
			dialog.err = err
			return m, nil
		}

		dialog.pending, dialog.err = true, nil
		return m, dismissFinding(m.ctx, m.client, dialog, input)
	}

	return m, nil
}

func (d dismissDialog) input() (core.DismissFindingInput, error) {
	reason := strings.TrimSpace(string(d.text))
	if reason == "" {
		return core.DismissFindingInput{}, errors.New("type why the finding does not apply")
	}
	return core.DismissFindingInput{RequestID: d.requestID, FindingID: d.findings[d.selected].ID, Reason: reason}, nil
}

func dismissFinding(parent context.Context, client findingDismisser, dialog *dismissDialog, input core.DismissFindingInput) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()

		_, err := client.DismissFinding(ctx, input)
		return dismissResult{dialog: dialog, err: err}
	}
}

func (d dismissDialog) lines(s *theme, width int) []string {
	lines := wrapStyled("A correction round sends only findings that are not dismissed.", width, s.muted)
	lines = append(lines, s.muted.Render(fmt.Sprintf("Finding %d of %d · ↑/↓ selects", d.selected+1, len(d.findings))))
	for i, finding := range d.findings {
		location := finding.File
		if finding.Line > 0 {
			location += fmt.Sprintf(":%d", finding.Line)
		}

		marker := "  "
		if i == d.selected {
			marker = "› "
		}
		line := ansi.Truncate(marker+oneLine(strings.TrimSpace(location+" "+finding.Message)), width, "…")
		if i == d.selected {
			line = s.text.Render(line)
		} else {
			line = s.muted.Render(line)
		}
		lines = append(lines, line)
	}

	lines = append(lines, s.muted.Render("Reason"), d.inputText(s, width))
	if d.err != nil {
		lines = append(lines, wrapStyled(clean(d.err.Error()), width, s.failure)...)
	}

	return lines
}
