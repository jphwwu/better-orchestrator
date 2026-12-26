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
	const path = "/requests/request_fixture/changes"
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
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil || got.Acceptance.Ready || got.Acceptance.NextAction == "" || strings.Contains(response.Body.String(), "ack_id") {
			t.Fatalf("inspection: %d %s", response.Code, response.Body)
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

func TestRequestAcceptanceKeepsOlderTUIPatchesWithoutReadiness(t *testing.T) {
	client := clientForDirectory(t.TempDir(), user)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /workers/w/changes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"unstaged":{"patch":"+fixture"}}`))
	})
	client.http.Transport = handlerTransport{mux}
	got, err := client.InspectFinishedWorktree(t.Context(), "w", "r")
	if err != nil || got.Worktree.Unstaged.Patch != "+fixture" || got.Acceptance.Ready {
		t.Fatalf("legacy worktree: %+v %v", got, err)
	}
}
