package local

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// runService serves one request of "conversation" in run-a that finished
// just now, through the coordinator routes.
func runService(t *testing.T) http.Handler {
	t.Helper()
	state := t.TempDir()
	finished, _ := json.Marshal(time.Now())
	record := `{"worker":{"id":"worker_one","role":"read-only","run_label":"run-a","repository":` + strconv.Quote(t.TempDir()) + `},
		"request":{"worker_id":"worker_one","request_id":"request_one","sequence":1,"sender":"coordinating agent","status":"completed",
		"task":"Inspect","reply":"Done.","finished_at":` + string(finished) + `},
		"worker_owner":"conversation","delivered":false}`
	if err := os.WriteFile(filepath.Join(state, "request_one.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return serverFor(service, coordinator).Handler
}

// postRunWait sends one wait for a run as owner; a wait that blocks is cut
// off after a moment.
func postRunWait(t *testing.T, handler http.Handler, owner, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, runWaitPath, strings.NewReader(body))
	if owner != "" {
		request.Header.Set(workerOwnerHeader, owner)
	}
	response := httptest.NewRecorder()
	func() {
		defer func() { _ = recover() }()
		handler.ServeHTTP(response, request)
	}()
	return response
}

func TestARunWaitReturnsAQuiescentRunsBundle(t *testing.T) {
	handler := runService(t)

	response := postRunWait(t, handler, "conversation", `{"run_label":"run-a","until_quiescent":true}`)
	var bundle core.RunBundle
	if err := json.Unmarshal(response.Body.Bytes(), &bundle); err != nil || bundle.BundleID == "" || !bundle.Quiescent ||
		bundle.WokeFor != core.WokeForQuiescent || len(bundle.Entries) != 1 || bundle.Entries[0].Reply != "Done." {
		t.Fatalf("run wait = HTTP %d %s, %v", response.Code, response.Body, err)
	}
}

func TestARunWaitIsRefusedWithoutAConversationOrForAnUnknownLabel(t *testing.T) {
	handler := runService(t)

	if response := postRunWait(t, handler, "", `{"run_label":"run-a"}`); response.Code != http.StatusBadRequest ||
		!strings.Contains(response.Body.String(), "conversation ID") {
		t.Fatalf("run wait without a conversation = HTTP %d %s", response.Code, response.Body)
	}
	if response := postRunWait(t, handler, "conversation", `{"run_label":"run-b"}`); response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "run-b") {
		t.Fatalf("run wait for an unknown label = HTTP %d %s", response.Code, response.Body)
	}
	if response := postRunWait(t, handler, "conversation", `{"debounce_seconds":-1}`); response.Code != http.StatusBadRequest {
		t.Fatalf("run wait with a negative debounce = HTTP %d %s", response.Code, response.Body)
	}
}

func TestAWaitForAnyReplyWithoutTheDebounceFieldReturnsAtOnce(t *testing.T) {
	handler := runService(t)

	if delayed := postDeliveryWait(t, handler, "?confirm=true&debounce_seconds=20"); !strings.Contains(delayed.Body.String(), "deadline exceeded") {
		t.Fatalf("debounced wait = HTTP %d %s; want it to hold the fresh result", delayed.Code, delayed.Body)
	}
	var bundle BundleResponse
	if err := json.Unmarshal(postDeliveryWait(t, handler, "?confirm=true").Body.Bytes(), &bundle); err != nil || len(bundle.Results) != 1 {
		t.Fatalf("wait without the field = %+v, %v; want the result at once", bundle, err)
	}
}

func TestANewClientsRunWaitNamesTheUpdateAgainstAnOlderService(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.workerOwner.OwnerID = "conversation"
	client.http.Transport = autostartProbe(func(*http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		http.NotFound(response, nil)
		return response.Result(), nil
	})

	_, err := client.WaitRun(t.Context(), core.RunWaitInput{RunLabel: "run-a", UntilQuiescent: true})
	if err == nil || !strings.Contains(err.Error(), "better-orchestrator update") {
		t.Fatalf("run wait against an older service = %v, want the update named", err)
	}
}

func TestARunWaitWithADebounceOutOfRangeIsABadRequest(t *testing.T) {
	handler := runService(t)

	response := postRunWait(t, handler, "conversation", `{"run_label":"run-a","debounce_seconds":100000}`)

	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "debounce_seconds must be between 0 and") {
		t.Fatalf("answer = %d %s, want a bad request naming the range", response.Code, response.Body)
	}
}
