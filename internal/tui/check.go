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
	for i, command := range check.Commands {
		if command.Case != nil && (i == 0 || check.Commands[i-1].Case == nil) {
			lines = append(lines, "Fresh checkout · required cases")
		}
		duration := (time.Duration(command.DurationMS) * time.Millisecond).Round(100 * time.Millisecond)
		glyph := "✓"
		if command.Failed() {
			glyph = "✕"
		}

		lines = append(lines, fmt.Sprintf("%s %s · %s · %s", glyph, oneLine(command.Command), command.Outcome(), duration))
		if command.Failed() {
			output := strings.Split(command.Output, "\n")
			// Keep the stream label next to the first diagnostic.
			if len(output) > 1 && (output[0] == "[stdout]" || output[0] == "[stderr]") {
				label := output[0]
				output = output[1:]
				for len(output) > 1 && strings.TrimSpace(output[0]) == "" {
					output = output[1:]
				}
				output[0] = label + " " + output[0]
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
