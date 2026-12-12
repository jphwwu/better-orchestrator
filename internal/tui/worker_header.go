package tui

import (
	"math"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const meterCells = 6

// headerLevel says how much of the conversation header fits. The header
// drops its parts in a fixed order, one level at a time, and keeps the
// context meter longest.
type headerLevel int

const (
	headerFull        headerLevel = iota
	headerNoReadPaths             // drops the count of the read paths
	headerNoTime                  // drops the elapsed time of the running request
	headerNoRole                  // drops the role
	headerNoEffort                // drops the reasoning effort
	headerNoVersion               // drops an appended model version
	headerNoModel                 // drops the model, leaving the name and the meter
	headerShortMeter              // writes the meter as a percentage without its bar
)

// conversationHeader is the one line in the top border of the conversation:
// name, role, model, reasoning effort, the count of the read paths, the
// context meter and, while a request runs, its elapsed time. The result is
// at most room cells wide, and room includes the space on both sides.
func (m model) conversationHeader(worker core.Worker, room int) string {
	s := m.theme()
	if room < 3 {
		return ""
	}

	name := oneLine(worker.DisplayName())
	meter, warned := m.contextMeter(worker)
	model, effort := headerModel(worker)
	elapsed, running := m.requestElapsed(worker)

	sep := s.border.Render(" · ")
	for level := headerFull; level <= headerShortMeter; level++ {
		parts := []string{s.bold.Render(name)}
		if level < headerNoRole && worker.Role != "" {
			parts = append(parts, s.muted.Render(oneLine(worker.Role)))
		}
		if label := headerModelLabel(model, effort, level); label != "" {
			parts = append(parts, s.muted.Render(label))
		}
		if level < headerNoReadPaths && len(worker.ReadPaths) != 0 {
			parts = append(parts, s.muted.Render(readPathsLabel(len(worker.ReadPaths))))
		}
		if meter != nil {
			parts = append(parts, s.styledMeter(*meter, warned, level >= headerShortMeter))
		}
		if running && level < headerNoTime {
			parts = append(parts, s.muted.Render(formatElapsed(elapsed)))
		}

		line := strings.Join(parts, sep)
		if lipgloss.Width(line) <= room-2 {
			return " " + line + " "
		}
	}

	// Even the name and the percentage do not fit. The name shrinks before the
	// meter goes, because the meter is what the user watches.
	if meter != nil {
		tail := sep + s.styledMeter(*meter, warned, true)
		if left := room - 2 - lipgloss.Width(tail); left >= 4 {
			return " " + s.bold.Render(ansi.Truncate(name, left, "…")) + tail + " "
		}
	}

	return " " + s.bold.Render(ansi.Truncate(name, room-2, "…")) + " "
}

// readPathsLabel counts the directories outside the repository the worker
// may read; the detail view names them.
func readPathsLabel(count int) string {
	if count == 1 {
		return "reads 1 path"
	}
	return "reads " + strconv.Itoa(count) + " paths"
}

// headerModel is the short model name and the reasoning effort the header
// shows. Without either, the model reads as the default.
func headerModel(worker core.Worker) (name rowPart, effort string) {
	name = shortModelName(worker)
	effort = oneLine(effectiveWorkerEffort(worker))
	if (worker.Runtime == core.RuntimeOpenCode || worker.Runtime == core.RuntimeClaudeCode) && worker.Profile == "" {
		effort = ""
	}
	if name.text == "" && effort == "" {
		name.text = defaultModelSetting
	}

	return name, effort
}

func headerModelLabel(model rowPart, effort string, level headerLevel) string {
	if level >= headerNoModel {
		return ""
	}
	if level >= headerNoEffort {
		effort = ""
	}

	name := model.text
	if level >= headerNoVersion && model.withoutVersion != "" {
		name = model.withoutVersion
	}
	return strings.TrimSpace(name + " " + effort)
}

// contextMeter is the context usage of the worker, and whether it crossed the
// warning threshold of the preferences.
func (m model) contextMeter(worker core.Worker) (*float64, bool) {
	if worker.Usage == nil || worker.Usage.ContextPercent == nil {
		return nil, false
	}

	percent := *worker.Usage.ContextPercent
	threshold := m.contextWarningThreshold()
	return &percent, threshold > 0 && percent >= float64(threshold)
}

// styledMeter writes "▓▓░░░░ 5%". A warned meter starts with "!" and uses the
// warning color, so the warning shows without color too.
func (s *theme) styledMeter(percent float64, warned, short bool) string {
	label := contextPercentLabel(percent)
	style, fill := s.muted, s.active
	warning := ""
	if warned {
		style, fill = s.warning, s.warning
		warning = style.Render("!") + " "
	}
	if short {
		return warning + style.Render(label)
	}

	filled := int(math.Round(float64(meterCells) * min(max(percent, 0), 100) / 100))
	if percent > 0 {
		// A started context never reads as empty.
		filled = max(filled, 1)
	}

	bar := fill.Render(strings.Repeat("▓", filled)) + s.border.Render(strings.Repeat("░", meterCells-filled))
	return warning + bar + " " + style.Render(label)
}
