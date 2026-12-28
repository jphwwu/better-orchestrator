package integration

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func guideExample(t *testing.T, heading string) (string, string) {
	t.Helper()
	guide := readFile(t, "../docs/getting-started.md")
	_, section, found := strings.Cut(guide, heading)
	prompt, example, fenced := strings.Cut(section, "```sh\n")
	command, _, closed := strings.Cut(example, "\n```")
	if !found || !fenced || !closed {
		t.Fatalf("missing shell example under %q", heading)
	}
	return prompt, command
}

func buildQuickStartAdapter(t *testing.T, adapter string) {
	t.Helper()
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", adapter, "testdata/quick_start_adapter.go").CombinedOutput(); err != nil {
		t.Fatalf("build local adapter: %v\n%s", err, output)
	}
}

func TestGettingStartedQuickStart(t *testing.T) {
	prompt, command := guideExample(t, "## 2. Start a worker")
	const check = "grep -Fxq '## Quick Start' README.md"
	const task = "Add a Quick Start section to README.md. Ask which example command to show, then commit your changes."
	const example = `"$BO_BIN" start --runtime codex --role writing --repo "$HOME/src/acme-api" --name "Quick start" \
  --check "` + check + `" \
  --task "` + task + `"`
	if !strings.Contains(prompt, "`"+check+"`") || command != example {
		t.Fatal("the guide must show the tested start command and configure the same check in the coordinator prompt")
	}

	adapter := filepath.Join(t.TempDir(), "codex")
	buildQuickStartAdapter(t, adapter)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", adapter)
	for _, tc := range []struct {
		name, status, acceptance string
		ready                    bool
	}{
		{"heading", "passed", "ready for manual decision", true},
		{"missing heading", "failed", "blocked", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := inCodexThread(newHarness(t, http.NotFoundHandler()), deliveryOwnerSession)
			gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
			gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
			writeTestFile(t, filepath.Join(h.repo, "README.md"), "# Acme API\n")
			if !tc.ready {
				writeTestFile(t, filepath.Join(h.repo, "omit-heading"), "")
				gitInCheckout(h, h.repo, "add", "omit-heading")
			}
			gitInCheckout(h, h.repo, "add", "README.md")
			gitInCheckout(h, h.repo, "commit", "-m", "Initial README")

			receipt := cliJSON[testReceipt](h, "start", "--runtime", "codex", "--role", "writing",
				"--repo", h.repo, "--name", "Quick start", "--check", check, "--task", task)
			waiting := cliJSON[core.CoordinatorRequest](h, "wait", receipt.RequestID)
			if !waiting.AwaitingAnswer || len(waiting.Questions) != 1 {
				t.Fatalf("expected a pending question, got %s: %s", waiting.Status, waiting.Error)
			}
			terminal := openTerminalAt(h, 48, 210)
			terminal.expect(h.context, t, "awaiting answer")
			terminal.typeKeys(t, "\x1bOS") // F4
			terminal.expect(h.context, t, "Which example command should the Quick Start show?")
			terminal.typeKeys(t, "\x1b[B\r") // Select make run in both cases.
			terminal.expect(h.context, t, "answered by the user in the TUI")
			done := cliJSON[core.CoordinatorRequest](h, "wait", receipt.RequestID, "--ack", waiting.AckID)
			if done.Status != "completed" || len(done.Questions) != 1 || !slices.Equal(done.Questions[0].Answers["command"], []string{"make run"}) {
				t.Fatalf("request after answer: %+v", done)
			}
			changes := cliJSON[core.RequestChanges](h, "changes", receipt.RequestID, "--patch")
			patch := changes.Worktree.Committed.Patch
			if !strings.Contains(patch, "+Run `make run`.") || strings.Contains(patch, "+## Quick Start") != tc.ready {
				t.Fatalf("unexpected README patch: %s", patch)
			}
			if changes.Check == nil || changes.Check.Status != tc.status || len(changes.Check.Commands) != 1 ||
				changes.Check.Commands[0].Command != check || changes.Acceptance.Ready != tc.ready ||
				changes.Acceptance.CheckMatch != "verified" {
				t.Fatalf("changes: %+v", changes)
			}
			terminal.typeKeys(t, "\x1b[21~") // F10
			terminal.expect(h.context, t, "Acceptance · "+tc.acceptance+" · Request "+receipt.RequestID+" · completed")
			terminal.expect(h.context, t, "Check "+tc.status+" (revision verified)")
			if !tc.ready {
				if !slices.Equal(changes.Acceptance.Blockers, []string{"check failed"}) {
					t.Fatalf("blockers: %v", changes.Acceptance.Blockers)
				}
				terminal.expect(h.context, t, "check failed")
			}
			terminal.detach(h.context, t)
		})
	}
}
