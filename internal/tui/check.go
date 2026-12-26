package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// checkLines describes a request's check: its status and each command that
// ran, with the output of a command that did not pass.
func checkLines(check *core.CheckRun) []string {
	if check == nil {
		return nil
	}

	lines := []string{"Check · " + check.Status}
	if check.Error != "" {
		lines = append(lines, check.Error)
	}
	for _, command := range check.Commands {
		duration := (time.Duration(command.DurationMS) * time.Millisecond).Round(100 * time.Millisecond)
		glyph := "✓"
		if command.Failed() {
			glyph = "✕"
		}

		lines = append(lines, fmt.Sprintf("%s %s · %s · %s", glyph, oneLine(command.Command), command.Outcome(), duration))
		if command.Failed() {
			output := strings.Split(command.Output, "\n")
			for len(output) > 0 {
				switch strings.TrimSpace(output[0]) {
				case "", "[stdout]", "[stderr]":
					output = output[1:]
					continue
				}
				break
			}
			lines = append(lines, output...)
			for _, denial := range command.Denials {
				lines = append(lines, "Denied · "+denial)
			}
		}
	}

	if len(check.ChangedPaths) > 0 {
		lines = append(lines, "✕ "+check.ChangedSummary())
	}

	return lines
}
