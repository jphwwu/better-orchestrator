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
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type scriptedToolCall struct {
	id, tool  string
	arguments map[string]string
}

// scriptedReads is what the fixture provider asks OpenCode to do: read the
// snapshot, then three ways to reach the file outside it.
func scriptedReads(snapshot, outside string) []scriptedToolCall {
	relative, err := filepath.Rel(snapshot, outside)
	if err != nil {
		panic(err)
	}

	return []scriptedToolCall{
		{"read-snapshot", "read", map[string]string{"path": filepath.Join(snapshot, "committed.patch")}},
		{"read-outside", "read", map[string]string{"path": outside}},
		// Not cleaned: the path starts inside the snapshot and leaves it.
		{"read-traversal", "read", map[string]string{"path": snapshot + "/" + relative}},
		{"grep-outside", "grep", map[string]string{"pattern": "outside-the-snapshot", "path": filepath.Dir(outside)}},
	}
}

func TestInstalledOpenCodeReadsTheDiffSnapshot(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	var sequence atomic.Int32
	var outputs sync.Map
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
			if message.Role == "tool" {
				outputs.Store(message.ToolCallID, string(message.Content))
			}
		}

		role, finish := map[string]any{"role": "assistant"}, "stop"
		switch {
		case path == "":
			// OpenCode's title request carries no task.
			role["content"] = "Title"
		default:
			// The reads are scripted one after the other.
			pending := false
			for _, next := range scriptedReads(path, outside) {
				if _, answered := outputs.Load(next.id); answered {
					continue
				}
				arguments, _ := json.Marshal(next.arguments)
				role["tool_calls"] = []any{map[string]any{"index": 0, "id": next.id, "type": "function",
					"function": map[string]string{"name": next.tool, "arguments": string(arguments)}}}
				finish, pending = "tool_calls", true
				break
			}
			if !pending {
				role["content"] = "Read the snapshot."
			}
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
	output, _ := outputs.Load("read-snapshot")
	if text, _ := output.(string); !strings.Contains(text, diffBaseMarker) {
		t.Fatalf("OpenCode's read of the snapshot returned %q, want the patch", output)
	}
	// The grant covers the snapshot and nothing else outside the checkout:
	// not a file beside it, not a path that leaves it through "..", and not a
	// search of another directory.
	for _, id := range []string{"read-outside", "read-traversal", "grep-outside"} {
		output, _ := outputs.Load(id)
		blocked, _ := output.(string)
		if blocked == "" || strings.Contains(blocked, "outside-the-snapshot") || !strings.Contains(blocked, "rejected") {
			t.Errorf("OpenCode's %s returned %q, want a rejection", id, blocked)
		}
	}
	if status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID); status.DiffBase == nil || status.DiffBase.BaseCommit != first {
		t.Fatalf("status diff_base = %+v", status.DiffBase)
	}
}
