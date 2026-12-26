package local

import (
	"net/http"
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
		{name: "newer evidence schema", reason: "service 2", version: jointCheckVersion + 1},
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
	pid := 1
	var calls []string
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/service":
			writeJSON(w, http.StatusOK, ServiceIdentity{PID: pid, JointCheckVersion: jointCheckVersion})
		case "/workers":
			writeJSON(w, http.StatusOK, workers)
		case "/requests/request_b/changes", "/requests/request_revised/changes":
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
	pid++
	if _, err := r.inspect(t.Context()); err == nil || !strings.Contains(err.Error(), "service changed") {
		t.Fatalf("replacement service supplied evidence: %v", err)
	}
	if !slices.Equal(calls, []string{"GET /service", "GET /workers", "GET /requests/request_b/changes", "GET /requests/request_revised/changes", "GET /service", "GET /service"}) {
		t.Fatalf("expected read-only inspection of the selected latest requests, got %v", calls)
	}
}
