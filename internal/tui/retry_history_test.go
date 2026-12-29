package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func retryHistoryModel(width int, grouping local.WorkerGrouping) model {
	m := failedWorkerModel(width, 28, core.RuntimeCodex)
	m.settings = &local.TUISettings{WorkerGrouping: grouping}
	worker := &m.data.Workers[0]
	worker.Name = "Retry"
	worker.LatestRequestID = "retry"
	worker.RequestIDs = []string{"r9", "retry"}
	worker.LatestActivity = "Request completed"
	previous := m.data.Requests["r9"]
	previous.FinishedAt = time.Unix(1, 0)
	m.data.Requests["r9"] = previous

	commits := 0
	m.data.Requests["retry"] = core.Request{Receipt: core.Receipt{RequestID: "retry", WorkerID: worker.ID},
		Status: "completed", Reply: "Implemented.", RetryOf: "r9", FinishedAt: time.Unix(2, 0),
		Review: &core.Review{Status: "clean"}}
	retry := m.data.Requests["retry"]
	retry.Commits = &commits
	m.data.Requests["retry"] = retry
	return m
}

func TestSuccessfulRetryShowsTheResultAndSeparatelyKeepsTheOldFailure(t *testing.T) {
	for _, width := range []int{80, 150} {
		for _, grouping := range []local.WorkerGrouping{local.GroupByState, local.GroupFlat} {
			for _, inbox := range []bool{false, true} {
				t.Run(fmt.Sprintf("%d/%s/inbox=%t", width, grouping, inbox), func(t *testing.T) {
					m := retryHistoryModel(width, grouping)
					m.inboxOpen = inbox
					visible := func(m model) string {
						g := m.geometry()
						rows := screen(m)[g.workers.y : g.workers.y+g.workers.h]
						for i, row := range rows {
							rows[i] = ansi.Cut(row, g.workers.x, g.workers.x+g.workers.w)
						}
						return strings.Join(rows, "\n")
					}
					if text := visible(m); !strings.Contains(text, "completed") || !strings.Contains(text, "1 older failure") || !strings.Contains(text, "no commit") {
						t.Errorf("worker rows need the completed result, earlier failure and worktree note:\n%s", text)
					}
					find(t, m, "Independent review · clean")
					if _, _, failed := m.selectedFailedWorker(); failed || closeFailedWorkers.matches(m.workerState(m.data.Workers[0])) {
						t.Error("the old failure still offers retry or close as failed")
					}
					sections := m.workerSections()
					if grouping == local.GroupByState && (sections[0].waiting != 1 || sections[0].markers[failureAttention] != 1 || sections[0].markers[replyAttention] != 1) {
						t.Errorf("Unread results does not count the worker and both unread results: %+v", sections[0])
					}

					m = shortcut(m, tea.KeyF3)
					if m.focusedResult != "r9" || !m.readResults["r9"] || m.readResults["retry"] || m.data.Requests["r9"].ResultRead {
						t.Fatalf("F3 read the wrong result or changed the snapshot: %+v, focused %q", m.readResults, m.focusedResult)
					}
					if text := visible(m); !strings.Contains(text, "completed") || strings.Contains(text, "older failure") || !strings.Contains(text, "no commit") {
						t.Errorf("reading the old failure changed the outcome or left a stale marker:\n%s", text)
					}
					if len(m.data.Requests["retry"].Reply) == 0 || m.data.Requests["retry"].Review.Status != "clean" {
						t.Fatal("reading the failure changed the reply or review")
					}
					if grouping == local.GroupByState {
						section := m.workerSections()[0]
						if section.waiting != 1 || section.markers[failureAttention] != 0 || section.markers[replyAttention] != 1 {
							t.Fatalf("the section must still count the unread reply: %+v", section)
						}
					}
					m = shortcut(m, tea.KeyF3)
					if m.focusedResult != "retry" || !m.readResults["retry"] || !strings.Contains(visible(m), "completed") {
						t.Fatal("reading the new reply changed its completed outcome")
					}
				})
			}
		}
	}
}

func TestRetryHistoryPreservesWorkingAndDecisionStates(t *testing.T) {
	m := retryHistoryModel(80, local.GroupByState)
	for _, test := range []struct {
		status string
		want   workerState
		list   workerListState
	}{
		{"working", stateWorking, unreadResults},
		{"queued", stateWorking, unreadResults},
		{"awaiting approval", stateNeedsYou, needsYou},
		{"awaiting answer", stateNeedsYou, unknownRecipient},
	} {
		worker := m.data.Workers[0]
		worker.Status = test.status
		m.data.Workers[0] = worker
		if got := m.workerState(worker); got != test.want {
			t.Errorf("%s: state = %v, want %v", test.status, got, test.want)
		}
		if section := m.workerSections()[0]; section.label != stateLabels[test.list] ||
			section.waiting != 1 || section.markers[failureAttention] != 1 {
			t.Errorf("%s: the worker and its old failure need to appear under %q: %+v", test.status, stateLabels[test.list], section)
		}
	}

	worker := &m.data.Workers[0]
	worker.Status = "working"
	retry := m.data.Requests["retry"]
	retry.Questions = []core.Question{{ID: "q", State: "pending",
		Prompts: []codex.QuestionPrompt{{ID: "answer", Question: "Which output format?"}}}}
	m.data.Requests["retry"] = retry
	m = shortcut(m, tea.KeyF3)
	find(t, m, "Which output format?")
	if m.readResults["r9"] {
		t.Fatal("jumping to a decision read the older failure")
	}
}

func TestReadingMultipleFailuresKeepsTheLatestFailureState(t *testing.T) {
	m := retryHistoryModel(80, local.GroupByState)
	w := &m.data.Workers[0]
	w.LatestRequestID = "retry-again"
	w.RequestIDs = append(w.RequestIDs, "retry-again")
	m.data.Requests["retry-again"] = core.Request{Receipt: core.Receipt{RequestID: "retry-again", WorkerID: w.ID},
		Status: "failed", Error: "The latest attempt failed.", FinishedAt: time.Unix(3, 0)}
	find(t, m, "1 older failure")
	for _, id := range []string{"r9", "retry", "retry-again"} {
		m = shortcut(m, tea.KeyF3)
		if m.focusedResult != id || !m.readResults[id] || m.workerState(m.data.Workers[0]) != stateFailed {
			t.Fatalf("after F3: focus = %q, read = %v, state = %v", m.focusedResult, m.readResults, m.workerState(m.data.Workers[0]))
		}
	}
	if _, _, failed := m.selectedFailedWorker(); !failed {
		t.Fatal("reading the current failure removed retry")
	}
}

func TestReloadedRetryHistoryKeepsReadStateSeparateFromDelivery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	state := t.TempDir()
	const owner = "conversation"
	worker := core.Worker{ID: "worker_one", Role: "read-only", Repository: t.TempDir(),
		WorkerIdentity: core.WorkerIdentity{Name: "Retry"}}
	for i, request := range []core.Request{
		{Receipt: core.Receipt{RequestID: "request_failed", WorkerID: worker.ID}, Status: "failed", Error: "Original failure."},
		{Receipt: core.Receipt{RequestID: "request_retry", WorkerID: worker.ID}, Status: "completed", Reply: "Implemented.", RetryOf: "request_failed"},
	} {
		request.Sequence = i + 1
		request.Sender = core.Coordinator
		request.FinishedAt = time.Unix(int64(i+1), 0)
		record, err := json.Marshal(map[string]any{
			"worker": worker, "request": request, "worker_owner": owner, "delivered": false,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, request.RequestID+".json"), record, 0600); err != nil {
			t.Fatal(err)
		}
	}
	open := func() (*core.Service, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		service, err := core.NewService(ctx, state, "", "")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		stop := func() {
			cancel()
			service.WaitForShutdown()
		}
		t.Cleanup(stop)
		return service, stop
	}

	service, stop := open()
	m := testModel(80, 28)
	m.data = service.Snapshot()
	find(t, m, "1 older failure")
	if err := service.MarkResultRead("request_failed"); err != nil {
		t.Fatal(err)
	}
	stop()

	service, _ = open()
	m.data = service.Snapshot()
	find(t, m, "completed")
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "older failure") ||
		!m.data.Requests["request_failed"].ResultRead || m.data.Requests["request_retry"].ResultRead ||
		m.data.Requests["request_retry"].Reply != "Implemented." {
		t.Fatalf("reopened retry history lost the result or its separate read state:\n%s", text)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	bundle, err := service.WaitAnyBundle(ctx, owner, "", 0)
	var ids []string
	for _, status := range bundle.Statuses {
		ids = append(ids, status.RequestID)
	}
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"request_failed", "request_retry"}) {
		t.Fatalf("delivery after TUI read and restart = %v, %v, want both requests", ids, err)
	}
}

func TestRetryWithFailedCheckKeepsBothOutcomes(t *testing.T) {
	for _, group := range []local.WorkerGrouping{local.GroupByState, local.GroupFlat} {
		m := retryHistoryModel(150, group)
		r := m.data.Requests["retry"]
		r.Check = &core.CheckRun{Status: "failed"}
		m.data.Requests["retry"] = r
		info := m.cardInfo(m.data.Workers[0])
		if !strings.Contains(info.word, "completed") || !strings.Contains(info.word, "check failed") {
			t.Errorf("card: %s", info.word)
		}
		text := strings.Join(m.workerList(38, m.geometry()), "\n")
		for _, want := range []string{"check failed", "completed", "older failure", "no commit"} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %s: %s", want, text)
			}
		}
	}
}

func TestRetryInCompactFlatCardKeepsFailureAndCompletion(t *testing.T) {
	m := retryHistoryModel(80, local.GroupFlat)
	m.height = 24
	m.data.Workers[0].LatestActivity = "Done"
	r := m.data.Requests["retry"]
	r.Check = &core.CheckRun{Status: "failed"}
	m.data.Requests["retry"] = r
	g := m.geometry()
	text := strings.Join(m.workerList(g.workers.w-2, g), "\n")
	for _, want := range []string{"check failed", "completed", "1 older failure", "no commit"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s: %s", want, text)
		}
	}
}
