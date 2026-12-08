package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const silenceActivityPrefix = "No answer from the model provider for "

// silenceAfterTwoSeconds lets the service show a silent model provider after
// two seconds instead of two minutes.
func silenceAfterTwoSeconds(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_SILENCE_THRESHOLD", "2s")
}

func latestActivity(h *harness, workerID string) string {
	h.t.Helper()
	list := cliJSON[struct {
		Workers []struct {
			ID             string `json:"id"`
			LatestActivity string `json:"latest_activity"`
		} `json:"workers"`
	}](h, "list")
	for _, worker := range list.Workers {
		if worker.ID == workerID {
			return worker.LatestActivity
		}
	}

	return ""
}

// waitForSilence waits for the worker to show the silence. The runtime takes
// a moment to start before the clock of the threshold even matters.
func waitForSilence(t *testing.T, h *harness, workerID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	pollUntilContext(t, ctx, func() bool { return strings.HasPrefix(latestActivity(h, workerID), silenceActivityPrefix) })
}

// holdUntilReleased makes a scripted model handler wait without sending
// anything, and returns the function that lets it go. The cleanup releases the
// handler before the harness closes the model server.
func holdUntilReleased(t *testing.T) (wait func(), release func()) {
	t.Helper()
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)

	return func() { <-gate }, release
}

func TestCodexWorkerShowsAModelProviderThatAcceptsTheRequestAndStaysSilent(t *testing.T) {
	silenceAfterTwoSeconds(t)
	wait, release := holdUntilReleased(t)
	harness := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		wait()
		scriptedReply(w, r)
	}))

	receipt := cliJSON[testReceipt](harness, "start", "--repo", harness.repo, "--task", "Review this repository.")
	waitForSilence(t, harness, receipt.WorkerID)

	status := cliJSON[core.RequestStatus](harness, "status", receipt.RequestID)
	if status.Status != "working" || status.ModelSilence == nil || !strings.HasPrefix(status.ModelSilence.Message, silenceActivityPrefix) ||
		status.ModelSilence.Seconds < 1 {
		t.Fatalf("status of a request whose provider is silent = %+v, silence %+v", status, status.ModelSilence)
	}

	release()
	result := cliJSON[testRequest](harness, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != reply {
		t.Fatalf("want the reply once the provider answers, got %+v", result)
	}
	if current := latestActivity(harness, receipt.WorkerID); strings.HasPrefix(current, silenceActivityPrefix) {
		t.Fatalf("the worker still shows the silence after the answer: %q", current)
	}
}

func TestInstalledOpenCodeWorkerShowsAModelProviderThatStopsMidStreamAndClearsItOnTheNextOutput(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)
	silenceAfterTwoSeconds(t)
	wait, release := holdUntilReleased(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}

		// The provider streams a first chunk and then stops answering.
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenCodeChunk(w, 1, map[string]any{"role": "assistant", "content": "First half. "}, nil)
		w.(http.Flusher).Flush()
		wait()
		writeOpenCodeChunk(w, 1, map[string]any{"content": "Second half."}, nil)
		writeOpenCodeChunk(w, 1, map[string]any{}, "stop")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	defer release()

	profile := t.TempDir()
	configPath := filepath.Join(profile, "open-profile.json")
	writeOpenCodeFixtureFile(t, configPath, fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"OpenAI-compatible fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true}}}}}
	}`, server.URL+"/v1"))
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", "")
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-test-provider-credential")
	h := newSessionFixture(t)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Review the README.")
	waitForSilence(t, h, receipt.WorkerID)

	status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
	if status.Status != "working" || status.ModelSilence == nil || !strings.HasPrefix(status.ModelSilence.Message, silenceActivityPrefix) {
		t.Fatalf("status of a request whose provider is silent = %+v, silence %+v", status, status.ModelSilence)
	}

	release()
	result := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if result.Status != "completed" || !strings.Contains(result.Reply, "Second half.") {
		t.Fatalf("want the whole reply once the provider answers, got %+v", result)
	}
	if current := latestActivity(h, receipt.WorkerID); strings.HasPrefix(current, silenceActivityPrefix) {
		t.Fatalf("the worker still shows the silence after the answer: %q", current)
	}
	encoded, _ := json.Marshal(status.ModelSilence)
	t.Logf("status reported %s", encoded)
}

func TestInstalledClaudeCodeWorkerShowsAModelProviderThatAcceptsTheRequestAndStaysSilent(t *testing.T) {
	silenceAfterTwoSeconds(t)
	wait, release := holdUntilReleased(t)
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		wait()
		claudeSSE(w, request.Model, 1, "end_turn", claudePacket{"type": "text", "text": "Inspected the checkout."})
	})

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review the checkout.")
	waitForSilence(t, h, receipt.WorkerID)

	status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
	if status.Status != "working" || status.ModelSilence == nil || !strings.HasPrefix(status.ModelSilence.Message, silenceActivityPrefix) {
		t.Fatalf("status of a request whose provider is silent = %+v, silence %+v", status, status.ModelSilence)
	}

	release()
	result := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != "Inspected the checkout." {
		t.Fatalf("want the reply once the provider answers, got %+v", result)
	}
	if current := latestActivity(h, receipt.WorkerID); strings.HasPrefix(current, silenceActivityPrefix) {
		t.Fatalf("the worker still shows the silence after the answer: %q", current)
	}
}
