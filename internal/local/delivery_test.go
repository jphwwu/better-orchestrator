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

func TestWorkerOwnerMetadataIsVisibleInTUISnapshotButListShowsOnlyTheLabel(t *testing.T) {
	state := t.TempDir()
	record := `{"worker":{"id":"worker_old","role":"read-only","repository":` +
		strconv.Quote(t.TempDir()) + `},"request":{"worker_id":"worker_old","request_id":"request_old",
		"status":"completed","task":"Original task"},"worker_owner":"abcdefgh1234","worker_owner_label":"Owner directory"}`
	if err := os.WriteFile(filepath.Join(state, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}

	fetch := func(actor role, path string) map[string]json.RawMessage {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		serverFor(service, actor).Handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", path, response.Code, response.Body)
		}

		var body struct{ Workers []map[string]json.RawMessage }
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Workers) != 1 {
			t.Fatalf("%s did not return one worker: %s (%v)", path, response.Body, err)
		}
		return body.Workers[0]
	}

	listed := fetch(coordinator, "/workers")
	if listed["owner_id"] != nil || string(listed["owner_label"]) != `"Owner directory"` {
		t.Fatalf("coordinator list must show the owner label and withhold the owner ID: %+v", listed)
	}
	snapshot := fetch(user, "/snapshot")
	if string(snapshot["owner_id"]) != `"abcdefgh1234"` || string(snapshot["owner_label"]) != `"Owner directory"` {
		t.Fatalf("TUI snapshot lost recovered owner metadata: %+v", snapshot)
	}
}

func TestCoordinatorDoesNotReceiveWorkerOwnersFromSnapshot(t *testing.T) {
	state := t.TempDir()
	record := `{"worker":{"id":"worker_old","role":"read-only","repository":` +
		strconv.Quote(t.TempDir()) + `},"request":{"worker_id":"worker_old","request_id":"request_old",
		"status":"completed","task":"Original task"},"worker_owner":"abcdefgh1234","worker_owner_label":"Owner directory"}`
	if err := os.WriteFile(filepath.Join(state, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/snapshot", nil)
	response := httptest.NewRecorder()
	serverFor(service, coordinator).Handler.ServeHTTP(response, request)

	if response.Code == http.StatusOK || strings.Contains(response.Body.String(), "abcdefgh1234") {
		t.Fatalf("coordinator snapshot exposed worker owners: %d %s", response.Code, response.Body)
	}
}

func TestCoordinatorClientSendsOnlyTheCallingConversationOwner(t *testing.T) {
	const session = "39a5211b-6257-4ee7-9e13-cdc133e85319"
	const label = "Owning project · café"
	directory := filepath.Join(t.TempDir(), label)
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(directory)
	t.Setenv(stateDirectoryEnv, t.TempDir())

	for _, test := range []struct {
		name, claude, codex, id, label string
	}{
		{"Claude", session, "", "fa25ff892451349b41e6ae", label},
		{"Codex", "", session, "145f7914d01e96f3859154", "Codex · " + label + " · 145f7914"},
		{"unidentified shell", "", "", "", ""},
		{"ambiguous nested launch", session, "nested-thread", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_SESSION_ID", test.claude)
			t.Setenv("CODEX_THREAD_ID", test.codex)
			client, err := CoordinatorClient()
			if err != nil {
				t.Fatal(err)
			}

			client.http.Transport = autostartProbe(func(request *http.Request) (*http.Response, error) {
				if got := request.Header.Get(workerOwnerHeader); got != test.id {
					t.Errorf("owner ID = %q, want %q", got, test.id)
				}

				if got := request.Header.Get(workerOwnerLabelHeader); got != test.label {
					t.Errorf("owner label = %q, want %q", got, test.label)
				}

				response := httptest.NewRecorder()
				writeJSON(response, http.StatusOK, core.RequestStatus{})
				return response.Result(), nil
			})

			if _, err := client.Status(t.Context(), "request", false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCodexOwnerUsesTheThreadAcrossDirectories(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "first")
	first := currentConversation().owner("/one/project")
	moved := currentConversation().owner("/another/checkout")
	if moved.OwnerID != first.OwnerID || moved.OwnerLabel == first.OwnerLabel {
		t.Fatalf("same thread after changing directories: %+v then %+v", first, moved)
	}

	t.Setenv("CODEX_THREAD_ID", "second")
	second := currentConversation().owner("/one/project")
	if second.OwnerID == first.OwnerID || second.OwnerLabel == first.OwnerLabel {
		t.Fatalf("two threads in one directory: %+v and %+v", first, second)
	}
}

func TestWaitAnyDeliversRecoveredCodexRequestOnlyToItsThread(t *testing.T) {
	const rawID = "39a5211b-6257-4ee7-9e13-cdc133e85319"
	state := t.TempDir()
	record := `{"worker":{"id":"worker_old","role":"read-only","repository":` + strconv.Quote(t.TempDir()) + `},
		"request":{"worker_id":"worker_old","request_id":"request_old","status":"completed","task":"Inspect"},
		"worker_owner":"145f7914d01e96f3859154","delivered":false}`
	if err := os.WriteFile(filepath.Join(state, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}

	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}

	handler := serverFor(service, coordinator).Handler
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	t.Setenv(stateDirectoryEnv, state)
	t.Setenv(autostartEnv, "1")
	wait := func(claude, codex string) ([]core.CoordinatorRequest, error) {
		t.Helper()
		t.Setenv("CLAUDE_CODE_SESSION_ID", claude)
		t.Setenv("CODEX_THREAD_ID", codex)
		client, err := CoordinatorClient()
		if err != nil {
			t.Fatal(err)
		}

		client.http.Transport = autostartProbe(func(request *http.Request) (*http.Response, error) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response.Result(), nil
		})
		bundle, err := client.WaitAny(ctx, false, "", 0)
		return bundle.Results, err
	}

	if _, err := wait(rawID, ""); err == nil || !strings.Contains(err.Error(), "owns no workers") {
		t.Fatalf("Claude session with the same raw ID: %v", err)
	}

	results, err := wait("", rawID)
	if err != nil || len(results) != 1 || results[0].RequestID != "request_old" {
		t.Fatalf("Codex delivery = %+v, %v", results, err)
	}
}

func TestDeliveryWaitReturnsCallerErrors(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := serverFor(service, coordinator).Handler

	for _, test := range []struct {
		name, owner string
		status      int
	}{
		{name: "missing session", status: http.StatusBadRequest},
		{name: "no owned worker", owner: "owner", status: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/deliveries/wait?confirm=true", nil)
			if test.owner != "" {
				request.Header.Set(workerOwnerHeader, test.owner)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != test.status {
				t.Fatalf("wait response = HTTP %d, want %d: %s", response.Code, test.status, response.Body)
			}
		})
	}
}

func TestWaitAnyReturnsStoredRoleAndApprovalSettingsForFailedStarts(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	state := t.TempDir()
	record := `{"worker":{"id":"worker_failed","role":"writing","ask_approvals":true,"runtime":"opencode",
		"profile":"writer","model":"provider/model","effort":"high","startup_failed":true,"worktree_removed":true},
		"request":{"worker_id":"worker_failed","request_id":"request_failed","status":"failed","error":"Runtime failed to start."},
		"worker_owner":"conversation","delivered":false}`
	if err := os.WriteFile(filepath.Join(state, "request_failed.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := serverFor(service, coordinator).Handler
	client := clientForDirectory(state, coordinator)
	client.workerOwner.OwnerID = "conversation"
	client.http.Transport = autostartProbe(func(request *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Result(), nil
	})

	bundle, err := client.WaitAny(t.Context(), false, "", 0)
	results := bundle.Results
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].RequestID != "request_failed" {
		t.Fatalf("delivery = %+v", results)
	}
	got := results[0]
	if got.Role != "writing" || !got.AskApprovals || got.Runtime != core.RuntimeOpenCode ||
		got.Profile != "writer" || got.Model != "provider/model" || got.Effort != "high" || !got.WorktreeRemoved {
		t.Fatalf("failed-start worker settings = %+v", got.RequestWorkerStatus)
	}
}
