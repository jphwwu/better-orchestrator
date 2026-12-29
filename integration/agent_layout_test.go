package integration

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// Exercise the conversation list with a draft while switching layouts.
// The six agents belong to three conversations in one checkout.
func TestSixWorkersKeepTheirConversationAndDraftAcrossLayouts(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_REPO", "")
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "")
	h := newSessionFixtureWithHandler(t, nil)
	var ids []testReceipt
	var labels []string
	for _, group := range []struct {
		owner *harness
		label string
		names []string
	}{
		{inClaudeConversation(h, deliveryOwnerSession), "Golf", []string{"Scorecard", "Handicap"}},
		{inCodexThread(h, "plan-thread"), "Planner", []string{"Calendar", "Imports"}},
		{inClaudeConversation(h, deliveryOtherSession), "Release", []string{"Keys", "Filters"}},
	} {
		labels = append(labels, group.label)
		for _, name := range group.names {
			receipt := cliJSON[testReceipt](group.owner, "start", "--repo", h.repo, "--task", independent, "--conversation-label", group.label, "--name", name)
			ids = append(ids, receipt)
			labels = append(labels, name)
		}
	}
	for _, receipt := range ids {
		waitForDeliveryWorkerReady(h, receipt.WorkerID)
	}
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		columns, rows := size[0], size[1]
		t.Run(fmt.Sprintf("%dx%d", columns, rows), func(t *testing.T) {
			terminal := openTerminalAt(h, uint16(rows), uint16(columns))
			show := func(title string, texts ...string) string {
				t.Helper()
				screen := terminal.expectScreen(t, rows, columns, title, screenHas(texts...))
				saveScreenshot(t, columns, title, screen)
				return screen
			}
			show("conversation groups", labels...)
			const draft = "Keep this draft"
			terminal.typeKeys(t, draft)
			show("draft in chat", draft)
			terminal.typeKeys(t, "\x1bv")
			screen := show("full-width compact list", append(labels, "chat")...)
			if strings.Contains(screen, draft) {
				t.Fatalf("compact list exposed an unsent draft:\n%s", screen)
			}
			terminal.typeKeys(t, "\x1bv")
			show("return to chat", append(labels, draft)...)
			terminal.detach(h.context, t)
		})
	}
	workers := cliJSON[core.WorkerList](h, "list", "--all").Workers
	if len(workers) != 6 {
		t.Fatalf("got %d workers, want 6", len(workers))
	}
	for _, w := range workers {
		if len(w.RequestIDs) != 1 {
			t.Fatalf("switching layouts changed requests for %s: %v", w.ID, w.RequestIDs)
		}
	}
}
