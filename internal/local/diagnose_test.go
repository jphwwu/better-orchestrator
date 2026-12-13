package local

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const diagnoseRecord = `{"worker":{"id":"fixture","role":"read-only","runtime":"opencode","closed":true},"request":{"worker_id":"fixture","request_id":"request_fixture","status":"canceled","canceled_by":{"source":"coordinator","action":"cancel"},"runtime_record":{"kind":"export","path":"/nonexistent/runtime-records/request_fixture.json"}}}`

func diagnoseService(t *testing.T) *core.Service {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "request_fixture.json"), []byte(diagnoseRecord), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// The route carries what the service says, and the coordinator alone may ask.
func TestDiagnosisRouteAnswersWhatTheServiceDiagnoses(t *testing.T) {
	service := diagnoseService(t)
	want, err := service.Diagnose("request_fixture")
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)

	response := httptest.NewRecorder()
	serverFor(service, coordinator).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/requests/request_fixture/diagnosis", nil))

	var got core.Diagnosis
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)
	if response.Code != http.StatusOK || string(gotJSON) != string(wantJSON) || got.SessionRecord.Kind != "export" || got.SessionRecord.Exists {
		t.Fatalf("diagnosis response %d: %s", response.Code, response.Body.String())
	}
}

func TestDiagnosisRouteSaysSoForAnUnknownRequestAndHidesFromTheUser(t *testing.T) {
	service := diagnoseService(t)
	for _, tt := range []struct {
		actor role
		path  string
		want  int
	}{
		{coordinator, "/requests/request_unknown/diagnosis", http.StatusNotFound},
		{user, "/requests/request_fixture/diagnosis", http.StatusNotFound},
	} {
		response := httptest.NewRecorder()
		serverFor(service, tt.actor).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if response.Code != tt.want {
			t.Errorf("%s %s = %d, want %d: %s", tt.actor, tt.path, response.Code, tt.want, response.Body.String())
		}
	}
}

// An older service has no diagnose route and answers a bare 404; the client
// says to update it. An unknown request ID keeps its own error.
func TestDiagnoseOnAnOlderServiceSaysToUpdateTheService(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.NotFoundHandler()}

	_, err := client.Diagnose(t.Context(), "request_1")
	if err == nil || !strings.Contains(err.Error(), "update the service") {
		t.Fatalf("diagnose on an older service = %v", err)
	}
}

func TestDiagnoseOfAnUnknownRequestKeepsItsOwnError(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{serverFor(diagnoseService(t), coordinator).Handler}

	_, err := client.Diagnose(t.Context(), "request_unknown")
	if err == nil || !strings.Contains(err.Error(), "request not found") || strings.Contains(err.Error(), "update the service") {
		t.Fatalf("diagnose of an unknown request = %v", err)
	}
}

// A private session keeps its own service.log, so diagnose has the lines of
// its requests as the shared service's log has.
func TestPrivateSessionLogsToItsOwnServiceLog(t *testing.T) {
	// Leave room for the session's socket paths.
	root, err := os.MkdirTemp("/tmp", "bo-log-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv(stateDirectoryEnv, root)
	var elsewhere strings.Builder
	previous := log.Writer()
	log.SetOutput(&elsewhere)
	defer log.SetOutput(previous)

	err = ServeSession(t.Context(), "codex", SessionOptions{ID: "diagnose-session"}, func(context.Context, *core.Service, *Session) error {
		log.Printf("request request_x (worker worker_y): kept the export")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(root, "sessions", "diagnose-session", "service.log"))
	if err != nil || !strings.Contains(string(data), "request request_x (worker worker_y): kept the export") {
		t.Fatalf("session service.log = %q, %v", data, err)
	}
	if !strings.Contains(elsewhere.String(), "kept the export") {
		t.Fatalf("the logger no longer writes where it did: %q", elsewhere.String())
	}
	if log.Writer() != io.Writer(&elsewhere) {
		t.Fatal("the logger was not restored when the session ended")
	}
}
