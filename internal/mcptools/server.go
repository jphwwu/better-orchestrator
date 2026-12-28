package mcptools

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// instructions tells the coordinating agent how a delegation runs. Clients show
// it to the model next to the tools.
//
//go:embed instructions.md
var instructions string

type requestInput struct {
	RequestID         string `json:"request_id" jsonschema:"ID of the request returned by the submission"`
	IncludeToolGroups bool   `json:"include_tool_groups,omitempty" jsonschema:"Include full tool groups with output and complete review history. By default, return step and review history summaries."`
	IncludeTask       bool   `json:"include_task,omitempty" jsonschema:"Return the whole task text. By default, return its first 500 characters and task_truncated true when it was longer."`
}

type waitInput struct {
	RequestID         string   `json:"request_id,omitempty" jsonschema:"ID of the request returned by the submission"`
	RequestIDs        []string `json:"request_ids,omitempty" jsonschema:"Wait for the first of these requests to finish, ask a question or stall, instead of request_id"`
	IncludeToolGroups bool     `json:"include_tool_groups,omitempty" jsonschema:"Include full tool groups with output and complete review history. By default, return step and review history summaries."`
	IncludeTask       bool     `json:"include_task,omitempty" jsonschema:"Return the whole task text. By default, return its first 500 characters and task_truncated true when it was longer."`
	TimeoutSeconds    int      `json:"timeout_seconds,omitempty" jsonschema:"Stop waiting after this many seconds and read the first request status without issuing an ack, even if it just finished. wait_timed_out is true if the request is still running. Without a timeout the wait lasts until a request finishes, asks a question or stalls."`
	StallSeconds      *int     `json:"stall_seconds,omitempty" jsonschema:"Return a request once its runtime was silent this many seconds, instead of the worker's stall limit (10 minutes unless started with another); 0 waits without stall returns"`
	Ack               string   `json:"ack,omitempty" jsonschema:"Confirm a previous ack_id or bundle_id before waiting. Use ack_delivery to confirm without waiting."`
}

// requestIDs returns the requests a wait names.
func (input waitInput) requestIDs() ([]string, error) {
	ids := slices.Clone(input.RequestIDs)
	if input.RequestID != "" {
		ids = append([]string{input.RequestID}, ids...)
	}
	if len(ids) == 0 {
		return nil, errors.New("name request_id or request_ids")
	}
	return ids, nil
}

// Coordinator is the coordinating agent's access to a service: the shared
// service's socket or a session service hosted by this process.
type Coordinator interface {
	workerProfiles
	githubPROperations
	Start(context.Context, core.StartInput) (core.StartReceipt, error)
	WaitForWorktree(context.Context, string) (core.ReadyWorktree, error)
	Submit(context.Context, core.SubmitInput) (core.Receipt, error)
	SubmitRun(context.Context, core.SubmitInput) (core.RunSubmitResult, error)
	List(ctx context.Context, all bool) (core.WorkerList, error)
	ListWorkerCosts(context.Context, bool, []string) (core.WorkerList, error)
	ListClosedWorkers(ctx context.Context, all bool, label string) (core.WorkerList, error)
	Status(context.Context, string, bool) (core.CoordinatorRequest, error)
	InspectRequestChanges(context.Context, string, bool) (core.RequestChanges, error)
	Diagnose(context.Context, string) (core.Diagnosis, error)
	RuntimeCapabilities(context.Context, core.RuntimeCapabilitiesInput) (core.RuntimeCapabilityReport, error)
	ListModels(context.Context, core.ModelCatalogInput) (core.ModelCatalogReport, error)
	AccountQuotas(context.Context) (core.AccountQuotaReport, error)
	StartIndependentReview(context.Context, core.ReviewRequestInput) (core.Receipt, error)
	WaitFirst(ctx context.Context, requestIDs []string, includeToolGroups bool, stall *time.Duration, ack string) (core.CoordinatorRequest, error)
	AckDelivery(context.Context, core.DeliveryAck) (core.DeliveryAck, error)
	WaitRun(context.Context, core.RunWaitInput) (core.RunBundle, error)
	Restart(context.Context, core.RestartInput) (core.RestartResult, error)
	CloseOwnedWorker(context.Context, string) (core.CloseResult, error)
	Cancel(context.Context, string, core.CancelOptions) (core.CancelResult, error)
	AnswerCoordinatorQuestion(context.Context, core.AnswerQuestionInput) error
	DismissFinding(context.Context, core.DismissFindingInput) (core.FindingDismissal, error)
	RenameWorker(context.Context, core.RenameInput) (core.WorkerIdentity, error)
}

// SessionInfo is the result of the session_info tool.
type SessionInfo struct {
	local.SessionInfo
	TUICommand    string           `json:"tui_command"`
	Isolation     string           `json:"isolation"`
	MCPBuild      buildinfo.Build  `json:"mcp_build"`
	ServiceBuild  *buildinfo.Build `json:"service_build,omitempty"`
	ReconnectHint string           `json:"reconnect_hint,omitempty"`
	// InstalledBuild is the build of the binary on disk, which only a private
	// session reads: its service runs in the MCP process, so the two builds
	// match, and an update changes only the file.
	InstalledBuild *buildinfo.Build `json:"-"`
}

// WithServiceBuild describes the live shared service when it answers.
func (s SessionInfo) WithServiceBuild(ctx context.Context, identify func(context.Context) (local.ServiceIdentity, error)) SessionInfo {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	identity, err := identify(probe)
	switch {
	case err == nil:
		s.ServiceBuild = &identity.Build
	case errors.Is(err, local.ErrServiceBuildUnsupported):
		s.ReconnectHint = "the service predates build reporting; run better-orchestrator update"
	}
	return s
}

// Serve runs the MCP server over stdio. info describes the service the tools
// address and may be called repeatedly. onClient receives the name of the
// connecting app.
func Serve(ctx context.Context, coordinator Coordinator, info func(context.Context) SessionInfo, onClient func(string)) error {
	cleanup, err := local.TrackMCPBuild()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Record MCP build:", err)
	} else {
		defer cleanup()
	}

	return newServer(coordinator, info, onClient).Run(ctx, &mcp.StdioTransport{})
}

func newServer(coordinator Coordinator, info func(context.Context) SessionInfo, onClient func(string)) *mcp.Server {
	return newServerWithBuild(coordinator, info, onClient, buildinfo.Current())
}

const requestSummaryDescription = "Returns step and review history summaries by default. " +
	"step_summary.mcp_servers counts the request's MCP tool calls per server (calls, failed). " +
	"An unmatched selected server has zero calls with Codex and Claude Code, or with Copilot CLI when the request recorded support for the server's tool titles. " +
	"That support is recorded for imported stdio servers on Copilot CLI 1.0.129; a tool title assigned to a longer server name can still leave the shorter server's count unknown. " +
	"Without attribution, including with OpenCode and older Copilot requests without a matching step, the entry has attributable false, a reason and no calls or failed counts. " +
	"Set include_tool_groups to true for full tool output and review history, and for messages: what an OpenCode, Copilot CLI or Codex worker wrote between its steps, each with text and after_tool_groups (the number of steps before it); the reply is the last message only. " +
	"The task comes as its first 500 characters with task_truncated true when it was longer; set include_task to true for the whole text."

func newServerWithBuild(coordinator Coordinator, info func(context.Context) SessionInfo, onClient func(string), build buildinfo.Build) *mcp.Server {
	options := &mcp.ServerOptions{Instructions: strings.TrimSpace(instructions)}
	if onClient != nil {
		options.InitializedHandler = func(_ context.Context, request *mcp.InitializedRequest) {
			if params := request.Session.InitializeParams(); params != nil && params.ClientInfo != nil {
				onClient(params.ClientInfo.Name)
			}
		}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "better-orchestrator", Version: build.String()}, options)
	addWorkerProfileTools(server, coordinator)
	addGitHubPRTools(server, coordinator)
	addRunWaitTool(server, coordinator)
	mcp.AddTool(server, &mcp.Tool{Name: "session_info", Description: "Describe this orchestrator session, its MCP and service builds, the client that is connected, the reconnect step of that client when an update is waiting, and the command that opens its supervision terminal for the user."},
		func(ctx context.Context, request *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, SessionInfo, error) {
			result := info(ctx)
			result.MCPBuild = build
			if params := request.Session.InitializeParams(); params != nil && params.ClientInfo != nil && params.ClientInfo.Name != "" {
				result.Client = params.ClientInfo.Name
			}
			if service := result.ServiceBuild; service != nil && service.Commit != "" && build.Commit != "" && *service != build {
				result.ReconnectHint = buildinfo.ReconnectHint(result.Client)
				mcpDate, mcpErr := time.Parse(time.RFC3339, build.Date)
				serviceDate, serviceErr := time.Parse(time.RFC3339, service.Date)
				if mcpErr == nil && serviceErr == nil && mcpDate.After(serviceDate) {
					result.ReconnectHint = "the MCP process is newer than the service; run better-orchestrator update"
				}
			}
			// A private session's service is this process, so only the binary
			// on disk can have moved on.
			if installed := result.InstalledBuild; installed != nil && installed.Commit != "" && build.Commit != "" && *installed != build {
				result.ReconnectHint = buildinfo.ReconnectHint(result.Client)
			}
			return nil, result, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "start_worker", Description: "Start a worker in a Git checkout using codex (default), opencode, claude-code or copilot. Copilot CLI requires a stored copilot login and gives worker commands no network or localhost access. A writer receipt records worktree_state pending at admission. Use wait_for_worktree with worker_id for a verified path and branch. Prefer one worker per model for ordinary use. Prefer a Codex family such as astra in the worker, reviewer or verifier model field to select its newest catalog version. Use a full ID to pin a version. Use a named profile for defaults and preview_worker_start to inspect the resolved settings. Set no_questions to have the worker proceed on its own and state assumptions, with automatic responses to supported structured questions. Set required_cases at start to check exact output independently on each writer revision and joint tree. Set check_commands on a writing worker to have the service run commands such as a compile in the host sandbox after each request and before any review; a failed check goes back to the writer as a correction within correction_rounds, and the result is the request check. Set env_file and allow_localhost on a writing worker to give the commands the service runs itself (the check, and the host sandbox runs of Claude Code and OpenCode) the variables of an env file and TCP to localhost on those ports, for a test database you start yourself. Set simulator_tests on a Codex writing worker to give it the worktree_simulator_test tool: the service runs the xcodebuild test commands .better-orchestrator/simulator-tests in the base commit lists on a simulator, in its host sandbox without network, with a heavy-command slot; the list needs no confirmation. OpenCode models and efforts, also of reviewers and the verifier, are checked over ACP when the worker starts, so a rejected one fails the start. A family such as astra works only with Codex; with OpenCode or Copilot give a full ID, and a bare family is refused with the matching full IDs from the catalog. A runtime that is not installed is refused with the installed, signed-in runtimes; list_models shows their models."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.StartInput) (*mcp.CallToolResult, core.StartReceipt, error) {
			receipt, err := coordinator.Start(ctx, input)
			return nil, receipt, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "wait_for_worktree", Description: "Wait for a writing worker to start and verify its current Git checkout. Returns worktree_path and branch. The writer may already be working. Repeat after a lost response. Use wait_for_reply separately for the request result."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input struct {
			WorkerID string `json:"worker_id" jsonschema:"Writer ID returned by start_worker"`
		}) (*mcp.CallToolResult, core.ReadyWorktree, error) {
			tree, err := coordinator.WaitForWorktree(ctx, input.WorkerID)
			return nil, tree, err
		})
	addSubmitTool(server, coordinator)
	mcp.AddTool(server, &mcp.Tool{Name: "list_workers", Description: "List orchestrator workers, their model settings, their current activity, a summary of any pending question, and the label of the conversation that owns each. In the shared service the list holds only this conversation's workers; set all to list every worker of the service. latest_check_status gives the latest check outcome when available, including for closed workers. Inspect request_status for commands before accepting a completed request. latest_request_cost is the cost record of the worker's latest request (see request_status); usage stays the worker's session total. Set closed to find the newest 50 closed workers instead, with their run labels, request IDs, latest request status, and recorded close times. omitted counts additional matches."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input struct {
			All            bool     `json:"all,omitempty" jsonschema:"List the workers of every conversation of the shared service. By default, list only this conversation's workers."`
			Closed         bool     `json:"closed,omitempty" jsonschema:"List closed workers, newest first."`
			Costs          bool     `json:"costs,omitempty" jsonschema:"Reconcile run costs, separating aborted and unassigned requests."`
			AdoptedChanges []string `json:"adopted_changes,omitempty" jsonschema:"One group per manually adopted change. Give a completed writer request ID followed by comma-separated IDs of discarded attempts or other contributions. Includes attached reviews and corrections. Reporting only."`
			RunLabel       string   `json:"run_label,omitempty" jsonschema:"With closed, list only workers with this run label."`
		}) (*mcp.CallToolResult, core.WorkerList, error) {
			if input.Costs || len(input.AdoptedChanges) > 0 {
				if input.Closed || input.RunLabel != "" {
					return nil, core.WorkerList{}, errors.New("cost attribution covers full runs and cannot filter to closed workers")
				}
				workers, err := coordinator.ListWorkerCosts(ctx, input.All, input.AdoptedChanges)
				return nil, workers, err
			}
			if input.Closed {
				workers, err := coordinator.ListClosedWorkers(ctx, input.All, input.RunLabel)
				return nil, workers, err
			}
			if input.RunLabel != "" {
				return nil, core.WorkerList{}, errors.New("run_label requires closed")
			}
			workers, err := coordinator.List(ctx, input.All)
			return nil, workers, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "request_status", Description: "Check a request's state, model settings, and available reply without issuing or confirming an ack. Pending questions include prompt IDs and options so you can use answer_question. Secret questions are TUI-only. " +
		requestSummaryDescription +
		" A canceled or failed writer request names the commit that saved its partial changes in wip_commit (\"WIP: <worker name> (canceled)\" or \"(failed)\"), or says in wip_message why there is none. cost is the request's own cost record: state measured, partial or not_reported (never 0), tokens as the runtime reports them (input includes the cached part), and for Claude Code the total_cost_usd as api_price_equivalent_usd with billing subscription or api_key, which is a price list figure and not what is billed; for OpenCode its own figure as runtime_cost_usd, shown as estimated by OpenCode; the state belongs to the tokens only. review_outcome is absent for read-only workers and \"not requested\" for a writer without a requested reviewer. For Copilot CLI workers, cost.credits gives measured AI credits with a separate state, credit_cap shows use against the session cap when configured, and model_call shows the age of an open model call. cost_total is present when reviews, verifiers or correction rounds belong to the request: the sum of the request and them, each unit listed separately and marked incomplete when a part reported nothing. usage stays the worker's session total across requests. A failed request the model refused (model_refused true, error naming the model) carries retry_note: the same task will probably be refused again, so rephrase it or use another model; can_retry stays technically true and reply holds the text written until the refusal."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input requestInput) (*mcp.CallToolResult, core.CoordinatorRequest, error) {
			request, err := coordinator.Status(ctx, input.RequestID, input.IncludeToolGroups)
			return nil, request.WithTaskLimit(input.IncludeTask), err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "request_changes", Description: "Inspect current worktree changes, the request's check and independent required cases, latest recorded test and independent review. Read acceptance.execution_scope, acceptance.blockers and acceptance.next_action before taking a change. Local checks may use ignored files. Only required cases run in fresh checkouts. A completed request alone proves no check or review. Does not read or deliver its reply."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input struct {
			RequestID string `json:"request_id" jsonschema:"ID of the finished request"`
			Patch     bool   `json:"patch,omitempty" jsonschema:"Include bounded patches for committed, staged and unstaged changes"`
		}) (*mcp.CallToolResult, core.RequestChanges, error) {
			result, err := coordinator.InspectRequestChanges(ctx, input.RequestID, input.Patch)
			return nil, result, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "diagnose_request", Description: "Analyse one request afterwards, for example a stall: its timeline from the service's records (steps with kind, title, status and time, never their output; events, outcomes, cancel, restart, stall), the lines the service logged for it, the path of the runtime's own session record (a Copilot CLI or OpenCode session export kept when the request was canceled, restarted or failed; a Claude Code transcript; for Codex it says there is none) and the runtime's log directory. The service never sees a provider's HTTP status; an OpenCode export holds it. Read-only; works in the shared service and in a private session. An unknown request ID is an error."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input struct {
			RequestID string `json:"request_id" jsonschema:"ID of the request to analyse"`
		}) (*mcp.CallToolResult, core.Diagnosis, error) {
			diagnosis, err := coordinator.Diagnose(ctx, input.RequestID)
			return nil, diagnosis, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "runtime_capabilities", Description: "Say what each runtime (codex, opencode, claude-code, copilot) offers each role (read-only, writing) before you plan a start, so you learn it from this answer and not from a refusal. Per runtime and role it lists send_now (delivery now), interrupt_and_send, cancel_keeps_session, questions, approvals (needs ask_approvals), simulator_tests, test_database (env_file and allow_localhost), network, mcp_servers and skills; each is supported, unsupported or unknown, with a reason where it is not a plain yes. unknown with \"known after the first request\" is a value only an open session knows. It also gives the installed version (from --version; capabilities that depend on it, as Send now of OpenCode does, show the value for that version) and signed_in (signed-in, not-signed-in or unknown, with the reason). The start validators and the send_now_unavailable and interrupt_unavailable of list_workers read the same description, so they agree with this answer. It starts no runtime session. Pass runtime or role to narrow the answer. The service answers it: against an older service the call says to update the service."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.RuntimeCapabilitiesInput) (*mcp.CallToolResult, core.RuntimeCapabilityReport, error) {
			report, err := coordinator.RuntimeCapabilities(ctx, input)
			return nil, report, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "list_models", Description: "List the models a worker of each runtime can start with, and where each list comes from (source). Codex: its App Server's model/list, with the efforts and default effort of each model. Prefer a family such as astra to start its latest version from the current catalog. OpenCode: opencode models in the read-only worker sandbox, provider/model names only. Copilot CLI: model IDs from an ACP session opened without a prompt. Claude Code has no catalog: catalog is false, the note says it accepts the aliases and model IDs Claude Code accepts, and default_model is the default from its settings; efforts are not supported by this backend. A runtime that is not signed in, or does not answer within 20 seconds, is listed with its reason and no models. Lists are cached for 5 minutes (cached true, as_of); a second call within that time starts no process. Pass runtime to list one. The service answers it: against an older service the call says to update the service."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.ModelCatalogInput) (*mcp.CallToolResult, core.ModelCatalogReport, error) {
			report, err := coordinator.ListModels(ctx, input)
			return nil, report, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "account_quotas", Description: "Show how much of each plan is left before a long run. Lists one source per account: codex (plan windows primary and secondary with used_percent, resets_at and read_at; after a short App Server read also further pots of rateLimitsByLimitId with limit_id, credits with balance as Codex sent it, and the individual limit with used, entitled, remaining and unit as delivered), claude-code (five_hour, seven_day and spend_limit windows), copilot (used, entitled, remaining and remaining_percent, with the snapshot_key premium_interactions or chat the numbers come from and the unit the Copilot CLI names; unverified for paid plans, because only the Free plan was recorded), opencode-go (the 5h, weekly and monthly meters of OpenCode Go with used_percent, remaining_percent, status and resets_at), openrouter (account credits and, when set, the key limit, in USD: limit_usd, used_usd, remaining_usd, reset_period, resets_at) and opencode-reporter (the optional local reporter file opencode-quota.json). Every value carries the time it was read (read_at, age_seconds). A source with nothing to show is no-data with the reason, for example no key set up with the command to add it; values that are old or whose window has reset are stale with their read time. Reads: an open Codex session is asked every 5 minutes; without Codex limits that recent, the call starts codex app-server for one account/rateLimits/read without a thread and ends it. That read, the Copilot CLI, OpenCode Go and OpenRouter run at most every 5 minutes per source over every service of the state root, so a second call within that time starts no process and asks no provider. The OpenCode Go and OpenRouter keys come from the macOS Keychain; no key appears in the answer, a log or a file. Claude limits arrive from running Claude Code workers and from the statusline reporter better-orchestrator quotas report-claude (stale after 3 hours); no claude process starts. The services of one state root write what they read to plan-limits.json there, so a private session shows what the shared service read and the values survive a restart. Privacy: the answer hands the plan type and usage of every account to whichever model coordinates, for example the Claude plan usage to a Codex coordinator; the Copilot login name and the keys are never shown. The service answers it: against an older service the call says to update the service."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, core.AccountQuotaReport, error) {
			report, err := coordinator.AccountQuotas(ctx)
			return nil, report, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "review_request", Description: "Start a new independent read-only review of an idle writer's current worktree for a finished request. The reviewer sees the changes, not the rest of the project; for a review that reads the whole project, use start_worker with the writer's worktree as repository and diff_base. Supply review settings or a profile with saved review settings. Prefer a Codex family such as astra in reviewer and verifier settings to select its latest version. If the snapshot exceeds 8 MiB, record an incomplete review and return the writer's receipt."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.ReviewRequestInput) (*mcp.CallToolResult, core.Receipt, error) {
			receipt, err := coordinator.StartIndependentReview(ctx, input)
			return nil, receipt, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "ack_delivery", Description: "Confirm an ack_id or bundle_id after processing its events, without waiting. Retry the same ID safely for seven days after confirmation."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.DeliveryAck) (*mcp.CallToolResult, core.DeliveryAck, error) {
			ack, err := coordinator.AckDelivery(ctx, input)
			return nil, ack, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "wait_for_reply", Description: "Wait for a request, or the first of request_ids, to finish, ask a question or stall. With several request_ids, also_stalled lists the other given requests that are stalled at that moment (request_id, worker_id, since, seconds, limit_seconds), each counted as returned like the main result; it is absent without other stalls. An awaiting_answer result includes the pending questions you have not confirmed. Use answer_question or ask the user to open the TUI for a secret question, then wait again. A request whose runtime stays silent longer than its stall limit returns with status working and a stalled object; the worker keeps running: wait again, cancel_worker, send a follow-up or restart_request with another model. After processing a result, pass its ack_id as ack on your next wait or as ack_id to ack_delivery. The ID covers questions, stalls including also_stalled, and pending results of workers you own. Only the current owner or private session can confirm a result. Without confirmation those events can return again. Deduplicate finished results by request_id across waits and bundles. " +
		requestSummaryDescription +
		" Set timeout_seconds for a status read at the deadline. It sets wait_timed_out while still running and issues no ack_id even if the request just finished. Retry any earlier ack safely. A finished request carries its cost record in cost and cost_total as request_status describes them. A failed request the model refused (model_refused true, error naming the model) carries retry_note: the same task will probably be refused again, so rephrase it or use another model; can_retry stays technically true and reply holds the text written until the refusal."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input waitInput) (*mcp.CallToolResult, core.CoordinatorRequest, error) {
			if input.TimeoutSeconds < 0 || input.TimeoutSeconds > local.MaxWaitTimeoutSeconds {
				return nil, core.CoordinatorRequest{}, errors.New("timeout_seconds must be between 0 and 86400")
			}
			ids, err := input.requestIDs()
			if err != nil {
				return nil, core.CoordinatorRequest{}, err
			}
			var stall *time.Duration
			if input.StallSeconds != nil {
				if err := core.ValidateStallSeconds(*input.StallSeconds); err != nil {
					return nil, core.CoordinatorRequest{}, err
				}
				limit := time.Duration(*input.StallSeconds) * time.Second
				stall = &limit
			}
			request, err := local.WaitForRequests(ctx, coordinator, ids, input.IncludeToolGroups, stall, time.Duration(input.TimeoutSeconds)*time.Second, input.Ack)
			return nil, request.WithTaskLimit(input.IncludeTask), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "restart_request", Description: "Restart a working or stalled request of your own worker with another model: cancel it, save the writer's partial changes as a WIP commit (as cancel_worker does), and hand its worktree and branch to a new worker that runs the original task with a note to continue the partial work, not redo it, and to dissolve the WIP commit once with git reset --soft HEAD~1 (the Git broker runs that one reset only while HEAD is the service's WIP commit) and commit everything with a proper message. Its review covers everything since the base the old request started from, the WIP commit included, also when it changes nothing. The new worker keeps the runtime unless runtime is given, and copies role, read paths, check commands, base, commit option, review settings, no_questions and the stall limit; effort without model keeps the model. Prefer a Codex family such as astra for its newest version. The old worker is closed into the archive; its request ends canceled with restarted_as naming the new worker and request, which carries restart_of. The canceled result still needs confirmation. If the response is lost, use wait_for_reply on the old ID and check restarted_as. A status read during handover may lack the link. A second restart is refused. A model or effort the runtime refuses is refused before the cancel. A finished or failed request is refused: send a follow-up instead. The service never restarts on its own."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.RestartInput) (*mcp.CallToolResult, core.RestartResult, error) {
			result, err := coordinator.Restart(ctx, input)
			return nil, result, err
		})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "answer_question",
		Description: "Answer a pending question on your own or an unowned worker. Use request_status for prompt IDs and choices. Send an option label or value, or a string array for multiple selections. Secret questions must be answered in the TUI. The first answer wins.",
		InputSchema: json.RawMessage(`{
   "type":"object","required":["request_id","answers"],"additionalProperties":false,
   "properties":{
    "request_id":{"type":"string","description":"ID of the request waiting for an answer"},
    "question_id":{"type":"string","description":"Question ID; omit only when exactly one question is pending"},
    "answers":{"type":"object","description":"Map from prompt IDs to answer values","additionalProperties":{
     "anyOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}]
    }}
   }
  }`),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input core.AnswerQuestionInput) (*mcp.CallToolResult, struct{}, error) {
		return nil, struct{}{}, coordinator.AnswerCoordinatorQuestion(ctx, input)
	})

	mcp.AddTool(server, &mcp.Tool{Name: "dismiss_finding", Description: "Dismiss one independent review finding on your own or an unowned worker before a correction round sends it, for example when a later instruction or answer changed the requirement. Take the finding ID from the review's findings. A correction round sends only findings that are not dismissed and ends with stop_reason dismissed when none are left. Refused once the correction round for that review has started. The dismissal stays visible in the review with its reason and source."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.DismissFindingInput) (*mcp.CallToolResult, core.FindingDismissal, error) {
			dismissal, err := coordinator.DismissFinding(ctx, input)
			return nil, dismissal, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "close_worker", Description: "Close an idle worker of this conversation once its work is done. The worker must be ready with no queued request, pending approval, or pending question; use cancel_worker first to stop work. The conversation moves to the archive and its requests stay readable. Any .bo-out entry at the worktree root keeps a writer's worktree and branch, even when Git ignores it. Otherwise a writer that holds nothing (no uncommitted or untracked file, no commit beyond its base, no unfinished Git operation, no stash, no process working in it) loses its worktree and branch with the close. This deletes other ignored files and lists them in the answer. A writer with commits loses them only when the fetched origin/main holds the work (ancestor, or a provable squash), the worktree has no uncommitted, untracked or ignored file, no commit was discarded and nothing else uses it; a local merge is not enough, so push before closing. Otherwise both stay and the answer names the reason. A closed worker takes no further request. The answer names the worker ID, its name, where it went and what became of the worktree."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input struct {
			WorkerID string `json:"worker_id" jsonschema:"ID of the worker to close"`
		}) (*mcp.CallToolResult, core.CloseResult, error) {
			result, err := coordinator.CloseOwnedWorker(ctx, input.WorkerID)
			return nil, result, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "cancel_worker", Description: "Cancel a worker's current and queued requests and stop its active correction loop. A worker that another conversation owns is refused. Its conversation and partial reply remain available for follow-up. The answer's canceled_requests names each stopped request with its kind (task, follow_up, review, verifier, correction_round), belongs_to and started_by, beside canceled_request_ids; stopped_correction names a stopped correction chain, whose root request keeps its own status. Once the runtime has stopped, a writer's remaining changes (tracked and untracked, not ignored files) become one commit \"WIP: <worker name> (canceled)\" on its branch; the answer's wip_commit names it. Only while the writer is idle and its worktree HEAD still matches wip_commit can git reset --soft HEAD~1 drop that commit and keep the changes. A writer started with commit never, and a writer with a merge in progress, gets no WIP commit (wip_message says why). Pass no_wip to leave the changes uncommitted."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input struct {
			WorkerID string `json:"worker_id" jsonschema:"ID of the worker whose work should stop"`
			core.CancelOptions
		}) (*mcp.CallToolResult, core.CancelResult, error) {
			result, err := coordinator.Cancel(ctx, input.WorkerID, input.CancelOptions)
			return nil, result, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "rename_worker", Description: "Set an existing worker’s display name, run label, or both. An empty name restores the repository directory name. An empty run label clears it."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.RenameInput) (*mcp.CallToolResult, core.WorkerIdentity, error) {
			result, err := coordinator.RenameWorker(ctx, input)
			return nil, result, err
		})

	return server
}

// InProcess addresses a service hosted by this process as its only
// coordinating agent.
type InProcess struct {
	Service           *core.Service
	ConversationLabel string
	// SessionID owns the session's delivery bundles and confirmations.
	SessionID string
}

func (p InProcess) Start(_ context.Context, input core.StartInput) (core.StartReceipt, error) {
	if input.RunBudget != nil {
		input.WorkerOwner.OwnerID = p.SessionID
	}
	return p.Service.StartForCoordinator(input)
}

func (p InProcess) WaitForWorktree(ctx context.Context, workerID string) (core.ReadyWorktree, error) {
	return p.Service.WaitForWorktree(ctx, workerID, p.SessionID)
}

func (p InProcess) Submit(_ context.Context, input core.SubmitInput) (core.Receipt, error) {
	input.BudgetOwnerID = p.SessionID
	return p.Service.Submit(input, core.Coordinator)
}

func (p InProcess) SubmitRun(ctx context.Context, input core.SubmitInput) (core.RunSubmitResult, error) {
	input.BudgetOwnerID = p.SessionID
	return p.Service.SubmitRun(ctx, input, true)
}

func (p InProcess) RenameWorker(_ context.Context, input core.RenameInput) (core.WorkerIdentity, error) {
	return p.Service.RenameWorker(input)
}

func (p InProcess) List(context.Context, bool) (core.WorkerList, error) {
	return p.Service.List(), nil
}

func (p InProcess) ListWorkerCosts(_ context.Context, _ bool, changes []string) (core.WorkerList, error) {
	return p.Service.ListWorkerCosts("", true, changes)
}

func (p InProcess) ListClosedWorkers(_ context.Context, _ bool, label string) (core.WorkerList, error) {
	return p.Service.ListClosedWorkers("", true, label), nil
}

func (p InProcess) Status(ctx context.Context, requestID string, includeToolGroups bool) (core.CoordinatorRequest, error) {
	status, err := p.Service.InspectRequestStatus(ctx, requestID)
	return status.CoordinatorResult(includeToolGroups), err
}

// WaitFirst returns stalls and confirms with acks: a private session's MCP
// process is always this build. The session's service has one coordinating
// agent: its confirmations, kept in the session's state directory, go under
// the session's ID, as its run waits' do.
func (p InProcess) WaitFirst(ctx context.Context, requestIDs []string, includeToolGroups bool, stall *time.Duration, ack string) (core.CoordinatorRequest, error) {
	status, err := p.Service.WaitRequests(ctx, requestIDs, p.SessionID, true, core.WaitOptions{Stalls: true, Stall: stall, Ack: ack, ProgressChecks: true})
	return status.CoordinatorResult(includeToolGroups), err
}

func (p InProcess) AckDelivery(_ context.Context, ack core.DeliveryAck) (core.DeliveryAck, error) {
	return ack, p.Service.AckDelivery(p.SessionID, true, ack.AckID)
}

// Restart needs no owner, as Cancel.
func (p InProcess) Restart(ctx context.Context, input core.RestartInput) (core.RestartResult, error) {
	return p.Service.RestartSessionRequest(ctx, input)
}

func (p InProcess) AnswerCoordinatorQuestion(_ context.Context, input core.AnswerQuestionInput) error {
	return p.Service.AnswerSessionQuestion(input, p.ConversationLabel)
}

func (p InProcess) DismissFinding(_ context.Context, input core.DismissFindingInput) (core.FindingDismissal, error) {
	return p.Service.DismissSessionFinding(input, p.ConversationLabel)
}

// CloseOwnedWorker needs no owner: a private session's service holds only the
// workers of this coordinating agent.
func (p InProcess) CloseOwnedWorker(ctx context.Context, workerID string) (core.CloseResult, error) {
	return p.Service.CloseSessionWorkerResult(ctx, workerID)
}

// Cancel needs no owner, as CloseOwnedWorker.
func (p InProcess) Cancel(_ context.Context, workerID string, options core.CancelOptions) (core.CancelResult, error) {
	return p.Service.CancelSessionWorker(workerID, options)
}

func (p InProcess) InspectRequestChanges(ctx context.Context, requestID string, patch bool) (core.RequestChanges, error) {
	return p.Service.InspectRequestChanges(ctx, requestID, patch)
}

func (p InProcess) Diagnose(_ context.Context, requestID string) (core.Diagnosis, error) {
	return p.Service.Diagnose(requestID)
}

func (p InProcess) RuntimeCapabilities(ctx context.Context, input core.RuntimeCapabilitiesInput) (core.RuntimeCapabilityReport, error) {
	return p.Service.RuntimeCapabilities(ctx, input)
}

func (p InProcess) ListModels(ctx context.Context, input core.ModelCatalogInput) (core.ModelCatalogReport, error) {
	return p.Service.ListModels(ctx, input)
}

func (p InProcess) AccountQuotas(ctx context.Context) (core.AccountQuotaReport, error) {
	return p.Service.AccountQuotas(ctx)
}

func (p InProcess) StartIndependentReview(ctx context.Context, input core.ReviewRequestInput) (core.Receipt, error) {
	input.BudgetOwnerID = p.SessionID
	return p.Service.StartIndependentReview(ctx, input)
}
