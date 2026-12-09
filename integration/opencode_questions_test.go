package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// questionToolCall is what a model sends to ask the user two questions: a
// single choice and a multiple choice. OpenCode adds the custom answers itself.
const questionToolCall = `{"questions":[
	{"header":"Approach","question":"Which approach?","options":[
		{"label":"Safe","description":"Careful"},{"label":"Bold","description":"Fast"}]},
	{"header":"Extras","question":"Which extras?","multiple":true,"options":[
		{"label":"A","description":"First"},{"label":"B","description":"Second"}]}]}`

// TestInstalledOpenCodeQuestionFormsReturnTheUsersAnswers drives the installed
// OpenCode 2.4 CLI with a scripted provider. The provider calls OpenCode's
// question tool, OpenCode sends the form it builds for it as an ACP
// elicitation, the user answers in the TUI, and the provider receives the
// answers OpenCode turned back into the tool result.
func TestInstalledOpenCodeQuestionFormsReturnTheUsersAnswers(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	for _, scenario := range []struct {
		name  string
		keys  []string
		reply string
	}{
		{
			name: "chosen options",
			// The second option, then the first two options of the multiple choice.
			keys:  []string{"\x1b[B\r", " \x1b[B \r"},
			reply: `"Which approach?"="Bold", "Which extras?"="A, B"`,
		},
		{
			name: "custom answers",
			// The text row after the options, for the choice and for the multiple choice.
			keys:  []string{"\x1b[B\x1b[BHybrid\r", " \x1b[B\x1b[BOwn\r"},
			reply: `"Which approach?"="Hybrid", "Which extras?"="A, Own"`,
		},
		{
			name:  "skipped questions",
			keys:  []string{"\x1b[B\x1b[B\r", "\r"},
			reply: `"Which approach?"="Unanswered", "Which extras?"="Unanswered"`,
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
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
					Tools []struct{ Function struct{ Name string } }
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					http.Error(w, "decode provider request", http.StatusBadRequest)
					return
				}

				sequence := len(payload.Messages)
				message := map[string]any{"role": "assistant"}
				finish := "stop"
				switch {
				case !slices.ContainsFunc(payload.Tools, func(tool struct{ Function struct{ Name string } }) bool { return tool.Function.Name == "question" }):
					// The request that titles the conversation.
					message["content"] = "Questions"
				case payload.Messages[len(payload.Messages)-1].Role == "tool":
					var result string
					_ = json.Unmarshal(payload.Messages[len(payload.Messages)-1].Content, &result)
					message["content"] = "Tool result: " + result
				default:
					message["tool_calls"] = []any{map[string]any{"index": 0, "id": "ask-user", "type": "function",
						"function": map[string]string{"name": "question", "arguments": questionToolCall}}}
					finish = "tool_calls"
				}

				w.Header().Set("Content-Type", "text/event-stream")
				writeOpenCodeChunk(w, sequence, message, nil)
				writeOpenCodeChunk(w, sequence, map[string]any{}, finish)
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
			}))
			defer server.Close()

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

			session := connectMCP(h)
			receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
				"repository": h.repo, "runtime": "opencode", "task": "Ask the user two questions.",
			})
			var question core.Question
			pollUntilContext(t, h.context, func() bool {
				status := mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
				if status.Status == "failed" || status.Status == "completed" {
					t.Fatalf("worker ended before its question: %+v", status)
				}
				if len(status.Questions) != 1 || status.Questions[0].State != "pending" {
					return false
				}

				question = status.Questions[0]
				return true
			})

			// OpenCode's form: both questions are optional, each can take the user's own
			// answer, and the second one takes several options.
			if len(question.Prompts) != 2 {
				t.Fatalf("question prompts = %+v", question.Prompts)
			}
			approach, extras := question.Prompts[0], question.Prompts[1]
			if approach.ID != "q0" || approach.Header != "Approach" || approach.Question != "Which approach?" ||
				!approach.IsOther || !approach.Optional || approach.Multiple || len(approach.Options) != 2 ||
				approach.Options[1].Label != "Bold" || approach.Options[1].Answer() != "Bold" {
				t.Fatalf("approach prompt = %+v", approach)
			}
			if extras.ID != "q1" || extras.Header != "Extras" || !extras.IsOther || !extras.Optional || !extras.Multiple || len(extras.Options) != 2 {
				t.Fatalf("extras prompt = %+v", extras)
			}

			terminal := openTerminal(h)
			terminal.expect(h.context, t, "awaiting answer")
			terminal.typeKeys(t, "\x1bOR") // F3
			terminal.expect(h.context, t, "Which approach?")
			terminal.typeKeys(t, scenario.keys[0])
			terminal.expect(h.context, t, "Which extras?")
			terminal.typeKeys(t, scenario.keys[1])
			terminal.expect(h.context, t, "answered by the user in the TUI")

			result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
			if result.Status != "completed" || !strings.Contains(result.Reply, scenario.reply) {
				t.Fatalf("question request = %+v, want a reply with %s", result, scenario.reply)
			}
			if len(result.Questions) != 1 || result.Questions[0].State != "answered" {
				t.Fatalf("question state = %+v", result.Questions)
			}
		})
	}
}
