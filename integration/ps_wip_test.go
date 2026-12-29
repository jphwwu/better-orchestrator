package integration

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestPSAndWorkerCardShowTheRecordedWIPOfAFailedWriter(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_REPO", "")
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name, commit, initial string
	}{
		{"new file", "auto", ""},
		{"tracked edit", "auto", "initial\n"},
		{"commit never", "never", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSessionFixture(t)
			gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
			gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
			gitInCheckout(h, h.repo, "config", "commit.gpgsign", "false")
			gitInCheckout(h, h.repo, "config", "core.hooksPath", "/dev/null")
			if tc.initial != "" {
				writeTestFile(t, filepath.Join(h.repo, psRetryFile), tc.initial)
				gitInCheckout(h, h.repo, "add", psRetryFile)
			}
			base := commitInitialFile(h)
			owner := inClaudeConversation(h, deliveryOwnerSession)
			first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing",
				"--name", "wip-writer", "--commit", tc.commit, "--task", psRetryTask)
			waitForDeliveryWorkerReady(owner, first.WorkerID)
			wait := func() core.CoordinatorRequest {
				return cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
			}
			failure := wait()
			if failure.Status != "failed" || failure.AckID == "" || failure.ResultRead ||
				failure.Commits == nil || *failure.Commits != 0 || !strings.Contains(failure.Error, "Intentional overview fixture failure") {
				t.Fatalf("failed writer outcome: %+v", failure)
			}
			tree := waitForWritingCheckout(h, first.WorkerID)
			if got := readFile(t, filepath.Join(tree.Path, psRetryFile)); got != tc.initial+"attempt\n" {
				t.Fatalf("fixture wrote %q", got)
			}
			head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")
			dirty := gitInCheckout(h, tree.Path, "status", "--porcelain")
			saved := tc.commit == "auto"
			if saved {
				if failure.WIPCommit != head || head == base || dirty != "" ||
					gitInCheckout(h, tree.Path, "rev-parse", "HEAD^") != base ||
					gitInCheckout(h, tree.Path, "diff", "--name-only", base, head) != psRetryFile {
					t.Fatalf("WIP = %q, HEAD = %q, status = %q", failure.WIPCommit, head, dirty)
				}
			} else if failure.WIPCommit != "" || head != base || dirty != "?? "+psRetryFile {
				t.Fatalf("commit never: WIP = %q, HEAD = %q, status = %q", failure.WIPCommit, head, dirty)
			}

			inspectPS := func(state string, wantWIP bool) {
				t.Helper()
				out, stderr, err := cliOutput(owner, "ps", "--mine")
				if err != nil || stderr != "" || !strings.Contains(out, state) ||
					strings.Contains(out, "WIP saved") != wantWIP || strings.Contains(out, "no commit") {
					t.Fatalf("ps: %v, %q\n%s", err, stderr, out)
				}
				for line := range strings.SplitSeq(out, "\n") {
					if lipgloss.Width(line) > 100 || strings.Contains(line, "\x1b") {
						t.Fatalf("wide or colored row: %q", line)
					}
				}
			}
			inspectPS("✕ failed", saved)
			h.crash()
			h.startService()
			inspectPS("✕ failed", saved)

			status := func() core.CoordinatorRequest {
				got := cliJSON[core.CoordinatorRequest](owner, "status", first.RequestID)
				if got.Status != "failed" || got.ResultRead || got.AckID != "" || got.WIPCommit != failure.WIPCommit ||
					got.Commits == nil || *got.Commits != 0 {
					t.Fatalf("failed writer status: %+v", got)
				}
				return got
			}
			if recovery := status().WorktreeRecovery; saved &&
				(recovery == nil || recovery.Head != head || recovery.WIPCommit != head || recovery.WIPState != "at_head" || recovery.WIPEvidence != "verified") {
				t.Fatalf("saved WIP at HEAD: %+v", recovery)
			}
			const rows, columns = 48, 100
			terminal := openTerminalAt(h, rows, columns)
			wantCard := []string{"✕ wip-writer failed"}
			if saved {
				wantCard = append(wantCard, "WIP saved", "WIP commit "+head[:12]+" saved")
			}
			shown := terminal.expectScreen(t, rows, columns, "the failed worker card and its history", screenHas(wantCard...))
			if strings.Contains(shown, "WIP saved") != saved || strings.Contains(shown, "no commit") {
				t.Fatalf("unexpected worker card:\n%s", shown)
			}
			if saved {
				terminal.expect(h.context, t, "F10 changes")
				terminal.typeKeys(t, "\x1b[21~")
				terminal.expectScreen(t, rows, columns, "F10 shows verified WIP at HEAD",
					screenHas("Current HEAD "+head, "WIP "+head+" · at HEAD", "WIP evidence · verified"))
			}
			terminal.detach(h.context, t)
			if replay := wait(); replay.AckID != failure.AckID || replay.ResultRead || replay.WIPCommit != failure.WIPCommit ||
				gitInCheckout(h, tree.Path, "rev-parse", "HEAD") != head || gitInCheckout(h, tree.Path, "status", "--porcelain") != dirty {
				t.Fatalf("inspection changed the checkout or delivery: %+v", replay)
			}
			if !saved {
				return
			}

			gitInCheckout(h, tree.Path, "commit", "--allow-empty", "-m", "Move HEAD after the recorded result")
			movedHead := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")
			if r := status().WorktreeRecovery; r == nil || r.Head != movedHead || r.WIPCommit != head || r.WIPState != "not_at_head" {
				t.Fatalf("historical WIP after HEAD moved: %+v", r)
			}
			inspectPS("✕ failed · WIP saved", true)

			next := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", greetingFixtureTask)
			done := cliJSON[core.CoordinatorRequest](owner, "wait", next.RequestID)
			if done.Status != "completed" || done.WIPCommit != "" || done.Commits == nil || *done.Commits != 1 ||
				gitInCheckout(h, tree.Path, "rev-parse", "HEAD^") != movedHead {
				t.Fatalf("follow-up worker commit: %+v", done)
			}
			waitForDeliveryWorkerReady(owner, first.WorkerID)
			h.crash()
			h.startService()
			inspectPS("◐ completed", false)
			terminal = openTerminalAt(h, rows, columns)
			shown = terminal.expectScreen(t, rows, columns, "completed card with the old failure in history",
				screenHas("◐ wip-writer completed", "1 older failure", "WIP commit "+head[:12]+" saved"))
			if strings.Contains(shown, "WIP saved") {
				t.Fatalf("completed card shows the previous request's WIP:\n%s", shown)
			}
			terminal.detach(h.context, t)
			if r := wait(); r.AckID != failure.AckID || r.ResultRead || r.WIPCommit != head {
				t.Fatalf("follow-up changed the old result or its delivery: %+v", r)
			}
		})
	}
}
