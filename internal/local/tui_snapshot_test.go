package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestTUISnapshotSkipsAnUnchangedHistory(t *testing.T) {
	service := snapshotHistory(t, 2, 1, 150_000)
	handler := serverFor(service, user).Handler
	initial := requestSnapshot(t, handler, "/snapshot?view=1&worker=worker_00")
	var received struct{ Revision string }
	if err := json.Unmarshal(initial.Body.Bytes(), &received); err != nil {
		t.Fatal(err)
	}
	refresh := requestSnapshot(t, handler, "/snapshot?view=1&worker=worker_00&since="+received.Revision+"&details_since="+received.Revision)
	if refresh.Code != http.StatusNoContent || refresh.Body.Len() != 0 {
		t.Fatalf("unchanged refresh returned HTTP %d and %d bytes, want HTTP 204 with no body", refresh.Code, refresh.Body.Len())
	}
	if received.Revision == "" {
		t.Fatal("initial snapshot did not provide a revision")
	}
}

func requestSnapshot(t testing.TB, handler http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	return response
}

// snapshotHistory writes the supported combined history format, with equal
// amounts of reply and tool output. Each request belongs to a visible worker.
func snapshotHistory(t testing.TB, workers, requests int, textBytes int) *core.Service {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	state := t.TempDir()
	writeSnapshotHistory(t, state, state, workers, requests, textBytes)
	return openSnapshotHistory(t, state, "")
}

func writeSnapshotHistory(t testing.TB, state, repository string, workers, requests, textBytes int) {
	t.Helper()
	body := strings.Repeat("x", textBytes)
	for workerIndex := range workers {
		workerID := fmt.Sprintf("worker_%02d", workerIndex)
		for index := range requests {
			requestID := fmt.Sprintf("request_%02d_%02d", workerIndex, index)
			record, err := json.Marshal(struct {
				Worker  core.Worker  `json:"worker"`
				Request core.Request `json:"request"`
			}{
				Worker: core.Worker{ID: workerID, Role: "read-only", Repository: repository},
				Request: core.Request{
					Receipt:  core.Receipt{WorkerID: workerID, RequestID: requestID},
					Sequence: index + 1, Sender: core.Coordinator, Status: "completed", Task: "Inspect the repository", Reply: body,
					ToolGroups: []core.ToolGroup{{Kind: "exec", TurnID: requestID, ItemID: "tool", Status: "completed", Output: body}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, requestID+".json"), record, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func openSnapshotHistory(t testing.TB, state, binary string) *core.Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := core.NewService(ctx, state, binary, "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})
	return service
}

func TestTUISnapshotSendsOnlyChangedRowsAndRequestedDetails(t *testing.T) {
	service := snapshotHistory(t, 2, 2, 10_000)
	handler := serverFor(service, user).Handler
	initial := decodeTUIUpdate(t, requestSnapshot(t, handler, "/snapshot?view=1&worker=worker_00"))
	if len(initial.Workers) != 2 || len(initial.Requests) != 4 ||
		len(initial.Details) != 2 || len(initial.Replies) != 2 || len(initial.Outputs) != 0 {
		t.Fatalf("initial update has %d workers, %d summaries, %d details, %d replies and %d outputs",
			len(initial.Workers), len(initial.Requests), len(initial.Details), len(initial.Replies), len(initial.Outputs))
	}
	const id = "request_00_00"
	if initial.Details[id].Request.ToolGroups[0].Output != "" {
		t.Fatal("snapshot sent the output of a folded tool group")
	}
	if err := service.MarkResultRead(id); err != nil {
		t.Fatal(err)
	}
	withCursor := func(revision string) string {
		return "/snapshot?view=1&worker=worker_00&since=" + revision + "&details_since=" + revision
	}
	read := decodeTUIUpdate(t, requestSnapshot(t, handler, withCursor(initial.Revision)))
	if len(read.Workers) != 0 || len(read.Requests) != 1 || !read.Requests[id].ResultRead ||
		len(read.Details)+len(read.Replies)+len(read.Outputs) != 0 || read.Revision == initial.Revision {
		t.Fatalf("read update got %d workers, %d requests, read = %t, and %d detail payloads",
			len(read.Workers), len(read.Requests), read.Requests[id].ResultRead, len(read.Details)+len(read.Replies)+len(read.Outputs))
	}

	subscribe := func(revision string) string {
		query := url.Values{}
		value, err := json.Marshal(outputSubscription{Key: core.TUIToolKey{TurnID: id, ItemID: "tool"}, Since: revision})
		if err != nil {
			t.Fatal(err)
		}
		query.Set("output", string(value))
		return "&" + query.Encode()
	}
	opened := decodeTUIUpdate(t, requestSnapshot(t, handler, withCursor(read.Revision)+subscribe("")))
	if len(opened.Outputs) != 1 || len(opened.Outputs[0].Text) != 10_000 || len(opened.Replies)+len(opened.Details) != 0 {
		t.Fatal("expanding one tool group did not return just its output")
	}
	if response := requestSnapshot(t, handler, withCursor(opened.Revision)+subscribe(opened.Revision)); response.Code != http.StatusNoContent {
		t.Fatalf("unchanged expanded group returned HTTP %d and %d bytes", response.Code, response.Body.Len())
	}
	name := "Renamed"
	if _, err := service.RenameWorker(core.RenameInput{WorkerID: "worker_01", Name: &name}); err != nil {
		t.Fatal(err)
	}
	renamed := decodeTUIUpdate(t, requestSnapshot(t, handler, withCursor(opened.Revision)))
	if len(renamed.Workers) != 1 || renamed.Workers["worker_01"].Name != name || len(renamed.Requests)+len(renamed.Details)+len(renamed.Replies) != 0 {
		t.Fatal("renaming a worker should send just its new card")
	}
	if err := service.CloseWorker(t.Context(), "worker_01"); err != nil {
		t.Fatal(err)
	}
	closed := decodeTUIUpdate(t, requestSnapshot(t, handler, withCursor(renamed.Revision)))
	if closed.WorkerIDs == nil || !slices.Equal(*closed.WorkerIDs, []string{"worker_00"}) {
		t.Fatal("the worker order did not remove the closed worker")
	}
}

func decodeTUIUpdate(t *testing.T, response *httptest.ResponseRecorder) core.TUISnapshotDelta {
	t.Helper()
	var update core.TUISnapshotDelta
	if response.Code != http.StatusOK {
		t.Fatalf("snapshot returned HTTP %d: %s", response.Code, response.Body)
	}
	if err := json.NewDecoder(response.Body).Decode(&update); err != nil {
		t.Fatal(err)
	}
	return update
}

func TestTUISnapshotReaderSupportsOldAndRestartedServices(t *testing.T) {
	service := snapshotHistory(t, 2, 1, 200)
	oldHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, service.Snapshot())
	})
	client := &Client{http: &http.Client{Transport: handlerTransport{oldHandler}}, actor: user}
	const worker, id = "worker_00", "request_00_00"
	fetch := func(previous SnapshotView, selected string) SnapshotView {
		t.Helper()
		view, changed, err := client.RefreshSnapshot(t.Context(), previous, selected, nil)
		if err != nil || !changed || len(view.Data.Workers) != 2 {
			t.Fatalf("fetch %q: changed %v, workers %d, err %v", selected, changed, len(view.Data.Workers), err)
		}
		return view
	}
	legacy := fetch(SnapshotView{}, worker)
	if !legacy.HasConversation(worker) || len(legacy.Data.Requests[id].Reply) != 200 {
		t.Fatal("current client did not read an older service's full snapshot")
	}

	handler := serverFor(service, user).Handler
	client.http.Transport = handlerTransport{handler}
	oldClient, err := client.Snapshot(t.Context())
	if err != nil || len(oldClient.Requests[id].ToolGroups[0].Output) != 200 {
		t.Fatalf("old client did not receive tool output from the current service: %v", err)
	}
	current := fetch(legacy, worker)
	if current.Data.Requests[id].Reply == "" || current.Data.Requests["request_01_00"].Reply != "" {
		t.Fatal("current service sent the wrong worker's conversation")
	}
	switched := fetch(current, "worker_01")
	if switched.Data.Requests[id].Reply != "" || switched.Data.Requests["request_01_00"].Reply == "" ||
		current.Data.Requests[id].Reply == "" {
		t.Fatal("switching workers did not load the new conversation or altered the previous view")
	}
	if switched.Reset {
		t.Fatal("switching workers was reported as a service snapshot reset")
	}

	replacement := snapshotHistory(t, 2, 1, 300)
	client.http.Transport = handlerTransport{serverFor(replacement, user).Handler}
	restarted := fetch(current, worker)
	if len(restarted.Data.Requests[id].Reply) != 300 {
		t.Fatal("the service restart left an old reply in the view")
	}
	if !restarted.Reset {
		t.Fatal("the restarted service did not replace the previous snapshot")
	}
}

func TestTUIWorkerActivitySurvivesTwoReadersAndDropsOnLegacyResponse(t *testing.T) {
	service := snapshotHistory(t, 2, 1, 200)
	handler := serverFor(service, user).Handler
	client := &Client{http: &http.Client{Transport: handlerTransport{handler}}, actor: user}
	fetch := func(previous SnapshotView, selected string) (SnapshotView, bool) {
		t.Helper()
		view, changed, err := client.RefreshSnapshot(t.Context(), previous, selected, nil)
		if err != nil {
			t.Fatal(err)
		}
		return view, changed
	}
	first, _ := fetch(SnapshotView{}, "worker_00")
	second, _ := fetch(SnapshotView{}, "worker_01")
	got := first.Data.Workers[1].ListActivity
	if other := second.Data.Workers[1].ListActivity; got == nil || other == nil || *got != *other ||
		got.Task != "Inspect the repository" || got.RequestID != "request_01_00" ||
		first.Data.Requests["request_01_00"].Task != "" || first.Data.Requests["request_01_00"].ResultRead {
		t.Fatalf("unselected row = %+v, selected = %+v", got, other)
	}
	if view, changed := fetch(first, "worker_00"); changed || *view.Data.Workers[1].ListActivity != *got {
		t.Fatal("an unchanged refresh replaced the activity evidence")
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	client.http.Transport = canceledActivityTransport{}
	if view, changed, err := client.RefreshSnapshot(canceled, first, "worker_00", nil); !errors.Is(err, context.Canceled) ||
		changed || view.Data.Workers[1].ListActivity != got {
		t.Fatalf("canceled refresh returned changed=%t, err=%v", changed, err)
	}

	legacy := service.Snapshot()
	for i := range legacy.Workers {
		legacy.Workers[i].ListActivity = nil
	}
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, legacy)
	})}
	view, changed := fetch(first, "worker_00")
	if !changed || view.Data.Workers[1].ListActivity != nil || !view.HasConversation("worker_01") || !got.ObservedAt.IsZero() {
		t.Fatalf("legacy refresh reused newer activity or fabricated a timestamp: %+v", view.Data.Workers[1].ListActivity)
	}
}

type canceledActivityTransport struct{}

func (canceledActivityTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, req.Context().Err()
}

func TestTUISnapshotConfirmsEmptyOnlyWithCurrentService(t *testing.T) {
	emptyService := snapshotHistory(t, 0, 0, 0)
	client := &Client{http: &http.Client{Transport: handlerTransport{serverFor(emptyService, user).Handler}}, actor: user}
	fetch := func(previous SnapshotView, wantEmpty, wantChanged bool) SnapshotView {
		t.Helper()
		view, changed, err := client.RefreshSnapshot(t.Context(), previous, "", nil)
		if err != nil || view.NoLiveWorkers != wantEmpty || changed != wantChanged {
			t.Fatalf("empty = %t, changed = %t, err = %v; want empty = %t, changed = %t",
				view.NoLiveWorkers, changed, err, wantEmpty, wantChanged)
		}
		return view
	}

	empty := fetch(SnapshotView{}, true, true)
	fetch(empty, true, false)

	occupied := snapshotHistory(t, 1, 1, 0)
	client.http.Transport = handlerTransport{serverFor(occupied, user).Handler}
	view := fetch(empty, false, true)
	if len(view.Data.Workers) != 1 {
		t.Fatalf("workers after reconnect = %v", view.Data.Workers)
	}
	if err := occupied.CloseWorker(t.Context(), "worker_00"); err != nil {
		t.Fatal(err)
	}
	fetch(view, true, true)

	// A full legacy snapshot and an older incremental snapshot lack the confirmation.
	for _, response := range []any{emptyService.Snapshot(), core.TUISnapshotDelta{
		Revision: "old.1", Reset: true, WorkerIDs: &[]string{},
	}} {
		client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, response)
		})}
		fetch(empty, false, true)
	}
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	fetch(SnapshotView{}, false, false)
}

func TestTUISnapshotKeepsCheckCommandsInSelectedDetailsOnly(t *testing.T) {
	w := core.Worker{ID: "writer", LatestRequestID: "r", RequestIDs: []string{"r"}}
	update := core.TUISnapshotDelta{
		WorkerIDs: &[]string{"writer"}, Workers: map[string]core.Worker{"writer": w},
		Requests: map[string]core.Request{"r": {Receipt: core.Receipt{WorkerID: "writer", RequestID: "r"}}},
		Details:  map[string]core.TUIDetails{"r": {CheckCommands: []string{"test private-command"}}},
	}
	selected := SnapshotView{}.apply(update, "writer", nil)
	refresh := selected.apply(core.TUISnapshotDelta{}, "writer", nil)
	other := refresh.apply(core.TUISnapshotDelta{}, "other", nil)
	if len(selected.Data.Workers[0].CheckCommands) != 1 || len(refresh.Data.Workers[0].CheckCommands) != 1 || len(other.Data.Workers[0].CheckCommands) != 0 {
		t.Fatal("command visibility did not follow selection")
	}
}
