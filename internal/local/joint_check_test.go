package local

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestJointCheckRefusesMissingAndIncompatibleServiceVersions(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		version      int
		missingRoute bool
	}{
		{name: "legacy without identity", reason: "too old", missingRoute: true},
		{name: "legacy without capability", reason: "service 0"},
		{name: "legacy joint-check", reason: "service 1", version: 1},
		{name: "without required cases", reason: "service 2", version: 2},
		{name: "without combined review", reason: "service 3", version: 3},
		{name: "missing instance", reason: "did not identify", version: jointCheckVersion},
		{name: "newer evidence schema", reason: "service 5", version: jointCheckVersion + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), coordinator)
			var paths []string
			client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.Path)
				if tc.missingRoute {
					http.NotFound(w, r)
					return
				}
				writeJSON(w, http.StatusOK, ServiceIdentity{PID: 1, JointCheckVersion: tc.version})
			})}
			r := jointCheckReader{client: client, workerIDs: []string{"worker_a", "worker_b"}}
			if _, err := r.inspect(t.Context()); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected a version hint containing %q, got %v", tc.reason, err)
			}
			if !slices.Equal(paths, []string{"GET /service"}) {
				t.Fatalf("incompatible client received evidence: %v", paths)
			}
		})
	}
}

func TestJointCheckInspectionUsesLatestSelectedRequestsAndRejectsServiceReplacement(t *testing.T) {
	workers := core.WorkerList{Workers: []core.Worker{
		{ID: "worker_a", Role: "writing", LatestRequestID: "request_revised", Worktree: &core.Worktree{Path: "/a", Branch: "a", BaseCommit: "base"}},
		{ID: "worker_b", Role: "writing", LatestRequestID: "request_b", Worktree: &core.Worktree{Path: "/b", Branch: "b", BaseCommit: "base"}},
		{ID: "worker_unselected", Role: "writing", LatestRequestID: "request_unselected"},
	}}
	client := clientForDirectory(t.TempDir(), coordinator)
	instance := "first"
	var calls []string
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/service":
			writeJSON(w, http.StatusOK, ServiceIdentity{PID: 1, JointCheckVersion: jointCheckVersion, JointCheckInstance: instance})
		case "/workers":
			writeJSON(w, http.StatusOK, workers)
		case "/v2/requests/request_b/changes", "/v2/requests/request_revised/changes":
			worker := workers.Workers[0]
			if strings.Contains(r.URL.Path, "request_b") {
				worker = workers.Workers[1]
			}
			worktree := worker.Worktree
			writeJSON(w, http.StatusOK, core.RequestChanges{WorkerID: worker.ID, RequestID: worker.LatestRequestID,
				Worktree: core.WorktreeChanges{Path: worktree.Path, Branch: worktree.Branch, BaseCommit: worktree.BaseCommit}})
		default:
			t.Errorf("unexpected inspection call %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})}
	r := jointCheckReader{client: client, workerIDs: []string{"worker_b", "worker_a"}}
	changes, err := r.inspect(t.Context())
	if err != nil || len(changes) != 2 || changes[0].RequestID != "request_b" || changes[1].RequestID != "request_revised" {
		t.Fatalf("inspected %+v: %v", changes, err)
	}
	instance = "replacement-with-same-pid"
	if _, err := r.inspect(t.Context()); err == nil || !strings.Contains(err.Error(), "service changed") {
		t.Fatalf("replacement service supplied evidence: %v", err)
	}
	if !slices.Equal(calls, []string{"GET /service", "GET /workers", "GET /v2/requests/request_b/changes", "GET /v2/requests/request_revised/changes", "GET /service", "GET /service"}) {
		t.Fatalf("expected read-only inspection of the selected latest requests, got %v", calls)
	}
}

func TestJointCheckRefusesWriterGrantsFromList(t *testing.T) {
	writer := core.Worker{ID: "writer-b", Role: "writing", LatestRequestID: "request-b",
		Worktree: &core.Worktree{Path: "/writer-b", Branch: "writer-b", BaseCommit: "base"}}
	writer.EnvFile = "/fixture/test.env"
	writer.AllowLocalhost = []int{12345}
	writer.ReadPaths = []string{"/fixture/read-only"}
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/service":
			writeJSON(w, http.StatusOK, ServiceIdentity{PID: 1, JointCheckVersion: jointCheckVersion, JointCheckInstance: "fixture"})
		case "/workers":
			writeJSON(w, http.StatusOK, core.WorkerList{Workers: []core.Worker{writer}})
		default:
			t.Errorf("granted writer reached request inspection: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})}
	reader := jointCheckReader{client: client, workerIDs: []string{writer.ID}}
	_, err := reader.inspect(t.Context())
	if err == nil {
		t.Fatal("joint-check accepted writer-specific grants")
	}
	for _, want := range []string{writer.ID, writer.LatestRequestID, "--env-file", "--allow-localhost", "--read-path"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("scope error is missing %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "/fixture/") {
		t.Fatalf("scope error disclosed grant paths: %v", err)
	}
}

func TestJointReviewRefusesStaleOrMissingInstanceBeforeAdmission(t *testing.T) {
	server := serverFor(nil, coordinator)
	for _, body := range []string{`{}`, `{"instance":"previous-service"}`, `{"instance":"previous-service","version":3}`} {
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v4/joint-review", strings.NewReader(body)))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "incompatible joint-check") {
			t.Fatalf("older or replaced service: %d %s", rec.Code, rec.Body)
		}
	}
}

func TestJointReviewRefusesClientPatchAndTree(t *testing.T) {
	server := serverFor(nil, coordinator)
	for _, body := range []string{`{"evidence":{"tree":"altered"}}`, `{"evidence":{"committed":{"patch":"altered"}}}`} {
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v4/joint-review", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("client-supplied evidence accepted by decoder: %d %s", rec.Code, rec.Body)
		}
	}
}

func TestJointReviewRefusesIncompleteServiceReply(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	root := t.TempDir()
	workers := core.WorkerList{Workers: []core.Worker{
		{ID: "first", Role: "writing", LatestRequestID: "one", Worktree: &core.Worktree{Path: "/a", Branch: "a", BaseCommit: "base"}},
		{ID: "second", Role: "writing", LatestRequestID: "two", Worktree: &core.Worktree{Path: "/b", Branch: "b", BaseCommit: "base"}},
	}}
	posted := false
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/service":
			writeJSON(w, http.StatusOK, ServiceIdentity{JointCheckVersion: jointCheckVersion, JointCheckInstance: "current"})
		case "/workers":
			writeJSON(w, http.StatusOK, workers)
		case "/v2/requests/one/changes", "/v2/requests/two/changes":
			selected := workers.Workers[0]
			if strings.Contains(r.URL.Path, "two") {
				selected = workers.Workers[1]
			}
			writeJSON(w, http.StatusOK, core.RequestChanges{WorkerID: selected.ID, RequestID: selected.LatestRequestID,
				Worktree: core.WorktreeChanges{Path: selected.Worktree.Path, Branch: selected.Worktree.Branch, BaseCommit: "base"}})
		case "/v4/joint-review":
			posted = true
			writeJSON(w, http.StatusOK, core.JointCheckReport{ChecksPassed: true, ReadyForDecision: true, Tree: "bogus", CombinedReview: &core.Review{Status: "clean"}})
		default:
			t.Fatal(r.URL.Path)
		}
	})}
	report, err := client.JointCheck(t.Context(), root, []string{"first", "second"}, core.JointReviewOptions{SubmissionID: "pair"})
	if !posted || err == nil || report.ReadyForDecision {
		t.Fatalf("incomplete service response: %+v %v", report, err)
	}
}
