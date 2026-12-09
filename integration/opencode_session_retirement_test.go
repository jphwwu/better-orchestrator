package integration

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const unrelatedSessionTitle = "Unrelated native session"

// newInstalledOpenCodeStorage runs the installed OpenCode CLI against a
// scripted provider with its native database on disk. The database holds
// one session the orchestrator did not create.
func newInstalledOpenCodeStorage(t *testing.T) (*harness, string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	loginDatabase := filepath.Join(t.TempDir(), "native-login.db")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenCodeChunk(w, 1, map[string]any{"role": "assistant", "content": "Review complete."}, nil)
		writeOpenCodeChunk(w, 1, map[string]any{}, "stop")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	profile := t.TempDir()
	configPath := filepath.Join(profile, "open-profile.json")
	writeOpenCodeFixtureFile(t, configPath, fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"OpenAI-compatible fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true}}}}}
	}`, server.URL+"/v1"))
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", loginDatabase)
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-test-provider-credential")
	h := newSessionFixture(t)

	unrelated := exec.Command(binary, "--standalone", "api", "session.create", "--data",
		`{"title":"`+unrelatedSessionTitle+`","model":{"providerID":"fixture","id":"reviewer"}}`)
	unrelated.Dir = filepath.Dir(loginDatabase)
	unrelated.Env = append(os.Environ(),
		"TMPDIR="+filepath.Dir(loginDatabase),
		"XDG_CACHE_HOME="+filepath.Join(filepath.Dir(loginDatabase), "cache"),
		"XDG_STATE_HOME="+filepath.Join(filepath.Dir(loginDatabase), "state"),
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
	)
	if output, err := unrelated.CombinedOutput(); err != nil {
		t.Fatalf("create the unrelated OpenCode session: %v\n%s", err, output)
	}

	return h, loginDatabase
}

// storedSessions counts the sessions in the native database, split into
// those the orchestrator's workers created and the unrelated one.
func storedSessions(t *testing.T, database string) (workers, unrelated int) {
	t.Helper()

	count := func(condition string) int {
		stored, err := exec.Command("/usr/bin/sqlite3", "-batch", "-readonly", database,
			"SELECT count(*) FROM session_v2 WHERE "+condition).Output()
		if err != nil {
			t.Fatalf("query the native session storage: %v: %s", err, stored)
		}
		value, err := strconv.Atoi(strings.TrimSpace(string(stored)))
		if err != nil {
			t.Fatalf("parse the native session count %q: %v", stored, err)
		}
		return value
	}

	return count("title IS NOT '" + unrelatedSessionTitle + "'"), count("title = '" + unrelatedSessionTitle + "'")
}

func TestInstalledOpenCodeStartWithUnsupportedEffortLeavesNoStoredSession(t *testing.T) {
	h, database := newInstalledOpenCodeStorage(t)

	start := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--effort", "nonexistent", "--task", "Review with an unsupported effort.")
	result := cliJSON[core.Request](h, "wait", start.RequestID)
	if result.Status != "failed" || !strings.Contains(result.Error, "reasoning effort") {
		t.Fatalf("unsupported effort start = %+v", result)
	}

	if workers, unrelated := storedSessions(t, database); workers != 0 || unrelated != 1 {
		t.Fatalf("after the failed start: %d worker sessions, %d unrelated sessions", workers, unrelated)
	}
}

func TestInstalledOpenCodeCanceledStartLeavesNoStoredSession(t *testing.T) {
	h, database := newInstalledOpenCodeStorage(t)
	// Only the owning conversation may cancel the worker.
	h = inClaudeConversation(h, deliveryOwnerSession)

	start := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Review until canceled.")
	cliJSON[cancelReceipt](h, "cancel", start.WorkerID)
	if result := cliJSON[core.Request](h, "wait", start.RequestID); result.Status != "canceled" && result.Status != "completed" {
		t.Fatalf("canceled start = %+v", result)
	}

	// The cancel usually lands while OpenCode starts. When the start won the
	// race, closing the worker retires its session instead.
	if listed := cliJSON[core.WorkerList](h, "list"); len(listed.Workers) != 0 {
		t.Log("the start completed before the cancel arrived; closing the worker")
		if err := local.UserClientFor(local.SessionInfo{StateDir: h.stateDir}).CloseWorker(h.context, start.WorkerID); err != nil {
			t.Fatal(err)
		}
	}

	if workers, unrelated := storedSessions(t, database); workers != 0 || unrelated != 1 {
		t.Fatalf("after the canceled start: %d worker sessions, %d unrelated sessions", workers, unrelated)
	}
}

func TestInstalledOpenCodeClosedReadOnlyWorkerLeavesNoStoredSession(t *testing.T) {
	h, database := newInstalledOpenCodeStorage(t)

	start := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Review and finish.")
	if result := cliJSON[core.Request](h, "wait", start.RequestID); result.Status != "completed" {
		t.Fatalf("read-only request = %+v", result)
	}
	listing := cliJSON[core.WorkerList](h, "list")
	if len(listing.Workers) != 1 || listing.Workers[0].NativeSessionID == "" {
		t.Fatalf("the worker did not record its native session: %+v", listing)
	}
	native := listing.Workers[0].NativeSessionID
	if sessions := nativeSessions(t, database, native); sessions != 1 {
		t.Fatalf("the open worker's session is missing from the native storage: %d rows", sessions)
	}

	if err := local.UserClientFor(local.SessionInfo{StateDir: h.stateDir}).CloseWorker(h.context, start.WorkerID); err != nil {
		t.Fatal(err)
	}

	if sessions := nativeSessions(t, database, native); sessions != 0 {
		t.Fatalf("the closed worker's session survived: %d rows", sessions)
	}
	if workers, unrelated := storedSessions(t, database); workers != 0 || unrelated != 1 {
		t.Fatalf("after closing: %d worker sessions, %d unrelated sessions", workers, unrelated)
	}
}
