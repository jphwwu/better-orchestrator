package worker

import (
	"context"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// SimulatorTestsPath is where a repository lists the simulator tests a Codex
// writer started with --simulator-tests may run through the service.
const SimulatorTestsPath = ".better-orchestrator/simulator-tests"

// SimulatorTests is a repository's list of simulator tests as committed in a
// writing worker's base commit. Only a commit that exists before the request
// can change it, so it needs no confirmation in the TUI (docs/decisions.md,
// Q10).
type SimulatorTests struct {
	Patterns []sandbox.Pattern
	// Ignored names each line the rules refuse, with the reason.
	Ignored []string
	// Unreadable says why the list could not be read, if it could not.
	Unreadable string
}

// CommittedSimulatorTests reads the simulator tests from the commit a
// writing worker's worktree was created from. The worker's own edits to the
// file never count; a symbolic link in its place is refused.
func CommittedSimulatorTests(ctx context.Context, checkout, commit string) (SimulatorTests, error) {
	data, err := committedFile(ctx, checkout, commit, SimulatorTestsPath, maxTrustedCommands)
	if err != nil {
		return SimulatorTests{}, fmt.Errorf("%s: %w", SimulatorTestsPath, err)
	}

	var list SimulatorTests
	for number, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pattern, err := sandbox.ParseSimulatorTestPattern(line)
		if err != nil {
			list.Ignored = append(list.Ignored, fmt.Sprintf("line %d: %s: %v", number+1, line, err))
			continue
		}
		list.Patterns = append(list.Patterns, pattern)
	}
	return list, nil
}

// Covers returns the pattern of the list that covers the invocation.
func (l SimulatorTests) Covers(invocation sandbox.Invocation) (sandbox.Pattern, bool) {
	for _, pattern := range l.Patterns {
		if pattern.Matches(invocation) {
			return pattern, true
		}
	}
	return sandbox.Pattern{}, false
}
