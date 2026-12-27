package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const probeQuestionStart = "Choose the output for the verification report."
const probeQuestionEnd = "Complete question ends here."
const probeApprovalEnd = "Complete approval ends here."
const probeLongOutputEnd = "Complete conversation ends here."

func decisionFixture(ctx context.Context) model {
	m := newTerminalModel(ctx)
	m.discovered, m.inboxOpen = true, true
	m.demo = &demoSession{worktrees: make(map[string]core.WorktreeChanges)}
	m.frame = &terminalFrame{}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	m.clock = func() time.Time { return now }
	data := core.Snapshot{Requests: make(map[string]core.Request)}
	for i, label := range []string{"Compose", "Question", "Approval", "Failure", "Result", "Working", "Quiet", "Idle"} {
		workerID, requestID := fmt.Sprintf("worker_%d", i), fmt.Sprintf("request_%d", i)
		w := core.Worker{ID: workerID, WorkerIdentity: core.WorkerIdentity{Name: "Verification follow-up " + label},
			WorkerOwner: core.WorkerOwner{OwnerID: "verification", OwnerLabel: "Verification"},
			Status:      "ready", Repository: "/sample", Role: "writing", LatestRequestID: requestID, RequestIDs: []string{requestID}}
		r := core.Request{Receipt: core.Receipt{WorkerID: workerID, RequestID: requestID}, Task: "Inspect the verification report.",
			Status: "completed", StartedAt: now.Add(-time.Minute), FinishedAt: now, ResultRead: true}
		switch i {
		case 0:
			r.Reply = strings.Repeat("Long conversation line with synthetic verification output.\n", 160) + "\n" + probeLongOutputEnd
		case 1:
			w.Status, r.Status = "awaiting answer", "working"
			w.Worktree = &core.Worktree{Path: "/sample/question", Branch: "verification/question"}
			m.demo.worktrees[workerID] = core.WorktreeChanges{Path: w.Worktree.Path, Branch: w.Worktree.Branch,
				Unstaged: core.ChangeSet{Patch: "+synthetic patch", Files: []string{"report.txt"}}}
			r.Check = &core.CheckRun{Status: "passed"}
			r.Questions = []core.Question{{ID: "question_first", State: "pending", RequestedAt: now.Add(-time.Minute),
				Prompts: []worker.QuestionPrompt{{ID: "choice", Question: probeQuestionStart + "\n" +
					strings.Repeat("Additional question context.\n", 24) + probeQuestionEnd}}}}
		case 2:
			w.Status, r.Status = "awaiting approval", "working"
			r.Approvals = []core.Approval{{ID: "approval_second", State: "pending", RequestedAt: now.Add(-time.Second),
				Operation: runtime.Operation{Kind: "command", Command: "printf synthetic", Cwd: "/sample/approval",
					Denials: append(make([]string, 24), probeApprovalEnd)}}}
		case 3:
			r.Status, r.Error, r.ResultRead = "failed", "Verification check failed.", false
		case 4:
			r.Reply, r.ResultRead = "Verification result for review.", false
		case 5:
			w.Status, r.Status = "working", "working"
		}
		data.Workers = append(data.Workers, w)
		data.Requests[requestID] = r
	}
	m.sessions = []sessionTab{{info: local.SessionInfo{ID: "probe", Label: "Verification"}, data: data}}
	m.switchSession("probe")
	m.selectWorker(0)
	return m
}

func TestEightWorkersShowDecisionTargetsAtEachSize(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {115, 32}, {60, 14}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m := decisionFixture(t.Context())
			m.width, m.height = size[0], size[1]
			fitsTheTerminal(t, m)
			if size[0] >= 80 {
				// The approval card shortens the long name to keep its project.
				for _, want := range []string{"Verification follow-up Question · question",
					"Approval · approval · 0:01 · /sample", "failed · retry", "ready, unread"} {
					find(t, m, want)
				}

				// Navigate the bounded table through all eight workers.
				rows := m
				for range 5 {
					rows = shortcut(rows, tea.KeyUp)
				}
				for _, want := range []struct{ name, state string }{
					{"Question", "answer question"},
					{"Approval", "review approval"},
					{"Failure", "failed · retry"},
					{"Result", "ready, unread"},
					{"Working", "working"},
					{"Compose", "ready, read"},
					{"Quiet", "ready, read"},
					{"Idle", "ready, read"},
				} {
					_, y := find(t, rows, "▌")
					selected := screen(rows)[y]
					if !strings.Contains(selected, want.name) || !strings.Contains(selected, want.state) {
						t.Fatalf("selected row %q, want %s and %s", selected, want.name, want.state)
					}
					rows = shortcut(rows, tea.KeyDown)
				}

				// The compact approval card also routes to its own review.
				x, y := find(t, m, "Approval · approval · 0:01 · /sample")
				review := click(m, x, y)
				if review.review == nil || review.review.workerID != "worker_2" || review.review.requestID != "request_2" {
					t.Fatal("the approval card did not open the matching review")
				}
			}
			m = shortcut(m, tea.KeyF4)
			find(t, m, "Worker question")
			find(t, m, probeQuestionStart)
			find(t, m, "send answer")
			for range 6 {
				m = shortcut(m, tea.KeyPgDown)
			}
			find(t, m, probeQuestionEnd)
			m = shortcut(m, tea.KeyEsc)
			m = shortcut(m, tea.KeyF3)
			m = shortcut(m, tea.KeyF3)
			find(t, m, "Review approval")
			find(t, m, "Deny")
			for range 8 {
				m = shortcut(m, tea.KeyPgDown)
			}
			find(t, m, probeApprovalEnd)
			find(t, m, "Allow once")
			fitsTheTerminal(t, m)
		})
	}
}

func TestDecisionInspectionRestoresDraftCursorAndOrigin(t *testing.T) {
	m := decisionFixture(t.Context())
	m.width, m.height = 60, 14
	m = typeText(m, "Preserve my message")
	m = shortcut(m, tea.KeyLeft)
	m = shortcut(m, tea.KeyPgUp)
	beforeCursor, beforeOffset := m.drafts["worker_0"].cursor, m.offset
	m = shortcut(m, tea.KeyF4)
	m = typeText(m, "Keep this answer")
	m = shortcut(m, tea.KeyLeft)
	review := m.question
	beforeAnswer := review.draft.cursor
	m = shortcut(m, tea.KeyF6)
	find(t, m, "Check · passed")
	m = shortcut(m, tea.KeyF10)
	find(t, m, "Worktree changes")
	m = shortcut(m, tea.KeyF6)
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Worktree changes")
	m = shortcut(m, tea.KeyEnter)
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Keep this answer")
	if m.question != review || review.draft.cursor != beforeAnswer || review.submitting || m.currentListSelection().id != "worker_1" {
		t.Fatal("inspection changed the question, cursor, or target")
	}
	m = shortcut(m, tea.KeyEsc)
	draft := m.drafts["worker_0"]
	if m.currentListSelection().id != "worker_0" || string(draft.text) != "Preserve my message" ||
		draft.cursor != beforeCursor || m.offset != beforeOffset || len(m.readResults) != 0 {
		t.Fatal("inspection changed the Inbox selection, composer, history, or read state")
	}
	m = shortcut(m, tea.KeyF4)
	find(t, m, "Keep this answer")
	if m.question.draft.cursor != beforeAnswer {
		t.Fatal("reopening the question did not restore its cursor")
	}
}

func TestLateInputNeverChangesOrSendsTheInboxDraftAfterAQuestionEnds(t *testing.T) {
	for _, ending := range []string{"expired", "answered", "worker left"} {
		t.Run(ending, func(t *testing.T) {
			m := decisionFixture(t.Context())
			m.demo = nil
			client, recorder := recordingClient(t)
			m.client = client
			m = typeText(m, "Draft for the original worker")
			request := m.data.Requests["request_1"]
			request.Questions[0].Prompts[0].IsSecret = true
			m = shortcut(m, tea.KeyF4)
			m = typeText(m, "Answer for the question worker")
			data := withRequests(m)
			r := data.Requests["request_1"]
			r.Questions = slices.Clone(r.Questions)
			if ending == "worker left" {
				data.Workers = slices.Delete(data.Workers, 1, 2)
			} else {
				r.Questions[0].State = ending
				data.Requests["request_1"] = r
			}
			m = deliver(m, snapshot(m, data))
			find(t, m, "Esc dismiss")
			m = typeText(m, "late secret")
			m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("pasted secret")})
			if got := string(m.drafts["worker_0"].text); got != "Draft for the original worker" {
				t.Fatal("late secret input changed the original worker's draft")
			}
			m, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter})
			if sent || len(recorder.sent()) != 0 || m.drafts["worker_0"].pending {
				t.Fatalf("late Enter reached the service: %v", recorder.sent())
			}
			m = shortcut(m, tea.KeyEsc)
			if _, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter}); !sent ||
				!slices.Equal(recorder.sent(), []string{"POST /requests"}) {
				t.Fatalf("explicit draft submission after dismissing the notice = %v", recorder.sent())
			}
		})
	}
}

func TestDecisionDiffReturnsToTheScrolledCheckAndKeyboardHelp(t *testing.T) {
	m := decisionFixture(t.Context())
	m.width, m.height = 60, 14
	request := m.data.Requests["request_1"]
	request.Check = &core.CheckRun{Status: "failed", Error: strings.Repeat("More check evidence.\n", 30)}
	m.data.Requests["request_1"] = request
	m = shortcut(shortcut(m, tea.KeyF4), tea.KeyF6)
	m = shortcut(m, tea.KeyPgDown)
	offset := m.decisionInspection.checkOffset
	if offset == 0 {
		t.Fatal("the check did not scroll")
	}
	m = shortcut(m, tea.KeyF10)
	m = deliver(m, letter("?"))
	find(t, m, "All keys")
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Worktree changes")
	m = shortcut(m, tea.KeyEsc)
	if m.decisionInspection.view != decisionCheck || m.decisionInspection.checkOffset != offset {
		t.Fatal("leaving the diff did not restore the scrolled check")
	}
	m = shortcut(m, tea.KeyEsc)
	if m.decisionInspecting() || m.question == nil || m.question.workerID != "worker_1" {
		t.Fatal("leaving the check did not restore the original question")
	}
}

func TestDecisionsRejectARequestBelongingToADifferentWorker(t *testing.T) {
	m := decisionFixture(t.Context())
	request := m.data.Requests["request_1"]
	request.WorkerID = "worker_2"
	m.data.Requests["request_1"] = request
	m.selectWorker(1)
	m.openQuestion("request_1", "question_first")
	m.openApproval(1, "request_1", core.Approval{ID: "wrong", State: "pending"})
	if m.question != nil || m.review != nil {
		t.Fatal("a request belonging to a different worker opened a decision")
	}
}

func TestInboxHelpContinuesIntoTheInboxWithoutSending(t *testing.T) {
	m := decisionFixture(t.Context())
	m = typeText(m, "Message in progress")
	m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Alt: true, Runes: []rune{'h'}})
	m, x, y := scrollHelpTo(t, m, "Review the pending approval or question")
	m = click(m, x, y)
	if m.question == nil || m.question.workerID != "worker_1" || len(m.readResults) != 0 {
		t.Fatal("help did not open the first Inbox decision for inspection")
	}
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Message in progress")
}

func TestInboxInspectsTheSelectedWorkerWithoutAcknowledging(t *testing.T) {
	m := decisionFixture(t.Context())
	m.demo = nil
	client, recorder := recordingClient(t)
	m.client = client
	inspect := tea.KeyMsg{Type: tea.KeyRunes, Alt: true, Runes: []rune{'r'}}
	m.selectWorker(2)
	m, sent := run(m, inspect)
	if sent || m.review == nil || m.review.workerID != "worker_2" || m.review.requestID != "request_2" {
		t.Fatal("inspection did not select the approval of the focused worker")
	}
	m = shortcut(m, tea.KeyEsc)
	m.selectWorker(4)
	m, sent = run(m, inspect)
	find(t, m, "Verification result for review.")
	if sent || m.focusedResult != "request_4" || len(recorder.sent()) != 0 ||
		m.data.Requests["request_4"].ResultRead || m.readResults["request_4"] {
		t.Fatal("inspection changed the selected request's read state or contacted the service")
	}
}

func TestNarrowDraftFooterShowsTheThreeDeliveryChoices(t *testing.T) {
	for _, inbox := range []bool{false, true} {
		m := decisionFixture(t.Context())
		m.width, m.height, m.inboxOpen = 60, 14, inbox
		m.selectWorker(5)
		m = typeText(m, "Follow up now")
		find(t, m, "Enter queue")
		find(t, m, "send now")
		find(t, m, "interrupt & send")
		fitsTheTerminal(t, m)
	}
}
