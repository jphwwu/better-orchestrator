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

// Lead with a recognizable diagnostic. If there is none, prefer the
// first stderr line to ordinary build progress. Keep the remaining output.
func checkOutputLines(output string) []string {
	lines := strings.Split(output, "\n")
	stream, first, fallback := "", -1, -1
	label, fallbackLabel := "", ""
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		switch line {
		case "[stdout]", "[stderr]":
			stream = line
			continue
		case "":
			continue
		}
		if fallback < 0 || stream == "[stderr]" && fallbackLabel != stream {
			fallback, fallbackLabel = i, stream
		}
		if core.IsDiagnosticLine(line) {
			first, label = i, stream
			break
		}
	}
	if first < 0 {
		first, label = fallback, fallbackLabel
	}
	if first < 0 {
		return nil
	}
	diagnostic := lines[first]
	if label != "" {
		diagnostic = label + " " + diagnostic
	}
	// A stream label and leading whitespace belong to its first line.
	before := lines[:first]
	for len(before) > 0 && strings.TrimSpace(before[len(before)-1]) == "" {
		before = before[:len(before)-1]
	}
	if len(before) > 0 && before[len(before)-1] == label {
		before = before[:len(before)-1]
	}
	result := []string{diagnostic}
	result = append(result, before...)
	return append(result, lines[first+1:]...)
}
