package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// These scenarios navigate by fixed row offsets while workers change state.
// The flat layout preserves admission order throughout the interaction.
func useFlatWorkerList(h *harness) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.stateDir, "settings.json"), []byte(`{"flat_worker_list":true,"context_warning_threshold":80}`), 0600); err != nil {
		h.t.Fatal(err)
	}
}

func TestConversationSectionsThroughCLIAndTerminal(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	for _, label := range []string{"project-one", "project-two"} {
		dir := filepath.Join(filepath.Dir(h.repo), label)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		cmd := h.command("start", "--repo", h.repo, "--task", "Inspect this checkout", "--name", label+"-worker", "--run", "Night run")
		cmd.Dir = dir
		cmd.Env = append(cmd.Env, "CLAUDE_CODE_SESSION_ID="+label)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("start: %v: %s", err, output)
		}
		var receipt testReceipt
		if err := json.Unmarshal(output, &receipt); err != nil {
			t.Fatal(err)
		}
		if r := cliJSON[testRequest](h, "wait", receipt.RequestID); r.Status != "completed" {
			t.Fatal(r.Status)
		}
	}

	terminal := openTerminal(h)
	ctx, cancel := context.WithTimeout(h.context, 15*time.Second)
	defer cancel()
	terminal.expect(ctx, t, "▾ project-one")
	terminal.expect(ctx, t, "▾ project-two")
	terminal.typeKeys(t, "\x07")
	terminal.expect(ctx, t, "▸ project-one")
	cycle := func(text string) {
		t.Helper()
		offset := len(terminal.contents())
		terminal.typeKeys(t, "\x1bOQ")
		terminal.expectAfter(ctx, t, offset, text)
	}
	cycle("▾ Night run")
	terminal.expect(ctx, t, "project-two-worker")
	cycle("Needs you")
	cycle("project-one-worker")
	cycle("▸ project-one")
}
