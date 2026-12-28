package tui

import (
	"fmt"
	"slices"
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
			lines = append(lines, checkOutputLines(command.Output)...)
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

// checkOutputLines puts the first retained diagnostic next to the failed
// command, ahead of any build progress written to stdout.
func checkOutputLines(output string) []string {
	lines := strings.Split(output, "\n")
	nonBlank := func(line string) bool { return strings.TrimSpace(line) != "" }
	if index := slices.Index(lines, "[stderr]"); index >= 0 {
		if first := slices.IndexFunc(lines[index+1:], nonBlank); first >= 0 {
			stderr := lines[index+1+first:]
			stderr[0] = "[stderr] " + stderr[0]
			return slices.Concat(stderr, lines[:index])
		}
	}
	first := slices.IndexFunc(lines, nonBlank)
	if first < 0 {
		return nil
	}
	lines = lines[first:]
	if lines[0] == "[stdout]" {
		if first := slices.IndexFunc(lines[1:], nonBlank); first >= 0 {
			lines = lines[first+1:]
			lines[0] = "[stdout] " + lines[0]
		}
	}
	return lines
}
