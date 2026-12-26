package local

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWorkerOverviewIsUserOnlyAndKeepsBothClientVersionsWorking(t *testing.T) {
	service := snapshotHistory(t, 2, 2, 50_000)
	userHandler := serverFor(service, user).Handler
	coordinatorHandler := serverFor(service, coordinator).Handler
	if got := requestSnapshot(t, coordinatorHandler, workerOverviewPath); got.Code != http.StatusNotFound {
		t.Fatalf("coordinator socket returned HTTP %d for the overview", got.Code)
	}
	wire := requestSnapshot(t, userHandler, workerOverviewPath)
	if wire.Code != http.StatusOK || wire.Body.Len() > 5_000 {
		t.Fatalf("overview returned HTTP %d and %d bytes for 400 KB of history", wire.Code, wire.Body.Len())
	}
	for _, field := range []string{`"task"`, `"reply"`, `"tool_groups"`, `"command"`, `"output"`} {
		if strings.Contains(wire.Body.String(), field) {
			t.Errorf("overview exposed %s: %s", field, wire.Body)
		}
	}

	const id = "request_00_00"
	ctx := t.Context()
	client := &Client{http: &http.Client{Transport: handlerTransport{userHandler}}, actor: user}
	overview, err := client.SnapshotForPS(ctx, "Audit & review")
	if err != nil || len(overview.Workers) != 2 || len(overview.Requests) != 4 ||
		overview.Requests[id].Status != "completed" || overview.Requests[id].Reply != "" {
		t.Fatalf("new client's overview: %+v, %v", overview, err)
	}
	assertFull := func(view core.Snapshot, err error) {
		t.Helper()
		if err != nil || len(view.Workers) != 2 || len(view.Requests[id].Reply) != 50_000 ||
			len(view.Requests[id].ToolGroups) != 1 || len(view.Requests[id].ToolGroups[0].Output) != 50_000 {
			t.Fatalf("legacy snapshot missing history: %d workers, %d reply bytes, %v",
				len(view.Workers), len(view.Requests[id].Reply), err)
		}
	}
	assertFull(client.SnapshotForRun(ctx, "Audit & review"))

	var paths []string
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Query().Get("run") != "Audit & review" {
			t.Errorf("route %s lost the run filter: %s", r.URL.Path, r.URL.RawQuery)
		}
		if r.URL.Path == workerOverviewPath {
			http.NotFound(w, r)
			return
		}
		userHandler.ServeHTTP(w, r)
	})}
	fallback, err := client.SnapshotForPS(ctx, "Audit & review")
	if err != nil || len(fallback.Workers) != 2 || len(fallback.Requests) != 4 ||
		fallback.Requests[id].Status != "completed" || fallback.Requests[id].Reply != "" {
		t.Fatalf("new client's legacy overview: %+v, %v", fallback, err)
	}
	if !slices.Equal(paths, []string{workerOverviewPath, "/snapshot"}) {
		t.Errorf("fallback requests = %v", paths)
	}
}

func TestWorkerOverviewFailureDoesNotFetchFullHistory(t *testing.T) {
	var paths []string
	client := &Client{http: &http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})}}, actor: user}
	if _, err := client.SnapshotForPS(t.Context(), ""); err == nil {
		t.Error("ps accepted an unavailable overview")
	}
	if !slices.Equal(paths, []string{workerOverviewPath}) {
		t.Errorf("requests after an overview failure = %v", paths)
	}
}
