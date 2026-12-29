package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestPSSeparatesTheLatestOutcomeFromUnreadFailures(t *testing.T) {
	data := psSnapshot()
	w := &data.Workers[1]
	w.Name, w.EffectiveModel, w.Repository = strings.Repeat("W", 60), strings.Repeat("M", 60), strings.Repeat("R", 60)
	w.RequestIDs = []string{"old-check", "old-one", "old-two", "old-read", "interrupted", "latest"}
	w.LatestRequestID, w.Role, w.Commit = "latest", "writing", "auto"
	data.Requests["old-check"] = core.Request{Status: "completed", Check: &core.CheckRun{Status: "failed"}, ResultRead: true}
	data.Requests["old-one"] = core.Request{Status: "failed"}
	data.Requests["old-two"] = core.Request{Status: "failed"}
	data.Requests["old-read"] = core.Request{Status: "failed", ResultRead: true}
	data.Requests["interrupted"] = core.Request{Status: "interrupted"}
	for _, tc := range []struct {
		name, request, worker, check, glyph, word, note, needs string
	}{
		{"passed retry", "completed", "ready", "passed", "◐", "completed", "prior interruption", "—"},
		{"unchecked retry", "completed", "ready", "", "◐", "completed", "prior interruption", "—"},
		{"failed check", "completed", "ready", "failed", "◐", "check failed · completed", "prior interruption", "—"},
		{"check error", "completed", "ready", "error", "◐", "check error · completed", "prior interruption", "—"},
		{"skipped check", "completed", "ready", "skipped", "◐", "check skipped · completed", "prior interruption", "—"},
		{"failed retry", "failed", "ready", "", "✕", "failed", "prior interruption", "—"},
		{"working", "working", "working", "", "●", "working", "prior interruption", "—"},
		{"approval", "working", "awaiting approval", "", "◉", "approval", "prior interruption", "approval"},
		{"question", "working", "awaiting answer", "", "◉", "answer", "prior interruption", "question"},
		{"canceled", "canceled", "ready", "", "○", "canceled", "prior interruption", "—"},
		{"interrupted", "interrupted", "ready", "", "○", "ready", "interrupted", "—"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w.Status = tc.worker
			r := core.Request{Status: tc.request}
			switch tc.worker {
			case "awaiting approval":
				r.Approvals = []core.Approval{{ID: "approval-latest", State: "pending", RequestedAt: psNow}}
			case "awaiting answer":
				r.Questions = []core.Question{{ID: "question-latest", State: "pending", RequestedAt: psNow}}
			}
			if tc.request != "interrupted" {
				r.WorktreeOutcome = "unknown"
			}
			if tc.check != "" {
				r.Check = &core.CheckRun{Status: tc.check, Error: "private check reason",
					Commands: []core.CheckCommandResult{{Command: "private command", Output: "private output"}}}
			}
			data.Requests["latest"] = r
			var out bytes.Buffer
			renderWorkerTable(&out, psRows(data), false)
			lines := psLines(&out)
			if len(lines) != 4 {
				t.Fatal(out.String())
			}
			heading := cellOffsets(lines[0])
			for _, line := range lines {
				if lipgloss.Width(line) > 100 || !slices.Equal(cellOffsets(line), heading) || strings.Contains(line, "\x1b") {
					t.Fatalf("unaligned or colored table:\n%s", out.String())
				}
			}
			cells := cellsOf(lines[2])
			if len(cells) != 9 || cells[0] != "BBBBBBBB" || !strings.HasPrefix(cells[5], tc.glyph+" ") ||
				!strings.Contains(cells[5], tc.word) || !strings.HasSuffix(cells[5], " · "+tc.note) ||
				cells[7] != tc.needs || cells[8] != "✕2" || strings.Contains(out.String(), "private") ||
				(tc.check == "" || tc.check == "passed") && strings.Contains(cells[5], "check ") {
				t.Fatalf("unexpected table:\n%s", out.String())
			}
		})
	}

	w.Status = "ready"
	data.Requests["old-one"] = core.Request{Status: "failed", ResultRead: true}
	data.Requests["old-two"] = core.Request{Status: "failed", ResultRead: true}
	data.Requests["latest"] = core.Request{Status: "completed", ResultRead: true}
	var out bytes.Buffer
	renderWorkerTable(&out, psRows(data), false)
	checkTable(t, psLines(&out), len(data.Workers))
	if text := out.String(); !strings.Contains(text, "○ completed") || strings.Contains(text, "OLD") || strings.Contains(text, "check failed") {
		t.Fatal(text)
	}
}

func TestPSFiltersRetryHistoryOnModernAndLegacyServices(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "overview"
		if legacy {
			name = "snapshot fallback"
		}
		t.Run(name, func(t *testing.T) {
			root := psStateDirectory(t)
			t.Setenv("CLAUDE_CODE_SESSION_ID", "retry-reader")
			t.Setenv("CODEX_THREAD_ID", "")
			t.Setenv("BETTER_ORCHESTRATOR_REPO", "")
			owner := local.CurrentConversationID()
			data := psSnapshot()
			w := &data.Workers[1]
			w.Name, w.RunLabel, w.OwnerID = "retried", "audit", owner
			w.RequestIDs, w.LatestRequestID = []string{"old", "new"}, "new"
			data.Requests["old"] = core.Request{Status: "failed", Error: "private old failure"}
			data.Requests["new"] = core.Request{Status: "completed", ResultRead: true, Check: &core.CheckRun{Status: "passed"}}
			data.Workers[0].OwnerID = owner
			data.Workers[2].RunLabel = w.RunLabel
			var service *psService
			if legacy {
				service = startPSSession(t, root, local.SharedSessionID, data)
			} else {
				service = startPSHandler(t, root, local.SharedSessionID, func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/ps" {
						http.NotFound(w, r)
						return
					}
					_ = json.NewEncoder(w).Encode(data.WorkerOverview())
				})
			}
			var out bytes.Buffer
			if err := runPS(t.Context(), []string{"--mine", "--run", "audit"}, &out, psClock); err != nil {
				t.Fatal(err)
			}
			if text := out.String(); !strings.Contains(text, "○ completed") || !strings.Contains(text, "✕1") ||
				strings.Contains(text, "private old failure") || strings.Contains(text, "durations") || strings.Contains(text, "review-07") {
				t.Fatal(text)
			}
			want := []string{"GET /ps"}
			if legacy {
				want = append(want, "GET /snapshot")
			}
			if got := service.sent(); !slices.Equal(got, want) {
				t.Fatalf("ps sent %q, want %q", got, want)
			}
		})
	}
}

func TestPSRetryHistoryIgnoresACanceledReadersLateSnapshot(t *testing.T) {
	t.Run("unread failure", func(t *testing.T) { testPSLateRetrySnapshot(t, false) })
	t.Run("recorded WIP", func(t *testing.T) { testPSLateRetrySnapshot(t, true) })
}

func testPSLateRetrySnapshot(t *testing.T, staleWIP bool) {
	t.Helper()
	root := psStateDirectory(t)
	t.Setenv("BETTER_ORCHESTRATOR_REPO", "")
	data := psSnapshot()
	worker := &data.Workers[1]
	worker.RequestIDs, worker.LatestRequestID = []string{"old", "new"}, "new"
	data.Requests["old"] = core.Request{Status: "failed"}
	data.Requests["new"] = core.Request{Status: "completed"}
	if staleWIP {
		worker.Role, worker.Commit, worker.LatestRequestID = "writing", "auto", "old"
		data.Requests["old"] = core.Request{Status: "failed", WIPCommit: strings.Repeat("a", 40)}
	}
	stale := data.WorkerOverview()
	old := data.Requests["old"]
	old.ResultRead = true
	data.Requests["old"] = old
	worker.LatestRequestID = "new"
	fresh := data.WorkerOverview()
	entered, release, sent := make(chan struct{}), make(chan struct{}), make(chan struct{})
	freshStarted := make(chan struct{}, 2)
	defer close(release)
	var reads atomic.Int32
	service := startPSHandler(t, root, local.SharedSessionID, func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
				return
			case <-freshStarted:
			}
			_ = json.NewEncoder(w).Encode(stale)
			close(sent)
			return
		}
		freshStarted <- struct{}{}
		select {
		case <-sent:
			_ = json.NewEncoder(w).Encode(fresh)
		case <-release:
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan psTestResult, 1)
	go func() { first <- callPSForTest(ctx) }()
	awaitPSValue(t, entered)
	cancel()
	if got := awaitPSValue(t, first); got.err == nil || !strings.Contains(got.err.Error(), "canceled") || got.output != "" {
		t.Fatalf("canceled reader: %+v", got)
	}
	readers := make(chan psTestResult, 2)
	for range 2 {
		go func() { readers <- callPSForTest(t.Context()) }()
	}
	for range 2 {
		if got := awaitPSValue(t, readers); got.err != nil || !strings.Contains(got.output, "◐ completed") ||
			strings.Contains(got.output, "✕1") || strings.Contains(got.output, "WIP saved") {
			t.Errorf("fresh reader saw a stale outcome or stale attention: %+v", got)
		}
	}
	if got := service.sent(); !slices.Equal(got, []string{"GET /ps", "GET /ps", "GET /ps"}) {
		t.Fatalf("ps sent %q", got)
	}
}

func TestPSKeepsApprovalAndLargeFailureCountsWithinWidth(t *testing.T) {
	rows := psRows(psSnapshot())
	const outcome = "◐ check skipped · completed · prior interruption"
	rows[1].state, rows[1].stateMinimum = outcome, lipgloss.Width(outcome)
	for _, count := range []string{"✕100", "✕10000"} {
		rows[1].olderFailures = count
		var out bytes.Buffer
		renderWorkerTable(&out, rows, false)
		lines := psLines(&out)
		if !strings.Contains(lines[2], outcome) || !strings.HasSuffix(lines[2], count) || !strings.Contains(lines[3], "approval") {
			t.Fatal(out.String())
		}
		for _, line := range lines {
			if lipgloss.Width(line) > psWidth || !slices.Equal(cellOffsets(line), cellOffsets(lines[0])) {
				t.Fatalf("misaligned table or width %d exceeds %d:\n%s", lipgloss.Width(line), psWidth, out.String())
			}
		}
	}
}
