package tui

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// unknownStatuses are a missing status and one only a newer service would send.
var unknownStatuses = []string{"", "hibernating"}

// oneWorkerModel holds one worker "w" with one request "r".
func oneWorkerModel(status string, request core.Request) model {
	m := testModel(150, 40)
	m.sessions[0].info.Shared = true
	request.Receipt = core.Receipt{WorkerID: "w", RequestID: "r"}
	m.data = core.Snapshot{
		Workers: []core.Worker{{ID: "w", Status: status, WorkerIdentity: core.WorkerIdentity{Name: "probe"},
			LatestRequestID: "r", RequestIDs: []string{"r"}}},
		Requests: map[string]core.Request{"r": request},
	}

	return m
}

func unknownStatusQuestionRequest() core.Request {
	return core.Request{Status: "working", Questions: []core.Question{{ID: "question", State: "pending",
		Prompts: []worker.QuestionPrompt{{ID: "prompt", Question: "Which one?"}}}}}
}

func footerActions(m model) []string {
	var actions []string
	for _, b := range m.footerCandidates() {
		actions = append(actions, b.action)
	}

	return actions
}

func TestUnknownOrMissingWorkerStatusNeverCountsAsReady(t *testing.T) {
	outcomes := map[string]core.Request{
		"no hints":       {Status: "completed", Reply: "Done.", ResultRead: true},
		"unread reply":   {Status: "completed", Reply: "Done."},
		"unread failure": {Status: "failed", Error: "boom"},
		"working":        {Status: "working"},
		"newer request":  {Status: "parked"},
	}
	for _, status := range unknownStatuses {
		for name, request := range outcomes {
			m := oneWorkerModel(status, request)
			probe := m.data.Workers[0]
			if got := m.workerState(probe); got != stateUnknown {
				t.Errorf("status %q, %s: state = %v, want unknown", status, name, got)
			}
			if counts := m.stateCounts(m.current, m.data); counts[stateReady] != 0 || counts[stateReplyUnread] != 0 {
				t.Errorf("status %q, %s: counted as ready: %v", status, name, counts)
			}
			if section, _ := m.listStateOf(probe); section == readyRead {
				t.Errorf("status %q, %s: listed under ready", status, name)
			}
			if closeFinishedWorkers.matches(m.workerState(probe)) || closeFailedWorkers.matches(m.workerState(probe)) {
				t.Errorf("status %q, %s: a bulk close takes the worker", status, name)
			}
			if !m.needsReading(probe) {
				t.Errorf("status %q, %s: the Inbox filter hides the worker", status, name)
			}
			if summary := SummarizeWorker(m.data, probe, cardNow); !strings.HasPrefix(summary.Word, "unknown status") || summary.Glyph != stateUnknown.glyph() {
				t.Errorf("status %q, %s: worker table shows %q %q", status, name, summary.Glyph, summary.Word)
			}
		}
	}
}

func TestUnderstoodWorkerStatusesKeepTheirState(t *testing.T) {
	for status, want := range map[string]workerState{
		"queued": stateWorking, "working": stateWorking, "canceling": stateWorking, "closing": stateWorking,
		"awaiting approval": stateNeedsYou, "awaiting answer": stateNeedsYou,
		"ready": stateReady, "closed": stateReady, "failed": stateReady, "canceled": stateReady, "interrupted": stateReady,
	} {
		m := oneWorkerModel(status, core.Request{Status: "completed", Reply: "Done.", ResultRead: true})
		if got := m.workerState(m.data.Workers[0]); got != want {
			t.Errorf("status %q: state = %v, want %v", status, got, want)
		}
	}
}

func TestUnknownWorkerStatusIsShownInEveryGroupingAndTheFilter(t *testing.T) {
	for _, grouping := range []local.WorkerGrouping{local.GroupFlat, local.GroupByConversation, local.GroupByRun, local.GroupByState} {
		m := oneWorkerModel("hibernating", core.Request{Status: "completed", Reply: "Done.", ResultRead: true})
		m.settings = &local.TUISettings{WorkerGrouping: grouping}

		find(t, m, stateUnknown.glyph()+" unknown status · hibernating")
		text := strings.Join(screen(m), "\n")
		if strings.Contains(text, "ready, read") || strings.Contains(text, "1 ready") {
			t.Errorf("%s: the worker reads as ready:\n%s", grouping, text)
		}

		sections := m.workerSections()
		for _, section := range sections {
			if section.ready != 0 || (section.key.value == stateLabels[readyRead] && len(section.workers) != 0) {
				t.Errorf("%s: section %q counts the worker as ready", grouping, section.key.value)
			}
		}
		switch grouping {
		case local.GroupByState:
			last := sections[len(sections)-1]
			if last.label != "Unknown status" || len(last.workers) != 1 {
				t.Errorf("state view: last section = %q with %d workers", last.label, len(last.workers))
			}
			if got, want := m.compactWorkerRows(), workerEntryRows+4; got != want {
				t.Errorf("state view: rows = %d, want %d", got, want)
			}
		case local.GroupByConversation, local.GroupByRun:
			find(t, m, stateUnknown.glyph()+" 1 unknown")
		}

		m.inboxNeedsReading = true
		if got := m.inboxMatches(); got != 1 {
			t.Errorf("%s: the filter keeps %d workers, want 1", grouping, got)
		}
		if grouping == local.GroupByConversation {
			if narrowed := m.inboxSections(); len(narrowed) != 1 || narrowed[0].unknown != 1 || narrowed[0].ready != 0 {
				t.Errorf("filtered sections = %+v", narrowed)
			}
		}
	}
}

func TestStateViewWithoutAnUnknownStatusKeepsItsThreeSections(t *testing.T) {
	m := oneWorkerModel("ready", core.Request{Status: "completed", Reply: "Done.", ResultRead: true})
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}

	if sections := m.workerSections(); len(sections) != 3 {
		t.Fatalf("sections = %+v", sections)
	}
	if got, want := m.compactWorkerRows(), workerEntryRows+3; got != want {
		t.Fatalf("rows = %d, want %d", got, want)
	}
}

func TestUnknownWorkerStatusOffersAndSendsNothingByItself(t *testing.T) {
	for _, status := range unknownStatuses {
		for _, outcome := range []string{"completed", "failed"} {
			m := oneWorkerModel(status, core.Request{Status: outcome, Reply: "Done."})
			m.data.Workers[0].InterruptUnavailable = "stopping ends the session"
			m.drafts["w"] = draft{text: []rune("go on"), cursor: 5}

			for _, action := range footerActions(m) {
				if slices.Contains([]string{"cancel", "interrupt-send", "send-now", "retry", "model-picker", "review"}, action) {
					t.Errorf("status %q after %s: the footer offers %q", status, outcome, action)
				}
			}

			for _, key := range []tea.KeyType{tea.KeyCtrlB, tea.KeyCtrlS} {
				next := shortcut(m, key)
				if sent := next.drafts["w"]; sent.pending || string(sent.text) != "go on" {
					t.Errorf("status %q: %v sent the draft", status, key)
				}
				if !strings.Contains(next.attentionNotice, "unknown worker status") {
					t.Errorf("status %q: %v gave the notice %q", status, key, next.attentionNotice)
				}
			}

			next := shortcut(m, tea.KeyCtrlK)
			if len(next.cancellations) != 0 || next.closeConfirmation != nil {
				t.Errorf("status %q: Ctrl+K canceled a worker without known work", status)
			}

			next.confirmBulkClose(next.client, closeFinishedWorkers)
			if next.closeConfirmation != nil {
				t.Errorf("status %q: close finished takes the worker", status)
			}
		}
	}
}

func TestCancelAndCloseStillWarnAboutWorkOfAnUnknownStatus(t *testing.T) {
	m := oneWorkerModel("hibernating", core.Request{Status: "working"})
	if next := shortcut(m, tea.KeyCtrlK); next.closeConfirmation == nil || len(next.cancellations) != 0 {
		t.Fatal("a working request lost its cancel confirmation")
	}

	unread := oneWorkerModel("hibernating", core.Request{Status: "completed", Reply: "Done."})
	warnings := unread.sectionCloseWarnings(sectionCloseWorker{worker: unread.data.Workers[0]})
	for _, want := range []string{"Unknown status, it may still be working", "Unread reply"} {
		if !slices.Contains(warnings, want) {
			t.Errorf("close warnings %q lack %q", warnings, want)
		}
	}
}

func TestQuestionsAndApprovalsStayFirstForAnUnknownStatus(t *testing.T) {
	approval := core.Request{Status: "working", Approvals: []core.Approval{{ID: "approval", State: "pending"}}}
	for _, status := range unknownStatuses {
		for name, request := range map[string]core.Request{"question": unknownStatusQuestionRequest(), "approval": approval} {
			m := oneWorkerModel(status, request)
			if got := m.workerState(m.data.Workers[0]); got != stateNeedsYou {
				t.Errorf("status %q with %s: state = %v, want needs you", status, name, got)
			}
			want := needsYou
			if name == "question" {
				want = unknownRecipient
			}
			if section, _ := m.listStateOf(m.data.Workers[0]); section != want {
				t.Errorf("status %q with %s: section = %q, want %q", status, name, stateLabels[section], stateLabels[want])
			}
			if !slices.Contains(footerActions(m), "review") {
				t.Errorf("status %q with %s: the footer lacks review", status, name)
			}
		}

		m := shortcut(oneWorkerModel(status, unknownStatusQuestionRequest()), tea.KeyF4)
		if m.question == nil || m.question.question.ID != "question" {
			t.Errorf("status %q: F4 did not open the question", status)
		}
	}
}

func TestPendingQuestionDoesNotEnableTurnDeliveryWithUnknownStatus(t *testing.T) {
	m := oneWorkerModel("hibernating", unknownStatusQuestionRequest())
	m = typeText(m, "Keep this draft")
	for _, action := range footerActions(m) {
		if action == "send-now" || action == "interrupt-send" {
			t.Fatalf("the composer offers %q without a known worker status", action)
		}
	}
	for _, key := range []tea.KeyType{tea.KeyCtrlB, tea.KeyCtrlS} {
		next, cmd := m.Update(tea.KeyMsg{Type: key})
		if cmd != nil || next.(model).drafts["w"].pending {
			t.Fatalf("%v sent a draft without a known worker status", key)
		}
	}
}

// snapshotService is a real client of a service that answers every request
// with body and records what it was asked.
func snapshotService(t *testing.T, body string) (*local.Client, *serviceRecorder) {
	t.Helper()
	// A socket path has to stay short.
	dir, err := os.MkdirTemp("", "bo-status")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "tui.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	recorder := &serviceRecorder{}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		recorder.mu.Lock()
		recorder.requests = append(recorder.requests, request.Method+" "+request.URL.Path)
		recorder.mu.Unlock()
		io.WriteString(w, body)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })

	return local.UserClientFor(local.SessionInfo{StateDir: dir}), recorder
}

// Synthetic snapshots of a service whose build differs from the TUI's: a newer
// one sends a status and fields this build does not know, an older one answers
// with a full snapshot without a revision and without the status.
func TestSnapshotsOfAnotherBuildAreReadWithoutEffects(t *testing.T) {
	const requests = `{
		"r1": {"worker_id": "quiet", "request_id": "r1", "status": "completed", "reply": "Done."},
		"r2": {"worker_id": "asking", "request_id": "r2", "status": "working",
			"questions": [{"id": "question", "state": "pending", "prompts": [{"id": "prompt", "question": "Which one?"}]}]}
	}`
	for name, body := range map[string]string{
		"newer service": `{"revision": "1", "reset": true, "worker_ids": ["quiet", "asking"], "worker_updates": {
			"quiet": {"id": "quiet", "status": "hibernating", "hibernation": {"depth": 2}, "latest_request_id": "r1", "request_ids": ["r1"]},
			"asking": {"id": "asking", "status": "hibernating", "latest_request_id": "r2", "request_ids": ["r2"]}
		}, "request_updates": ` + requests + `}`,
		"older service": `{"workers": [
			{"id": "quiet", "latest_request_id": "r1", "request_ids": ["r1"]},
			{"id": "asking", "latest_request_id": "r2", "request_ids": ["r2"]}
		], "requests": ` + requests + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			client, service := snapshotService(t, body)
			m := testModel(150, 40)
			m.client, m.data = client, core.Snapshot{}

			var view local.SnapshotView
			var first []attentionItem
			for poll := range 3 {
				next, changed, err := client.RefreshSnapshot(context.Background(), view, "", nil)
				if err != nil {
					t.Fatal(err)
				}
				view = next
				updated, _ := m.Update(snapshotMessage{sessionID: m.current, client: client, view: &view, data: view.Data, unchanged: !changed})
				m = updated.(model)
				if len(m.data.Workers) != 2 {
					t.Fatalf("workers = %v", workerIDs(m))
				}

				quiet, asking := m.data.Workers[0], m.data.Workers[1]
				if m.workerState(quiet) != stateUnknown || m.workerState(asking) != stateNeedsYou {
					t.Fatalf("states = %v, %v", m.workerState(quiet), m.workerState(asking))
				}

				items := append(m.workerAttention(m.current, m.data, quiet), m.workerAttention(m.current, m.data, asking)...)
				if poll == 0 {
					first = items
				}
				if len(items) != 2 || !slices.Equal(items, first) {
					t.Fatalf("poll %d changed the queue: %+v, first %+v", poll, items, first)
				}
				if m.data.Requests["r1"].ResultRead || m.data.Requests["r2"].Questions[0].State != "pending" {
					t.Fatalf("poll %d changed the requests: %+v", poll, m.data.Requests)
				}
			}

			if len(m.readResults) != 0 || len(m.cancellations) != 0 {
				t.Fatalf("reading marked %v or canceled %v", m.readResults, m.cancellations)
			}
			if got, want := service.sent(), slices.Repeat([]string{"GET /snapshot"}, 3); !slices.Equal(got, want) {
				t.Fatalf("requests = %q, want %q", got, want)
			}
		})
	}
}
