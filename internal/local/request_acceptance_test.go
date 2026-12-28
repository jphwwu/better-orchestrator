package local

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type disconnectedInspector struct{ *httptest.ResponseRecorder }

func (disconnectedInspector) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestRequestAcceptanceInspectionsNeverConfirmDelivery(t *testing.T) {
	dir := t.TempDir()
	const record = `{"worker":{"id":"fixture","role":"read-only","closed":true},"worker_owner":"owner","delivered":false,"request":{"worker_id":"fixture","request_id":"request_fixture","status":"completed","reply":"PASS"}}`
	if err := os.WriteFile(filepath.Join(dir, "request_fixture.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const path = "/requests/request_fixture/changes?patch=true"
	inspect := func(actor role, ctx context.Context) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		serverFor(service, actor).Handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		return response
	}
	aborted, stop := context.WithCancel(ctx)
	stop()
	serverFor(service, coordinator).Handler.ServeHTTP(disconnectedInspector{httptest.NewRecorder()},
		httptest.NewRequestWithContext(aborted, http.MethodGet, path, nil))
	inspect(user, ctx) // No response read and no acknowledgment.
	late := inspect(coordinator, ctx)
	first, err := service.WaitAnyBundle(ctx, "owner", "", 0)
	if err != nil || len(first.Statuses) != 1 || first.Statuses[0].ResultRead || first.ID == "" {
		t.Fatalf("first delivery: %+v %v", first, err)
	}
	// A client that predates acceptance still reads its original fields.
	var old struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(late.Body.Bytes(), &old); err != nil || old.RequestID != "request_fixture" {
		t.Fatalf("older reader: %+v %v", old, err)
	}
	for _, response := range []*httptest.ResponseRecorder{inspect(user, ctx), late} {
		var got core.RequestChanges
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil || got.Acceptance.Ready || strings.Contains(response.Body.String(), "ack_id") {
			t.Fatalf("inspection: %d %s", response.Code, response.Body)
		}
		action := got.Acceptance.NextAction
		if !strings.Contains(action, "reply request_fixture") || !strings.Contains(action, "request_status") ||
			!strings.Contains(strings.Join(got.Acceptance.Blockers, " "), "read-only") ||
			strings.Contains(response.Body.String(), "Locate the assigned worktree") || strings.Contains(response.Body.String(), "new writer request") {
			t.Fatalf("reader diagnosis: %+v", got.Acceptance)
		}
	}
	replay, err := service.WaitAnyBundle(ctx, "owner", "", 0)
	if err != nil || replay.ID != first.ID || !replay.Repeat || len(replay.Statuses) != 1 || replay.Statuses[0].ResultRead {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	for range 2 {
		if err := service.AckDelivery("owner", false, replay.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRequestAcceptanceChecksOlderCaseEvidenceBeforeReportingFreshCheckout(t *testing.T) {
	const old = `{
		"request_id":"r","worktree":{"path":"/fixture","recovery":{},"revision":{"head":"head","tree":"tree"}},
		"transfer":{"match":"verified","tree":"tree","head_tree":"tree"},
		"required_cases":[{"version":"v1","command":"sh rate","input":"1","expected":"700"}],
		"acceptance":{"ready":true,"check_match":"verified","required_cases":"verified","next_action":"inspect"},
		"check":{"status":"passed","revision":{"head":"head","tree":"tree"},"commands":[
			{"command":"sh smoke","exit_code":0},
			{"command":"sh rate '1'","exit_code":0,"required_case":{"version":"v1","command":"sh rate","input":"1","expected":"700","status":"passed","actual":"700"}}
		]}}`
	for _, tc := range []struct {
		name, response string
		verified       bool
	}{
		{"complete", old, true},
		{"missing output", strings.Replace(old, `"actual":"700"`, `"actual":""`, 1), false},
		{"missing case", strings.Replace(old, `"required_case":`, `"unknown":`, 1), false},
		{"stale revision", strings.Replace(old, `"head":"head"`, `"head":"new"`, 1), false},
		{"missing check", strings.Replace(old, `"check":`, `"unknown":`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), coordinator)
			client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, tc.response)
			})}
			got, err := client.InspectRequestChanges(t.Context(), "r", false)
			a := got.Acceptance
			if err != nil || a.Ready != tc.verified || (a.RequiredCases == "verified") != tc.verified ||
				strings.Contains(a.ExecutionScope, "(verified)") != tc.verified {
				t.Fatalf("older service: %+v %v", a, err)
			}
		})
	}
}

func TestRequestAcceptanceRejectsOlderReadyWithoutKnownCheckout(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"request_id":"r","worktree":{"unavailable":"No assigned worktree","recovery":{},"revision":{"tree":"local"}},"transfer":{"match":"verified","tree":"local","head_tree":"local"},"acceptance":{"ready":true,"next_action":"accept"}}`)
	})}
	got, err := client.InspectRequestChanges(t.Context(), "r", true)
	if err != nil || got.Acceptance.Ready || !strings.Contains(got.Acceptance.NextAction, "Update") || got.Worktree.Path != "" {
		t.Fatalf("legacy response without a checkout: %+v %v", got, err)
	}
}

func TestRequestAcceptanceExplainsUntrackedNamesFromAnOlderService(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"request_id":"r","worktree":{"path":"/fixture","untracked":["new"],"recovery":{},"revision":{"tree":"local"}},"transfer":{"match":"verified","tree":"local","head_tree":"local"},"acceptance":{"ready":true,"next_action":"accept"}}`)
	})}
	got, err := client.InspectRequestChanges(t.Context(), "r", true)
	a := got.Acceptance
	if err != nil || a.Ready || !strings.Contains(strings.Join(a.Blockers, " "), "name only") ||
		!strings.HasPrefix(a.NextAction, "Update the service") ||
		strings.Count(a.NextAction, "without following symlinks") != 1 || !strings.Contains(a.NextAction, "verify transfer") {
		t.Fatalf("older service: %+v, %v", a, err)
	}
}

func TestRequestAcceptanceAgainstOlderService(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"request_id":"r","finish_match":"verified","review_match":"verified","review":{"status":"clean"}}`))
	})}
	got, err := client.InspectRequestChanges(t.Context(), "r", false)
	if err != nil || got.ReviewMatch != "verified" || got.Acceptance.Ready || !strings.Contains(got.Acceptance.NextAction, "Update") {
		t.Fatalf("legacy response: %+v %v", got, err)
	}
}

func TestRequestAcceptanceKeepsIndexSafeTUIPatchesWithoutReadiness(t *testing.T) {
	client := clientForDirectory(t.TempDir(), user)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/workers/w/changes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"unstaged":{"patch":"+fixture"}}`))
	})
	client.http.Transport = handlerTransport{mux}
	got, err := client.InspectFinishedWorktree(t.Context(), "w", "r")
	if err != nil || got.Worktree.Unstaged.Patch != "+fixture" || got.Acceptance.Ready {
		t.Fatalf("legacy worktree: %+v %v", got, err)
	}
}

func TestReviewCoverageRequiresCurrentService(t *testing.T) {
	var paths []string
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"review":{"status":"clean"},"worktree":{"recovery":{}},"acceptance":{"review_required":true,"review_verified":true,"ready":true,"next_action":"accept"}}`)
			return
		}
		http.NotFound(w, r)
	})}
	reviewer := core.ReviewerOptions{Runtime: core.RuntimeCodex}
	input := core.StartInput{Repository: "/fixture", Role: "writing", Task: "Review", Reviewer: reviewer}
	client.Start(t.Context(), input)
	client.PreviewWorkerStart(t.Context(), input.Options())
	client.Submit(t.Context(), core.SubmitInput{Profile: "review"})
	client.SubmitRun(t.Context(), core.SubmitInput{Reviewer: reviewer})
	client.StartIndependentReview(t.Context(), core.ReviewRequestInput{Reviewer: reviewer})
	client.Submit(t.Context(), core.SubmitInput{Task: "Review source: terms.md"})
	if strings.Join(paths, ",") != "/v5/workers,/v5/worker-start-preview,/v3/requests,/v3/runs/submit,/v3/requests/review,/v3/requests" {
		t.Errorf("older contract: %v", paths)
	}
	got, err := client.InspectRequestChanges(t.Context(), "r", false)
	if err != nil || got.Acceptance.Ready || !strings.Contains(got.Acceptance.NextAction, "Update") {
		t.Fatalf("uncovered review accepted: %+v %v", got.Acceptance, err)
	}
}

func TestRequestAcceptanceRejectsOlderReadyWithoutTransferEvidence(t *testing.T) {
	for _, actor := range []role{coordinator, user} {
		client := clientForDirectory(t.TempDir(), actor)
		client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"request_id":"r","check":{"status":"passed","revision":{"tree":"local"}},"worktree":{"recovery":{},"revision":{"tree":"local"}},"acceptance":{"ready":true,"check_match":"verified","next_action":"accept"}}`)
		})}
		got, err := client.InspectRequestChanges(t.Context(), "r", true)
		if err != nil || got.Acceptance.Ready || got.Check == nil || got.Check.Status != "passed" || !strings.Contains(got.Acceptance.NextAction, "Update the service") {
			t.Fatalf("older acceptance: %+v %v", got, err)
		}
	}
}

func TestInspectionsNeverAskLegacyServicesToRefreshTheIndex(t *testing.T) {
	client := clientForDirectory(t.TempDir(), user)
	mux := http.NewServeMux()
	legacyReads := 0
	legacy := func(w http.ResponseWriter, _ *http.Request) {
		legacyReads++
		io.WriteString(w, "{}")
	}
	mux.HandleFunc("GET /requests/r/changes", legacy)
	mux.HandleFunc("GET /workers/w/changes", legacy)
	client.http.Transport = handlerTransport{mux}
	ctx := t.Context()
	_, inspectErr := client.InspectRequestChanges(ctx, "r", true)
	_, tuiErr := client.InspectFinishedWorktree(ctx, "w", "r")
	_, summaryErr := client.WorktreeChangeSummary(ctx, "w")
	_, patchErr := client.WorktreeChanges(ctx, "w")
	for _, err := range []error{inspectErr, tuiErr, summaryErr, patchErr} {
		if err == nil || !strings.Contains(err.Error(), "older build") {
			t.Errorf("expected update advice, got %v", err)
		}
	}
	if legacyReads != 0 {
		t.Fatalf("made %d unsafe requests", legacyReads)
	}
}

func TestInspectionDoesNotRepeatAnOlderReaderCheckoutHint(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"request_id":"r","worktree":{"unavailable":"No assigned worktree"},"acceptance":{"ready":false,"blockers":["writing worktree unavailable","no check configured"],"next_action":"Locate the assigned worktree and inspect again."}}`)
	})}
	got, err := client.InspectRequestChanges(t.Context(), "r", true)
	a := got.Acceptance
	if err != nil || a.Ready || !strings.Contains(a.NextAction, "status r") || !strings.Contains(a.NextAction, "Update") ||
		strings.Contains(a.NextAction, "assigned worktree") || strings.Contains(strings.Join(a.Blockers, " "), "check configured") {
		t.Fatalf("older inspection: %+v, %v", a, err)
	}
}
