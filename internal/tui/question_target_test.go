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
)

const (
	questionSessionA     = "verification-session-example-a"
	questionSessionB     = "verification-session-example-b"
	questionSessionLabel = "Verification"
	questionRequestID    = "request_5KF2X4QGYNWV6M3RJSTPHAUCDE"
	questionFirstID      = "question_6YTNKBJFXRHWQPMCVELGZSAUDE"
	questionNextID       = "question_6YTNKBJFXRHWQPMCVELGZSAUDF"
	questionTaskA        = "Review input"
	questionTaskB        = "Check output"
	questionPrivateTask  = "Private task sentinel"
	questionPrivateDraft = "first-private-answer"
)

// Reuse the decision probe's long question in two private sessions. Even the
// worker, request and question IDs deliberately match across the two sockets.
func questionTargetFixture(ctx context.Context) model {
	m := decisionFixture(ctx)
	w := m.data.Workers[1]
	w.WorkerIdentity.Name = "Tempo"
	w.LatestRequestID, w.RequestIDs = questionRequestID, []string{questionRequestID}
	r := m.data.Requests["request_1"]
	r.Receipt.RequestID, r.Task = questionRequestID, questionPrivateTask
	q := r.Questions[0]
	q.ID, q.Secret = questionFirstID, true
	q.Prompts = slices.Clone(q.Prompts)
	q.Prompts[0].IsSecret = true
	m.sessions = nil
	tasks := []string{questionTaskA, questionTaskB}
	for i, id := range []string{questionSessionA, questionSessionB} {
		w.ListActivity = &core.TUIWorkerActivity{RequestID: questionRequestID, Task: tasks[i], HasCoordinator: true}
		q.RequestedAt = q.RequestedAt.Add(time.Duration(i) * time.Second)
		r.Questions = []core.Question{q}
		m.sessions = append(m.sessions, sessionTab{
			info: local.SessionInfo{ID: id, Label: questionSessionLabel},
			data: core.Snapshot{Workers: []core.Worker{w}, Requests: map[string]core.Request{questionRequestID: r}},
		})
	}
	m.switchSession(questionSessionA)
	return m
}

func TestF4QuestionUsesTheOpenedSessionAndRequest(t *testing.T) {
	for _, titled := range []bool{true, false} {
		name := "same titles"
		if !titled {
			name = "missing titles and full-length session IDs"
		}
		t.Run(name, func(t *testing.T) {
			m := questionTargetFixture(t.Context())
			m.demo = nil
			first, second := questionSessionA, questionSessionB
			workerName := "Tempo"
			if !titled {
				prefix := strings.Repeat("a", 63)
				first, second = prefix+"a", prefix+"b"
				m.sessions[0].info.ID, m.sessions[1].info.ID = first, second
				for i := range m.sessions {
					m.sessions[i].info.Label = ""
					m.sessions[i].data.Workers[0].Name = ""
				}
				workerName = "sample"
			}
			firstClient, firstService := recordingClient(t)
			secondClient, secondService := recordingClient(t)
			m.sessions[0].client, m.sessions[1].client = firstClient, secondClient
			m.switchSession("")
			m.switchSession(first)

			m = shortcut(m, tea.KeyF4)
			find(t, m, "Worker question · "+workerName+" · "+questionTaskA)
			find(t, m, "Session "+first)
			if titled {
				find(t, m, "Session "+first+" · "+questionSessionLabel)
			}
			find(t, m, "Request "+questionRequestID)
			find(t, m, "Question "+questionFirstID)
			find(t, m, probeQuestionStart)
			m = typeText(m, questionPrivateDraft)
			if view := strings.Join(screen(m), "\n"); strings.Contains(view, questionPrivateDraft) || strings.Contains(view, questionPrivateTask) {
				t.Fatal("the dialog exposed private text")
			}

			for _, tab := range m.headerTabs() {
				if tab.action == "session:"+second {
					m = click(m, tab.x, 0)
					break
				}
			}
			find(t, m, "Session changed during a decision")
			if _, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter}); sent {
				t.Fatal("late Enter after switching sessions started a command")
			}

			m = shortcut(m, tea.KeyF4)
			find(t, m, "Session "+second)
			find(t, m, probeQuestionStart)
			if m.question == nil || len(m.question.draft.text) != 0 {
				t.Fatal("the second session opened with the first session's draft")
			}

			// Simulate the worker list changing selection while the form is open.
			data := withRequests(m)
			data.Workers = append(data.Workers, core.Worker{ID: "other_worker", WorkerIdentity: core.WorkerIdentity{Name: "Other worker"},
				ListActivity: &core.TUIWorkerActivity{RequestID: "other_request", Task: "Test storage"}})
			m = deliver(m, snapshot(m, data))
			m.selectWorker(1)
			find(t, m, "Worker question · "+workerName+" · "+questionTaskB)
			find(t, m, probeQuestionStart)
			view := strings.Join(screen(m), "\n")
			if strings.Contains(view, questionTaskA) || strings.Contains(view, "Test storage") {
				t.Fatal("the dialog showed the task of a different target")
			}
			m = typeText(m, "second answer")
			if _, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter}); !sent {
				t.Fatal("Enter did not submit the open question")
			}
			want := "POST /workers/worker_1/requests/" + questionRequestID + "/questions/" + questionFirstID + "/answer"
			if got := secondService.sent(); !slices.Equal(got, []string{want}) {
				t.Fatalf("second session received %q, want %q", got, want)
			}
			if got := secondService.sentBodies(); !slices.Equal(got, []string{`{"choice":["second answer"]}`}) || len(firstService.sent()) != 0 {
				t.Fatal("the draft or answer went to the wrong session")
			}
		})
	}
}

func TestF4QuestionTaskRequiresMatchingListActivity(t *testing.T) {
	for _, test := range []struct {
		name     string
		activity *core.TUIWorkerActivity
	}{
		{name: "older service"},
		{name: "missing request ID", activity: &core.TUIWorkerActivity{Task: "Test cache"}},
		{name: "queued follow-up", activity: &core.TUIWorkerActivity{RequestID: "queued_request", Task: "Test cache"}},
		{name: "no restricted label", activity: &core.TUIWorkerActivity{RequestID: questionRequestID}},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := questionTargetFixture(t.Context())
			m.data.Workers[0].ListActivity = test.activity
			m = shortcut(m, tea.KeyF4)
			find(t, m, "Worker question · Tempo")
			find(t, m, "Request "+questionRequestID)
			find(t, m, probeQuestionStart)
			view := strings.Join(screen(m), "\n")
			if strings.Contains(view, "Worker question · Tempo ·") || strings.Contains(view, questionPrivateTask) || strings.Contains(view, "Test cache") {
				t.Fatal("the dialog showed a raw task or a task from another request")
			}
		})
	}
}

func TestF4QuestionStaysUsableInShortWindows(t *testing.T) {
	for _, size := range []tea.WindowSizeMsg{{Width: 80, Height: 8}, {Width: 40, Height: 8}, {Width: 40, Height: 5}, {Width: 80, Height: 4}} {
		t.Run(fmt.Sprintf("%dx%d", size.Width, size.Height), func(t *testing.T) {
			m := questionTargetFixture(t.Context())
			m.demo = nil
			client, service := recordingClient(t)
			m.client = client
			r := m.data.Requests[questionRequestID]
			r.Questions[0].Prompts = slices.Clone(r.Questions[0].Prompts)
			r.Questions[0].Prompts[0].Question = "Which format?"
			m.data.Requests[questionRequestID] = r
			m = shortcut(m, tea.KeyF4)
			m = deliver(m, size)
			fitsTheTerminal(t, m)
			find(t, m, "Which format?")
			_, height := m.questionViewport()
			if height < 1 || size.Height == 8 && height < 2 {
				t.Fatalf("question viewport height = %d in a %d-row window", height, size.Height)
			}
			if size.Height == 8 {
				find(t, m, "Type your answer")
			}

			m = shortcut(m, tea.KeyPgDown)
			find(t, m, "Type your answer")
			m = typeText(m, "text")
			find(t, m, "••••")
			m = shortcut(m, tea.KeyPgUp)
			find(t, m, "Which format?")
			if _, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter}); !sent {
				t.Fatal("Enter did not submit the answer in a short window")
			}
			if got := service.sentBodies(); !slices.Equal(got, []string{`{"choice":["text"]}`}) {
				t.Fatal("the answer typed in a short window did not reach the service")
			}
		})
	}
}

func TestF4QuestionDoesNotTransferAnAnswerToTheNextQuestion(t *testing.T) {
	m := questionTargetFixture(t.Context())
	m.demo = nil
	client, service := recordingClient(t)
	m.client = client
	m = shortcut(m, tea.KeyF4)
	m = typeText(m, questionPrivateDraft)
	find(t, m, "Question "+questionFirstID)

	data := withRequests(m)
	r := data.Requests[questionRequestID]
	expired, next := r.Questions[0], r.Questions[0]
	expired.State = "expired"
	next.ID = questionNextID
	r.Questions = []core.Question{expired, next}
	data.Requests[questionRequestID] = r
	m = deliver(m, snapshot(m, data))
	find(t, m, "Esc dismiss · Question expired")
	m = typeText(m, "late keystrokes")
	if next, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter}); sent || next.question != nil {
		t.Fatal("late input opened or answered a different question")
	}
	m = shortcut(m, tea.KeyF4)
	find(t, m, "Question "+questionNextID)
	find(t, m, probeQuestionStart)
	m, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter})
	if sent || len(service.sent()) != 0 || m.question == nil || len(m.question.draft.text) != 0 {
		t.Fatal("the next question inherited input or was submitted")
	}

	m = typeText(m, "new answer")
	if _, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter}); !sent {
		t.Fatal("Enter did not submit the new answer")
	}
	want := "POST /workers/worker_1/requests/" + questionRequestID + "/questions/" + questionNextID + "/answer"
	if got := service.sent(); !slices.Equal(got, []string{want}) {
		t.Fatalf("received %q, want %q", got, want)
	}
	if got := service.sentBodies(); !slices.Equal(got, []string{`{"choice":["new answer"]}`}) {
		t.Fatal("the next question received the wrong answer")
	}
}
