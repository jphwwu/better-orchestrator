package tui

import (
	"strconv"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func reviewOf(t *testing.T, approval core.Approval) model {
	t.Helper()
	m := testModel(140, 40)
	m.data = core.Snapshot{Workers: []core.Worker{{ID: "w", Repository: "/r", Status: "awaiting approval", RequestIDs: []string{"r"}}},
		Requests: map[string]core.Request{"r": {Approvals: []core.Approval{approval}}}}
	next, _ := m.trigger("review")
	m = next.(model)
	if m.review == nil {
		t.Fatal("the review did not open")
	}
	return m
}

func press(m model, key string) model {
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	return next.(model)
}

func TestReviewShowsThePatternAndOffersAllowForThisWorker(t *testing.T) {
	m := reviewOf(t, core.Approval{ID: "approval_1", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "swift test --filter Foo", Cwd: "/r", Purpose: "Run the tests",
			Rights: "Run once", Grant: "swift test *", GrantRights: "Later matching commands run without asking"}})

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{`Pattern "swift test *"`, "Later matching commands run without asking", "w Allow for this worker", "Allow once", "Deny"} {
		if !strings.Contains(text, want) {
			t.Fatalf("review is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Trust repository") {
		t.Fatalf("review offers the repository list without one:\n%s", text)
	}

	if review := press(m, "w").review; !review.submitting || review.decision != "allow-worker" {
		t.Fatalf("w submitted %+v, want allow-worker", review)
	}
}

func TestReviewSaysWhyACommandHasNoPattern(t *testing.T) {
	m := reviewOf(t, core.Approval{ID: "approval_1", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "sh -c 'go test ./...'", Cwd: "/r", Purpose: "Run the tests",
			Rights: "Run once", NoGrant: "sh can reach the network, other folders or other programs and is never allowed for a worker"}})

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"No pattern", "only allow once", "sh can reach the network", "Allow once", "Deny"} {
		if !strings.Contains(text, want) {
			t.Fatalf("review is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Allow for this worker") {
		t.Fatalf("review offers a grant without a pattern:\n%s", text)
	}
	if review := press(m, "w").review; review.submitting {
		t.Fatalf("w submitted %+v without a pattern", review)
	}
}

func TestReviewOffersTheRepositoryListItCovers(t *testing.T) {
	m := reviewOf(t, core.Approval{ID: "approval_1", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "make check", Cwd: "/r", Purpose: "Check", Rights: "Run once",
			Grant: "make check *", GrantRights: "Later matching commands run without asking"},
		TrustedCommands: &core.TrustedCommandsOffer{Repository: "/r", Path: ".better-orchestrator/trusted-commands", Digest: "abc",
			Patterns: []string{"make check *", "swift test *"}, Ignored: []string{"line 3: git is never allowed"}}})

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"Trusted commands", "make check *", "swift test *", "line 3: git is never allowed", "r Trust repository commands",
		"trust these workers' code like your own"} {
		if !strings.Contains(text, want) {
			t.Fatalf("review is missing %q:\n%s", want, text)
		}
	}

	if review := press(m, "r").review; !review.submitting || review.decision != "trust-repository" {
		t.Fatalf("r submitted %+v, want trust-repository", review)
	}
}

func TestConversationShowsCommandGrantResults(t *testing.T) {
	const (
		workerGrant     = "Allowed for this worker until its request ends: `go test *`"
		trustedCommands = "Allowed by the repository's trusted commands (.better-orchestrator/trusted-commands)"
		rerunsInSandbox = "rerun in Codex sandbox"
	)
	cases := []struct {
		name        string
		runtime     core.Runtime
		state       string
		reason      string
		command     string
		result      string
		groupResult string
	}{
		{"Codex worker grant", core.RuntimeCodex, "allowed", workerGrant, "go test -v", "declined", rerunsInSandbox},
		{"Codex trusted commands", core.RuntimeCodex, "allowed", trustedCommands, "go test -v", "declined", rerunsInSandbox},
		{"worker without a recorded runtime", "", "allowed", workerGrant, "go test -v", "declined", rerunsInSandbox},
		{"Codex allow once", core.RuntimeCodex, "allowed", "", "go test -v", "declined", "declined"},
		{"Codex user denial", core.RuntimeCodex, "denied", "", "go test -v", "declined", "declined"},
		{"Codex automatic branch denial", core.RuntimeCodex, "denied", "Stay on the assigned branch", "git switch main", "declined", "declined"},
		{"Codex read without escalation", core.RuntimeCodex, "", "", "cat go.mod", "declined", "declined"},
		{"OpenCode worker grant", core.RuntimeOpenCode, "allowed", workerGrant, "go test -v", "completed", "completed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, width := range []int{120, 80, 50} {
				t.Run(strconv.Itoa(width), func(t *testing.T) {
					m := testModel(width, 30)
					m.data.Workers[0].Runtime = tc.runtime
					m.data.Workers[0].RequestIDs = []string{"r2"}
					request := m.data.Requests["r2"]
					request.ToolGroups = []core.ToolGroup{
						{TurnID: "turn", ItemID: "call", Kind: "exec", Call: tc.command, Status: tc.result},
					}
					if tc.state != "" {
						request.Approvals = []core.Approval{{
							ID: "approval_1", State: tc.state, Sequence: 1, Reason: tc.reason, Result: tc.result,
							Operation: codex.Operation{ItemID: "call", Kind: "command", Command: tc.command},
						}}
					}
					m.data.Requests["r2"] = request

					x, y := find(t, m, "▸ exec")
					if line := screen(m)[y]; !strings.Contains(line, tc.groupResult) {
						t.Errorf("collapsed group lacks %q: %s", tc.groupResult, line)
					}
					m = click(m, x, y)
					find(t, m, "│ Result "+tc.groupResult)

					for _, line := range screen(m) {
						if lipgloss.Width(line) > width {
							t.Errorf("line exceeds %d columns: %q", width, line)
						}
					}
					if tc.state == "" {
						return
					}

					area, _ := m.historyLayout()
					history := ansi.Strip(strings.Join(m.historyLines(area.w).text, "\n"))
					_, approval, found := strings.Cut(history, "◆ ")
					if !found {
						t.Fatalf("conversation lacks an approval:\n%s", history)
					}

					if tc.groupResult == rerunsInSandbox {
						find(t, m, "Not run outside the sandbox.")
						approval = strings.Join(strings.Fields(approval), " ")
						for _, want := range []string{tc.reason, "The worker runs it again inside the Codex sandbox, " +
							"where it can still fail without network, sockets or paths outside the worktree."} {
							if !strings.Contains(approval, want) {
								t.Errorf("approval lacks %q: %s", want, approval)
							}
						}
						if strings.Contains(history, "declined") {
							t.Errorf("conversation describes the sandbox rerun as declined:\n%s", history)
						}
					} else {
						approval = strings.ReplaceAll(approval, "\n", "")
						if !strings.Contains(approval, "Result "+tc.result) || !strings.Contains(approval, tc.reason) {
							t.Errorf("approval lacks reason %q or result %q: %s", tc.reason, tc.result, approval)
						}
					}
				})
			}
		})
	}
}

func TestReviewWithoutAGrantOffersNoAllowForThisWorker(t *testing.T) {
	m := reviewOf(t, core.Approval{ID: "approval_1", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "git push", Cwd: "/r", Purpose: "Push", Rights: "Run once"}})
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Allow for this worker") || strings.Contains(text, "Trust repository") {
		t.Fatalf("review offers a grant for a command without one:\n%s", text)
	}
	for _, key := range []string{"w", "r"} {
		if press(m, key).review.submitting {
			t.Fatalf("%s submitted a decision without a grant", key)
		}
	}
}
