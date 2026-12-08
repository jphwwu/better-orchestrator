package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// TestInstalledOpenCodeResumesItsFullConversationAfterRestart drives the
// installed OpenCode CLI against a scripted provider. After a service
// restart the worker's first follow-up reaches the model inside the original
// native session: the provider sees the first request as conversation
// history, no excerpts stand in for it, and OpenCode's storage still holds
// the one session the worker has always owned.
func TestInstalledOpenCodeResumesItsFullConversationAfterRestart(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	var mu sync.Mutex
	var conversations []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}
		var payload struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "decode provider request", http.StatusBadRequest)
			return
		}
		var conversation strings.Builder
		for _, message := range payload.Messages {
			conversation.WriteString(message.Role + ": " + string(message.Content) + "\n")
		}
		if !strings.Contains(conversation.String(), "Reply with only the title") {
			mu.Lock()
			conversations = append(conversations, conversation.String())
			mu.Unlock()
		}

		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenCodeChunk(w, 1, map[string]any{"role": "assistant", "content": "Resume check complete."}, nil)
		writeOpenCodeChunk(w, 1, map[string]any{}, "stop")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	profile := t.TempDir()
	database := filepath.Join(t.TempDir(), "native-login.db")
	configPath := filepath.Join(profile, "open-profile.json")
	writeOpenCodeFixtureFile(t, configPath, fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"OpenAI-compatible fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true}}}}}
	}`, server.URL+"/v1"))
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", database)
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-test-provider-credential")
	h := newSessionFixture(t)

	// Creating one session up front sets up the native database the way the
	// other installed-storage tests do.
	setup := exec.Command(binary, "--standalone", "api", "session.create", "--data",
		`{"title":"`+unrelatedSessionTitle+`","model":{"providerID":"fixture","id":"reviewer"}}`)
	setup.Dir = filepath.Dir(database)
	setup.Env = append(os.Environ(),
		"TMPDIR="+filepath.Dir(database),
		"XDG_CACHE_HOME="+filepath.Join(filepath.Dir(database), "cache"),
		"XDG_STATE_HOME="+filepath.Join(filepath.Dir(database), "state"),
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
	)
	if output, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("create the native database: %v\n%s", err, output)
	}

	const marker = "Remember the code word pomegranate."
	worker := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", marker)
	if result := cliJSON[core.Request](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("first request = %+v", result)
	}
	native := cliJSON[core.WorkerList](h, "list").Workers[0].NativeSessionID
	if native == "" || nativeSessions(t, database, native) != 1 {
		t.Fatalf("the worker session %q is not in the native storage", native)
	}

	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()

	follow := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "What was the code word?")
	if result := cliJSON[core.Request](h, "wait", follow.RequestID); result.Status != "completed" {
		t.Fatalf("resumed request = %+v", result)
	}

	if listed := cliJSON[core.WorkerList](h, "list").Workers[0]; listed.NativeSessionID != native || len(listed.AbandonedSessionIDs) != 0 {
		t.Fatalf("the worker did not keep its session: %+v", listed)
	}
	if nativeSessions(t, database, native) != 1 {
		t.Fatal("the resumed session left the native storage")
	}

	mu.Lock()
	defer mu.Unlock()
	last := conversations[len(conversations)-1]
	if !strings.Contains(last, "What was the code word?") {
		t.Fatalf("the follow-up did not reach the model: %s", last)
	}
	if !strings.Contains(last, marker) || !strings.Contains(last, "Resume check complete.") {
		t.Errorf("the model did not see the earlier conversation of the resumed session: %s", last)
	}
	if strings.Contains(last, "Excerpts from this worker's prior conversation") {
		t.Errorf("a resumed session must not receive excerpts: %s", last)
	}
}
