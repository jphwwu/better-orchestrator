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

// finishedRequestService serves one finished, undelivered request of the
// conversation "conversation" through the coordinator routes.
func finishedRequestService(t *testing.T) http.Handler {
	t.Helper()
	state := t.TempDir()
	record := `{"worker":{"id":"worker_one","role":"read-only","repository":` + strconv.Quote(t.TempDir()) + `},
		"request":{"worker_id":"worker_one","request_id":"request_one","sequence":1,"sender":"coordinating agent","status":"completed","task":"Inspect","reply":"Done."},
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

// postDeliveryWait sends one wait for any reply of "conversation". A wait
// that blocks is cut off after a moment and answers with the deadline.
func postDeliveryWait(t *testing.T, handler http.Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	return serveWait(t, handler, http.MethodPost, "/deliveries/wait"+query)
}

// serveWait sends one wait of "conversation" to the handler. A wait that
// blocks is cut off after a moment and answers with the deadline.
func serveWait(t *testing.T, handler http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, method, path, nil)
	request.Header.Set(workerOwnerHeader, "conversation")
	response := httptest.NewRecorder()
	func() {
		// The handler aborts the answer of a wait cut off by its context.
		defer func() { _ = recover() }()
		handler.ServeHTTP(response, request)
	}()
	return response
}

func TestAWaitOfAClientThatCannotConfirmIsRefusedAndDeliversNothing(t *testing.T) {
	// The routes and queries of clients built before delivery bundles.
	for _, older := range []struct{ method, path string }{
		{http.MethodPost, "/deliveries/wait"},
		{http.MethodPost, "/deliveries/wait?question_events=true"},
		{http.MethodPost, "/deliveries/wait?question_events=true&stall_events=true"},
		{http.MethodGet, "/waits?ids=request_one"},
		{http.MethodGet, "/wait/request_one"},
		{http.MethodGet, "/wait/request_one?question_events=true"},
		{http.MethodGet, "/wait/request_one?reply_only=true&include_tool_groups=true&stall_events=true"},
	} {
		t.Run(older.method+" "+older.path, func(t *testing.T) {
			handler := finishedRequestService(t)

			refused := serveWait(t, handler, older.method, older.path)
			if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "cannot confirm") ||
				!strings.Contains(refused.Body.String(), "/mcp → Reconnect") || !strings.Contains(refused.Body.String(), "restart the session") {
				t.Fatalf("older client's wait = HTTP %d %s; want it refused with what to do", refused.Code, refused.Body)
			}

			var bundle BundleResponse
			if err := json.Unmarshal(postDeliveryWait(t, handler, "?confirm=true").Body.Bytes(), &bundle); err != nil ||
				len(bundle.Results) != 1 || bundle.Results[0].RequestID != "request_one" || bundle.Repeat {
				t.Fatalf("confirming wait after the refusal = %+v, %v; want the undelivered request in a new bundle", bundle, err)
			}
		})
	}
}

func TestADeliveryWaitWithConfirmReturnsABundleUntilItsAck(t *testing.T) {
	handler := finishedRequestService(t)

	var first BundleResponse
	if err := json.Unmarshal(postDeliveryWait(t, handler, "?confirm=true").Body.Bytes(), &first); err != nil ||
		first.BundleID == "" || first.Repeat || len(first.Results) != 1 {
		t.Fatalf("bundle = %+v, %v", first, err)
	}
	var again BundleResponse
	if err := json.Unmarshal(postDeliveryWait(t, handler, "?confirm=true").Body.Bytes(), &again); err != nil ||
		again.BundleID != first.BundleID || !again.Repeat {
		t.Fatalf("next wait = %+v, %v; want the bundle repeated", again, err)
	}
	if refused := postDeliveryWait(t, handler, "?confirm=true&ack=bundle_unknown"); refused.Code != http.StatusBadRequest ||
		!strings.Contains(refused.Body.String(), "never given that ack ID") {
		t.Fatalf("unknown ack = HTTP %d %s", refused.Code, refused.Body)
	}
	if confirmed := postDeliveryWait(t, handler, "?confirm=true&ack="+first.BundleID); !strings.Contains(confirmed.Body.String(), "deadline exceeded") {
		t.Fatalf("wait after the ack = HTTP %d %s; want it to block", confirmed.Code, confirmed.Body)
	}
}

func TestANewClientNamesTheUpdateWhenAnOlderServiceDeliversWithoutABundle(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.workerOwner.OwnerID = "conversation"
	client.http.Transport = autostartProbe(func(*http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		writeJSON(response, http.StatusOK, []core.CoordinatorRequest{{RequestID: "request_one", Status: "completed"}})
		return response.Result(), nil
	})
	var notice string
	previous := OlderServiceNotice
	OlderServiceNotice = func(message string) { notice = message }
	t.Cleanup(func() { OlderServiceNotice = previous })

	bundle, err := client.WaitAny(t.Context(), false, "", 20*time.Second)
	if err != nil || bundle.BundleID != "" || len(bundle.Results) != 1 || !strings.Contains(notice, "better-orchestrator update") {
		t.Fatalf("wait against an older service = %+v, %v, notice %q", bundle, err, notice)
	}
}
