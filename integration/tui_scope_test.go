package integration

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func resolvedRepo(h *harness) string {
	h.t.Helper()
	repo, err := filepath.EvalSymlinks(h.repo)
	if err != nil {
		h.t.Fatal(err)
	}
	return repo
}

func TestStartPrintsTheTUICommandScopedToTheRepository(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))

	started := cliJSON[struct {
		testReceipt
		TUICommand string `json:"tui_command"`
	}](h, "start", "--repo", h.repo, "--task", "Scope the view.")

	if !strings.HasSuffix(started.TUICommand, " tui --repo "+resolvedRepo(h)) {
		t.Fatalf("start printed TUI command %q", started.TUICommand)
	}
	if started.RequestID == "" {
		t.Fatalf("start lost its receipt: %+v", started)
	}
}

func TestSessionInfoTUICommandScopesToTheSessionsRepository(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "")
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectSession(h, "scoped")

	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})

	if want := " tui --session " + info.ID + " --repo " + resolvedRepo(h); !strings.HasSuffix(info.TUICommand, want) {
		t.Fatalf("session_info TUI command = %q, want suffix %q", info.TUICommand, want)
	}
}

func TestTUIRejectsARepositoryThatIsNotAGitCheckout(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	notRepository := t.TempDir()

	output, err := h.command("tui", "--repo", notRepository).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "not a Git repository") {
		t.Errorf("flag: err = %v, output = %q; want a Git repository error", err, output)
	}

	command := h.command("tui")
	command.Env = append(slices.Clone(h.env), "BETTER_ORCHESTRATOR_REPO="+notRepository)
	if output, err = command.CombinedOutput(); err == nil || !strings.Contains(string(output), "not a Git repository") {
		t.Errorf("environment: err = %v, output = %q; want a Git repository error", err, output)
	}
}
