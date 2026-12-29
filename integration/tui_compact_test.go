package integration

import (
	"context"
	"strings"
	"testing"
)

func TestCompactChatSwitchInNarrowPTY(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), eventDeadline)
	defer cancel()
	h := &harness{t: t, context: ctx, binary: suiteBinary}
	const rows, columns = 14, 60
	terminal := openTerminalWith(h, rows, columns, "demo")
	chat := func(text string) func(string) bool {
		return func(screen string) bool {
			return strings.Contains(screen, "› "+text) && !strings.Contains(screen, "Compact ·")
		}
	}
	terminal.expectScreen(t, rows, columns, "chat input", screenHas("Message this worker"))
	terminal.typeKeys(t, "First draft")
	terminal.expectScreen(t, rows, columns, "first draft in chat", chat("First draft"))

	terminal.typeKeys(t, "\x1bv") // Alt+V
	terminal.expectScreen(t, rows, columns, "compact list", func(screen string) bool {
		return strings.Contains(screen, "Compact ·") && !strings.Contains(screen, "First draft")
	})
	terminal.typeKeys(t, "\x1b[21~") // F10
	terminal.expectScreen(t, rows, columns, "selected worktree changes", screenHas("Worktree changes · Quick start"))
	terminal.typeKeys(t, "\x1b")
	terminal.expectScreen(t, rows, columns, "return to compact", screenHas("Compact ·"))

	terminal.typeKeys(t, "\x1bOR") // F3
	terminal.expectScreen(t, rows, columns, "worker question", screenHas("Worker question · Test scan"))
	terminal.typeKeys(t, "\x1b")
	terminal.expectScreen(t, rows, columns, "return from worker question", screenHas("Compact ·"))
	terminal.typeKeys(t, "\x1bv")
	terminal.expectScreen(t, rows, columns, "selected conversation after switching back",
		screenHas("Test scan", "Message this worker"))
	// At 60 × 14 the question and its status can fill the three visible
	// history rows. Scroll to the original prompt without resizing.
	terminal.typeKeys(t, strings.Repeat("\x15", 10)) // Ctrl+U
	terminal.expectScreen(t, rows, columns, "the selected worker's full task and message input",
		screenHas("Review the Quick Start examples for clarity.", "Message this worker"))
	terminal.typeKeys(t, "Second draft")
	terminal.expectScreen(t, rows, columns, "second draft in chat", chat("Second draft"))

	terminal.typeKeys(t, "\x1bv")
	terminal.expectScreen(t, rows, columns, "compact before changing selection", screenHas("Compact ·"))
	terminal.typeKeys(t, "\x1b[A\x1bv") // Up, then Alt+V
	terminal.expectScreen(t, rows, columns, "original worker's draft in chat", chat("First draft"))
	terminal.detach(ctx, t)
}
