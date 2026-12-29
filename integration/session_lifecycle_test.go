package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/reviewtest"
)

const (
	disconnectTask           = "Disconnect App Server during this task."
	missingAckTask           = "Withhold the turn/start acknowledgement."
	partialReply             = "Partial output before interruption."
	contextTask              = "Describe the prior request."
	independent              = "Keep this session available."
	pendingQuestionTask      = "Ask the user for an output format."
	disconnectedQuestionTask = "Ask for output format before disconnecting."
)

// independentReviewTaskPrefix is the fixed opening of the service's
// independent reviewer prompt (internal/core/review_panel.go).
const independentReviewTaskPrefix = "Independently review the implementation of the task below."

func TestFollowUpAfterAppServerDisconnect(t *testing.T) {
	h := newSessionFixture(t)
	initial := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", disconnectTask, "--submission-id", "disconnect")
	result := cliJSON[testRequest](h, "wait", initial.RequestID)
	if result.Status != "failed" || result.Reply != partialReply || !strings.Contains(result.Error, "disconnected") {
		t.Fatalf("disconnected request = %+v", result)
	}

	retry := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", disconnectTask, "--submission-id", "disconnect")
	if retry != initial {
		t.Fatalf("replayed receipt = %+v, want %+v", retry, initial)
	}

	followUp := cliJSON[testReceipt](h, "submit", "--worker", initial.WorkerID, "--task", contextTask)
	if result := cliJSON[testRequest](h, "wait", followUp.RequestID); result.Status != "completed" || result.Reply != "Prior failure and partial output recovered." {
		t.Fatalf("follow-up after disconnect = %+v", result)
	}
}

func TestCancelWhileAppServerWithholdsTurnStartAcknowledgement(t *testing.T) {
	h := newSessionFixture(t)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", missingAckTask)
	second := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
	if result := cliJSON[testRequest](h, "wait", second.RequestID); result.Status != "completed" || result.Reply != "Independent session ready." {
		t.Fatalf("independent request = %+v", result)
	}
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
	})

	queued := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Cancel this queued task.")
	cancel := cliJSON[cancelReceipt](h, "cancel", first.WorkerID)
	if len(cancel.Requests) != 2 || cancel.Requests[0] != first.RequestID || cancel.Requests[1] != queued.RequestID {
		t.Fatalf("canceled requests = %+v", cancel)
	}
	next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", contextTask)
	other := cliJSON[testReceipt](h, "submit", "--worker", second.WorkerID, "--task", independent)
	if result := cliJSON[testRequest](h, "wait", other.RequestID); result.Status != "completed" || result.Reply != "Independent session still available." {
		t.Fatalf("independent follow-up = %+v", result)
	}

	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Status == "canceled"
	})
	if result := cliJSON[testRequest](h, "status", first.RequestID); !strings.Contains(result.Error, "unable to confirm termination") {
		t.Fatalf("cancellation did not disclose that cleanup could not be confirmed: %+v", result)
	}
	if result := cliJSON[testRequest](h, "status", queued.RequestID); result.Status != "canceled" {
		t.Fatalf("queued request = %+v", result)
	}
	if result := cliJSON[testRequest](h, "wait", next.RequestID); result.Status != "completed" || result.Reply != "Prior cancellation and partial output recovered." {
		t.Fatalf("follow-up after cancellation = %+v", result)
	}
}

func newSessionFixture(t *testing.T) *harness {
	t.Helper()
	return newSessionFixtureWithHandler(t, http.NotFoundHandler())
}

func newSessionFixtureWithHandler(t *testing.T, handler http.Handler) *harness {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", binary)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")

	return newHarness(t, handler)
}

func serveSessionFixture() error {
	type packet map[string]any
	dec, enc := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var history, previousTask, unconfirmedModelTurn, soakToken string
	sessionFact := "No fixture detail."
	settings := modelSettings{Model: "fixture-model", Effort: "low"}
	inheritedModel := os.Getenv("BETTER_ORCHESTRATOR_TEST_INHERITED_MODEL") == "1"
	if inheritedModel {
		settings = modelSettings{Model: otherFixtureModel, Effort: "high"}
	}
	var githubTool bool
	var totalUsage int64
	mcpFixture, mcpConfig := os.Getenv("BETTER_ORCHESTRATOR_TEST_MCP_FIXTURE"), "config"
	var mcpThread mcpFixtureThread
	if mcpFixture != "" {
		path := filepath.Join(mcpFixture, fmt.Sprintf("process.%d", os.Getpid()))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			return err
		}
	}

	for {
		var request struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
			Params struct {
				Input          []struct{ Text string }
				Model          string
				Effort         string
				IncludeHidden  bool
				CWD            string
				ThreadID       string
				Detail         string
				Cursor         string
				Sandbox        string
				Permissions    string
				DynamicTools   []struct{ Name string }
				ApprovalPolicy string
				Config         json.RawMessage

				DeveloperInstructions string

				Items []struct{ Content []struct{ Text string } }
			}
		}
		if err := dec.Decode(&request); err != nil {
			return err
		}

		if request.Method == "" && string(request.ID) == "911" {
			var result struct {
				Answers map[string]struct{ Answers []string }
			}
			if err := json.Unmarshal(request.Result, &result); err != nil {
				return err
			}
			values := result.Answers["format"].Answers
			if len(values) != 1 {
				return fmt.Errorf("expected one format answer, got %v", values)
			}
			if soakToken != "" {
				if err := commitFromSoakAppServer(dec, enc, unconfirmedModelTurn, soakToken); err != nil {
					return err
				}
				soakToken = ""
			}

			if err := enc.Encode(packet{"method": "item/completed", "params": packet{
				"threadId": "thread", "turnId": unconfirmedModelTurn,
				"item": packet{"type": "agentMessage", "text": "Received: " + values[0]},
			}}); err != nil {
				return err
			}
			if err := enc.Encode(packet{"method": "turn/completed", "params": packet{
				"threadId": "thread", "turn": packet{"id": unconfirmedModelTurn, "status": "completed"},
			}}); err != nil {
				return err
			}
			unconfirmedModelTurn = ""
			continue
		}

		respond := func(result packet) error {
			return enc.Encode(packet{"id": request.ID, "result": result})
		}
		respondMCP := func(fallback packet, names ...string) error {
			if mcpFixture == "" {
				return respond(fallback)
			}
			for _, name := range names {
				data, err := os.ReadFile(filepath.Join(mcpFixture, name+".json"))
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					return err
				}
				var response packet
				if err := json.Unmarshal(data, &response); err != nil {
					return err
				}
				if problem, ok := response["error"]; ok {
					fmt.Fprintln(os.Stderr, problem)
				}
				response["id"] = request.ID
				return enc.Encode(response)
			}
			return respond(fallback)
		}
		switch request.Method {
		case "initialize":
			if err := respondMCP(packet{}, "initialize"); err != nil {
				return err
			}
		case "initialized":
		case "config/read":
			names := []string{"config"}
			if mcpFixture != "" && request.Params.CWD != "" {
				cwd, err := os.Getwd()
				if err != nil || request.Params.CWD != cwd {
					return fmt.Errorf("config/read cwd = %q, want %q (%v)", request.Params.CWD, cwd, err)
				}
			}
			if mcpFixture != "" {
				name, err := mcpFixtureConfig(mcpFixture)
				if err != nil {
					return err
				}
				names, mcpConfig = []string{name}, name
			}
			if err := respondMCP(packet{"config": packet{}}, names...); err != nil {
				return err
			}
		case "model/list":
			if _, err := os.Stat(filepath.Join(mcpFixture, "models.json")); mcpFixture != "" && err == nil {
				if err := respondMCP(nil, "models"); err != nil {
					return err
				}
				continue
			}
			efforts := []packet{{"reasoningEffort": "low"}}
			if inheritedModel {
				efforts = append(efforts, packet{"reasoningEffort": "high"})
			}

			option := func(model string) packet {
				return packet{"model": model, "defaultReasoningEffort": "low", "supportedReasoningEfforts": efforts}
			}
			var options []packet
			if !fixtureModelObsolete() {
				options = append(options, option("fixture-model"))
			}
			if !request.Params.IncludeHidden || os.Getenv("BETTER_ORCHESTRATOR_TEST_MISSING_MODEL") != "1" {
				options = append(options, option(otherFixtureModel))
			}
			if path := os.Getenv("BETTER_ORCHESTRATOR_TEST_MODEL_CATALOG"); path != "" {
				var models []packet
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(data, &models); err != nil {
					return err
				}
				options = append(options, models...)
			}
			if err := respond(packet{"data": options}); err != nil {
				return err
			}
		case "thread/start":
			var config struct {
				Effort         string `json:"model_reasoning_effort"`
				WorkspaceWrite struct {
					WritableRoots       []string `json:"writable_roots"`
					NetworkAccess       bool     `json:"network_access"`
					ExcludeTmpdirEnvVar bool     `json:"exclude_tmpdir_env_var"`
					ExcludeSlashTmp     bool     `json:"exclude_slash_tmp"`
				} `json:"sandbox_workspace_write"`
			}
			if err := json.Unmarshal(request.Params.Config, &config); err != nil {
				return err
			}
			if mcpFixture != "" {
				mcpThread = mcpFixtureThread{Config: mcpConfig}
				if err := json.Unmarshal(request.Params.Config, &mcpThread); err != nil {
					return err
				}
				// Only a worker's thread has a charter.
				mcpThread.Discovery = request.Params.DeveloperInstructions == ""
				if _, err := mcpThread.servers(mcpFixture); err != nil {
					if err := enc.Encode(packet{"id": request.ID, "error": packet{"code": -32600, "message": err.Error()}}); err != nil {
						return err
					}
					continue
				}
				record := "thread.*"
				if mcpThread.Discovery {
					record = "discovery.*"
				}
				file, err := os.CreateTemp(mcpFixture, record)
				if err != nil {
					return err
				}
				_, err = file.Write(request.Params.Config)
				closeErr := file.Close()
				if err != nil {
					return err
				}
				if closeErr != nil {
					return closeErr
				}
			}
			for _, tool := range request.Params.DynamicTools {
				if tool.Name == "github_read" {
					githubTool = true
				}
			}
			if os.Getenv("BETTER_ORCHESTRATOR_TEST_WITHHOLD_THREAD_START") == "1" {
				continue
			}
			if request.Params.Model == "fixture-model" && fixtureModelObsolete() {
				if err := enc.Encode(packet{"id": request.ID, "error": packet{
					"code": -32602, "message": "The stored model is no longer available.",
				}}); err != nil {
					return err
				}
				continue
			}
			if request.Params.Model != "" {
				settings.Model = request.Params.Model
			}
			if config.Effort != "" {
				settings.Effort = config.Effort
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			sandbox := packet{"type": "readOnly"}
			if request.Params.Sandbox == "workspace-write" {
				policy := config.WorkspaceWrite
				sandbox = packet{"type": "workspaceWrite", "writableRoots": policy.WritableRoots, "networkAccess": policy.NetworkAccess,
					"excludeTmpdirEnvVar": policy.ExcludeTmpdirEnvVar, "excludeSlashTmp": policy.ExcludeSlashTmp}
			}
			if err := respond(packet{
				"activePermissionProfile": packet{"id": request.Params.Permissions}, "thread": packet{"id": "thread"}, "cwd": cwd, "model": settings.Model, "reasoningEffort": settings.Effort,
				"sandbox": sandbox, "approvalPolicy": request.Params.ApprovalPolicy, "approvalsReviewer": "user",
			}); err != nil {
				return err
			}
		case "account/rateLimits/read":
			if err := respondToPlanLimitRead(enc, request.ID); err != nil {
				return err
			}
		case "mcpServerStatus/list":
			if mcpFixture == "" || request.Params.ThreadID != "thread" || request.Params.Detail != "toolsAndAuthOnly" {
				return fmt.Errorf("unexpected MCP status request: %+v", request.Params)
			}
			servers, err := mcpThread.servers(mcpFixture)
			if err != nil {
				return err
			}
			if mcpThread.Discovery {
				if err := respond(packet{"data": servers}); err != nil {
					return err
				}
				continue
			}
			name := "status"
			switch request.Params.Cursor {
			case "":
				path := filepath.Join(mcpFixture, fmt.Sprintf("status-read.%d", os.Getpid()))
				if err := os.WriteFile(path, nil, 0600); err != nil {
					return err
				}
			case "next":
				name = "status-next"
			default:
				return fmt.Errorf("unexpected MCP status cursor %q", request.Params.Cursor)
			}
			if err := respondMCP(packet{"data": servers}, name); err != nil {
				return err
			}
		case "thread/inject_items":
			history = request.Params.Items[0].Content[0].Text
			if err := respondMCP(packet{}, "inject"); err != nil {
				return err
			}
		case "turn/steer":
			if unconfirmedModelTurn == "" {
				return fmt.Errorf("unexpected steer outside a held turn")
			}
			// Leave the steering message unconfirmed in the held turn.
		case "turn/interrupt":
			if unconfirmedModelTurn == "" {
				continue
			}
			if err := respond(packet{}); err != nil {
				return err
			}
			if err := enc.Encode(packet{"method": "turn/completed", "params": packet{
				"threadId": "thread", "turn": packet{"id": unconfirmedModelTurn, "status": "interrupted"},
			}}); err != nil {
				return err
			}
		case "thread/backgroundTerminals/clean":
			if unconfirmedModelTurn != "" {
				unconfirmedModelTurn = ""
				if err := respond(packet{}); err != nil {
					return err
				}
			}
		case "turn/start":
			task := taskWithoutRevision(request.Params.Input[0].Text)
			if task == copilottest.DispatchTask {
				return copilottest.HoldDispatch(nil)
			}
			if request.Params.Model != "" {
				switch task {
				case disconnectedModelTask:
					return nil
				case invalidModelParamsTask:
					if err := enc.Encode(packet{"id": request.ID, "error": packet{
						"code": -32602, "message": "The selected model is no longer available.",
					}}); err != nil {
						return err
					}
					continue
				}
			}

			turnID := "turn-" + string(request.ID)
			emit := func(method string, params packet) error {
				params["threadId"], params["turnId"] = "thread", turnID
				return enc.Encode(packet{"method": method, "params": params})
			}
			if task != missingAckTask {
				if err := respond(packet{"turn": packet{"id": turnID}}); err != nil {
					return err
				}
			}
			if err := emit("turn/started", packet{"turn": packet{"id": turnID}}); err != nil {
				return err
			}

			if fact, save := strings.CutPrefix(task, copilottest.RememberSessionFactTask); save || task == copilottest.RecallSessionFactTask {
				reply := sessionFact
				if save {
					sessionFact = fact
					reply = "Saved the fixture detail."
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}
				if err := emit("turn/completed", packet{"turn": packet{"id": turnID, "status": "completed"}}); err != nil {
					return err
				}
				previousTask = task
				continue
			}
			if strings.HasPrefix(task, independentReviewTaskPrefix) {
				reply, err := reviewtest.Cover(".", soakReviewVerdict(task))
				if err != nil {
					return err
				}
				if standards, _ := os.ReadFile("standards.txt"); string(standards) == "Always use integers.\n" {
					var verdict map[string]any
					if err := json.Unmarshal([]byte(reply), &verdict); err != nil {
						return err
					}
					verdict["coverage"] = verdict["coverage"].([]any)[1:]
					data, _ := json.Marshal(verdict)
					reply = string(data)
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}
				if err := emit("turn/completed", packet{"turn": packet{"id": turnID, "status": "completed"}}); err != nil {
					return err
				}
				previousTask = task
				continue
			}

			soakToken = ""
			if token, ok := strings.CutPrefix(task, soakCommitTask); ok {
				soakToken, task = token, pendingQuestionTask
			}
			switch task {
			case psRetryTask:
				if err := finishPSRetryFixture(turnID, emit); err != nil {
					return err
				}
				continue
			case greetingFixtureTask:
				if err := commitGreetingFixture(dec, enc, turnID); err != nil {
					return err
				}
			case rateFixtureTask, trackedRateFixtureTask:
				if err := commitRateFixture(dec, enc, turnID, task == trackedRateFixtureTask); err != nil {
					return err
				}
			case sandboxEvidenceTask:
				if err := sandboxEvidenceFixture(dec, enc, turnID); err != nil {
					return err
				}
			case blockedTestStartTask, failedTestStartTask:
				cwd, err := os.Getwd()
				if err != nil {
					return err
				}
				if err := queuedTestStartFixture(task, cwd, func(method string, params map[string]any) error {
					return emit(method, packet(params))
				}); err != nil {
					return err
				}
			case sandboxEvidenceDisconnectTask:
				return emit("item/started", packet{"item": packet{
					"id": "unfinished-search", "type": "commandExecution", "command": "rg needle .", "status": "inProgress",
				}})
			case progressCheckTask:
				if err := emit("item/agentMessage/delta", packet{"itemId": "question", "delta": progressCheckQuestion}); err != nil {
					return err
				}
				if err := emit("item/started", packet{"item": packet{
					"id": "build", "type": "commandExecution", "command": "fixture-build", "status": "inProgress",
				}}); err != nil {
					return err
				}
				if err := emit("item/commandExecution/outputDelta", packet{"itemId": "build", "delta": progressCheckOutput}); err != nil {
					return err
				}
				continue
			case stepFailuresTask, briefRunLongReplyTask:
				count, reply := stepFailureCount, "Result ready."
				if task == briefRunLongReplyTask {
					count, reply = 3, strings.Repeat("界", 2200)
				}
				for i := range count {
					command, output, exit := stepFailureFixture(i)
					if err := emit("item/completed", packet{"item": packet{
						"id": fmt.Sprintf("failed-%d", i), "type": "commandExecution", "command": command,
						"status": "failed", "exitCode": exit, "aggregatedOutput": output,
					}}); err != nil {
						return err
					}
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}
			case githubReadTask:
				reply := "no GitHub read tool"
				if githubTool {
					reply = githubCodexFixture(dec, enc, turnID)
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}
			case readPathReviewWriterTask, guideAlphaFirst, guideBetaFirst, guideOtherFirst, guideAlphaFollow:
				if task != readPathReviewWriterTask {
					if err := waitForGuideJointGate(task); err != nil {
						return err
					}
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": readPathReviewWriterReply}}); err != nil {
					return err
				}
			case thinkingTask:
				tool := func(id, call string) error {
					return emit("item/completed", packet{"item": packet{
						"id": id, "type": "commandExecution", "command": call, "status": "completed", "exitCode": 0,
					}})
				}
				reasoning := func(method string, summary []string) error {
					return emit(method, packet{"item": packet{"id": "thought", "type": "reasoning", "summary": summary, "content": []string{}}})
				}
				delta := func(text string) error {
					return emit("item/reasoning/summaryTextDelta", packet{"itemId": "thought", "summaryIndex": 0, "delta": text})
				}
				for _, step := range []func() error{
					func() error { return tool("first", "before-check") },
					func() error { return reasoning("item/started", []string{}) },
					func() error { return delta(thinkingFirstLine) },
					func() error { return waitForThinkingFixture(nextThinkingChunk) },
					func() error { return delta("\n" + thinkingLatestLine) },
					func() error { return waitForThinkingFixture(finishThinkingTurn) },
					func() error {
						return reasoning("item/completed", []string{thinkingFirstLine + "\n" + thinkingLatestLine})
					},
					func() error { return tool("second", "after-check") },
					func() error {
						return emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": thinkingReply}})
					},
				} {
					if err := step(); err != nil {
						return err
					}
				}
			case gitConcurrencyBusyTask:
				unconfirmedModelTurn = turnID
				continue
			case gitConcurrencyReadyTask, gitConcurrencyCreateTask, gitConcurrencyInspectTask,
				gitConcurrencyNewTask, gitConcurrencyIndependentTask, gitConcurrencyFollowUpTask:
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}
			case "Revised shipping rule":
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": "Noted"}}); err != nil {
					return err
				}
			case "Reject synthetic edit":
				if err := emit("item/started", packet{"item": packet{"id": "deny", "type": "commandExecution", "command": "echo denied"}}); err != nil {
					return err
				}
				if err := enc.Encode(packet{"method": "item/commandExecution/requestApproval", "params": packet{"threadId": "thread", "turnId": turnID, "itemId": "deny", "command": "echo denied", "cwd": "/", "reason": "Synthetic operation"}, "id": 912}); err != nil {
					return err
				}
				var answer struct{ Result struct{ Decision string } }
				if err := dec.Decode(&answer); err != nil || answer.Result.Decision != "decline" {
					return fmt.Errorf("no denial: %v", err)
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": "Denied"}}); err != nil {
					return err
				}
			case pendingQuestionTask, disconnectedQuestionTask:
				if err := enc.Encode(packet{
					"id": 911, "method": "item/tool/requestUserInput", "params": packet{
						"threadId": "thread", "turnId": turnID, "itemId": "question", "isBlocking": true,
						"questions": []packet{{"id": "format", "header": "Format", "question": "What output format?"}},
					},
				}); err != nil {
					return err
				}
				if task == disconnectedQuestionTask {
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for range ticker.C {
						if _, err := os.Stat("disconnect-question"); err == nil {
							return nil
						}
					}
				}

				unconfirmedModelTurn = turnID
				continue
			case unconfirmedModelTask:
				settings = modelSettings{Model: request.Params.Model, Effort: request.Params.Effort}
				unconfirmedModelTurn = turnID
				if err := emit("item/agentMessage/delta", packet{"itemId": "partial", "delta": partialReply}); err != nil {
					return err
				}
				continue
			case reportModelTask, mismatchedModelTask:
				if request.Params.Model != "" {
					model := request.Params.Model
					if task == mismatchedModelTask {
						model = "wrong-fixture-model"
					}
					settings = modelSettings{Model: model, Effort: request.Params.Effort}

					if err := emit("thread/settings/updated", packet{"threadSettings": packet{
						"model": settings.Model, "effort": settings.Effort,
					}}); err != nil {
						return err
					}
				}

				reply := settings.Model + "/" + settings.Effort
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}
			case usageTask, failedUsageTask, canceledUsageTask, reroutedUsageTask, lateUsageTask:
				tokenUsage := func(scale int64) packet {
					counts := func(factor int64) packet {
						return packet{
							"totalTokens": 200 * factor, "inputTokens": 160 * factor, "cachedInputTokens": 70 * factor,
							"cacheWriteInputTokens": 15 * factor, "outputTokens": 40 * factor, "reasoningOutputTokens": 12 * factor,
						}
					}
					return packet{"last": counts(1), "total": counts(scale), "modelContextWindow": 1000}
				}
				totalUsage++
				params := packet{"tokenUsage": tokenUsage(totalUsage)}
				if task == lateUsageTask {
					if err := emit("turn/completed", packet{"turn": packet{"id": turnID, "status": "completed"}}); err != nil {
						return err
					}
					if err := emit("thread/tokenUsage/updated", params); err != nil {
						return err
					}
					continue
				}
				if task == reroutedUsageTask {
					if err := emit("model/rerouted", packet{"fromModel": "fixture-model", "toModel": "rerouted-model"}); err != nil {
						return err
					}
				}
				if err := emit("thread/tokenUsage/updated", params); err != nil {
					return err
				}
				if task == failedUsageTask {
					if err := emit("thread/tokenUsage/updated", params); err != nil {
						return err
					}
					stale := packet{"tokenUsage": tokenUsage(totalUsage - 1)}
					stale["tokenUsage"].(packet)["modelContextWindow"] = 900
					if err := emit("thread/tokenUsage/updated", stale); err != nil {
						return err
					}
					if err := enc.Encode(packet{"method": "thread/tokenUsage/updated", "params": packet{
						"threadId": "other-thread", "turnId": turnID, "tokenUsage": tokenUsage(100),
					}}); err != nil {
						return err
					}
					if err := emit("turn/completed", packet{"turn": packet{
						"id": turnID, "status": "failed", "error": packet{"message": "Intentional fixture failure."},
					}}); err != nil {
						return err
					}
					continue
				}
				if task == canceledUsageTask {
					continue
				}
			case disconnectTask, missingAckTask, sendNowUnconfirmedTask:
				if err := emit("item/agentMessage/delta", packet{"itemId": "partial", "delta": partialReply}); err != nil {
					return err
				}
				if task == disconnectTask {
					return nil
				}
				if task == sendNowUnconfirmedTask {
					unconfirmedModelTurn = turnID
				}
				continue
			case independent, planLimitUpdateTask, planLimitSingleWindowTask, planLimitClearTask:
				reply := "Independent session ready."
				if previousTask == independent {
					reply = "Independent session still available."
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}

				if task == planLimitSingleWindowTask {
					_ = publishSinglePlanLimitFixture(enc)
				}
				if task == planLimitClearTask {
					if err := clearPlanLimitFixture(enc); err != nil {
						return err
					}
				}
			case contextTask:
				reply := "Prior context missing."
				if strings.Contains(history, "Worker reply: "+partialReply) {
					switch {
					case strings.Contains(history, "[failed] "+disconnectTask):
						reply = "Prior failure and partial output recovered."
					case strings.Contains(history, "[canceled] "+missingAckTask):
						reply = "Prior cancellation and partial output recovered."
					}
				}
				if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": reply}}); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unexpected task %q", task)
			}
			if err := emit("turn/completed", packet{"turn": packet{"id": turnID, "status": "completed"}}); err != nil {
				return err
			}
			if task == planLimitUpdateTask {
				if err := publishPlanLimitFixture(enc); err != nil {
					return err
				}
			}

			previousTask = task
		default:
			return fmt.Errorf("unexpected method %q", request.Method)
		}
	}
}

func fixtureModelObsolete() bool {
	path := os.Getenv("BETTER_ORCHESTRATOR_TEST_OBSOLETE_MODEL")
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}
