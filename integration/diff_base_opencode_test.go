package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestInstalledOpenCodeReadsTheDiffSnapshot(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	var sequence atomic.Int32
	var readOutput, outsideOutput atomic.Value
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeOpenCodeFixtureFile(t, outside, "outside-the-snapshot\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}
		var payload struct {
			Messages []struct {
				Role       string
				Content    json.RawMessage
				ToolCallID string `json:"tool_call_id"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "decode provider request", http.StatusBadRequest)
			return
		}

		var path string
		for _, message := range payload.Messages {
			if message.Role == "user" && path == "" {
				path = snapshotPath(string(message.Content))
			}
			if message.Role == "tool" && message.ToolCallID == "read-snapshot" {
				readOutput.Store(string(message.Content))
			}
			if message.Role == "tool" && message.ToolCallID == "read-outside" {
				outsideOutput.Store(string(message.Content))
			}
		}

		role, finish := map[string]any{"role": "assistant"}, "stop"
		switch {
		case path == "":
			// OpenCode's title request carries no task.
			role["content"] = "Title"
		case readOutput.Load() == nil || outsideOutput.Load() == nil:
			id, target := "read-snapshot", filepath.Join(path, "committed.patch")
			if readOutput.Load() != nil {
				id, target = "read-outside", outside
			}
			arguments, _ := json.Marshal(map[string]string{"path": target})
			role["tool_calls"] = []any{map[string]any{"index": 0, "id": id, "type": "function",
				"function": map[string]string{"name": "read", "arguments": string(arguments)}}}
			finish = "tool_calls"
		default:
			role["content"] = "Read the snapshot."
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenCodeChunk(w, int(sequence.Add(1)), role, nil)
		writeOpenCodeChunk(w, int(sequence.Add(1)), map[string]any{}, finish)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	profile := t.TempDir()
	configPath := filepath.Join(profile, "open-profile.json")
	config := fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"OpenAI-compatible fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true}}}}}
	}`, server.URL+"/v1")
	writeOpenCodeFixtureFile(t, configPath, config)
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", "")
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-test-provider-credential")
	h := newSessionFixture(t)
	first := diffBaseHistory(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--diff-base", "HEAD~1", "--task", "Review the last commit.")
	result := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != "Read the snapshot." {
		t.Fatalf("OpenCode result = %+v", result)
	}
	output, _ := readOutput.Load().(string)
	if !strings.Contains(output, diffBaseMarker) {
		t.Fatalf("OpenCode's read of the snapshot returned %q, want the patch", output)
	}
	// The grant covers the snapshot and nothing else outside the checkout.
	if blocked, _ := outsideOutput.Load().(string); strings.Contains(blocked, "outside-the-snapshot") || !strings.Contains(blocked, "rejected") {
		t.Fatalf("OpenCode's read outside the checkout and the snapshot returned %q, want a rejection", blocked)
	}
	if status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID); status.DiffBase == nil || status.DiffBase.BaseCommit != first {
		t.Fatalf("status diff_base = %+v", status.DiffBase)
	}
}
