package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/githubpr"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// backendBuilders holds, per state directory, the function that replaces
// defaultBackends there. Tests set one to keep restore-time work away from
// installed runtimes; keyed by directory, tests that run side by side do not
// see each other's.
var backendBuilders sync.Map

// backendBuilderFor returns how the services of stateDir build their backends.
func backendBuilderFor(stateDir string) func(*Service) *worker.Registry {
	if build, ok := backendBuilders.Load(stateDir); ok {
		return build.(func(*Service) *worker.Registry)
	}
	return defaultBackends
}

// newBackends builds a service's backends before it restores its history.
func newBackends(s *Service) *worker.Registry { return backendBuilderFor(s.stateDir)(s) }

func defaultBackends(s *Service) *worker.Registry {
	backends := worker.NewRegistry()
	backends.Register(worker.Codex, &codex.Backend{Binary: s.binary, ObservePlanLimits: s.recordPlanLimits})
	backends.Register(worker.OpenCode, opencode.Backend{})
	backends.Register(worker.ClaudeCode, claudecode.Backend{ObservePlanLimits: s.recordClaudePlanLimits})
	backends.Register(worker.Runtime(RuntimeCopilot), s.copilotBackend())
	return backends
}

type StartInput struct {
	guidePlan    string
	RunBudget    *RunBudget        `json:"run_budget,omitempty" jsonschema:"Explicit owner-scoped run ID and AI credit budget, in nano-AIU. Requires a submission ID. Other cost units require a one-time user approval for each start."`
	ProjectOnly  bool              `json:"project_only,omitempty" jsonschema:"Require verified project access before the task. Only measured Copilot CLI on macOS, with isolated configuration and explicitly listed read paths. No approvals, external MCP, user imports, reviews or host checks."`
	Profile      string            `json:"profile,omitempty" jsonschema:"User-local worker profile name to supply defaults"`
	Name         string            `json:"name,omitempty" jsonschema:"Display name for the worker (default: repository directory name)"`
	Kind         string            `json:"kind,omitempty" jsonschema:"Descriptive worker kind such as implementer, researcher, or reviewer"`
	RunLabel     string            `json:"run_label,omitempty" jsonschema:"Optional label shared by workers on the same run"`
	KeepRunOpen  bool              `json:"keep_run_open,omitempty" jsonschema:"Writing workers with a run_label only: the service does not archive the writers of your conversation with this run_label automatically, so they take corrections until you close them. It covers writers that are already open and later ones; other runs and conversations are unaffected"`
	Repository   string            `json:"repository" jsonschema:"Path to the Git repository"`
	Task         string            `json:"task" jsonschema:"Task for the worker"`
	Runtime      Runtime           `json:"runtime,omitempty" jsonschema:"Worker runtime: codex (default), opencode, claude-code or copilot"`
	Model        string            `json:"model,omitempty" jsonschema:"Prefer a Codex model family such as astra for its newest catalog version. Use a full ID to pin a version, or provider/model for OpenCode. Omit for the runtime default"`
	Effort       *string           `json:"effort,omitempty" jsonschema:"Reasoning effort: low, medium, high, xhigh, max, or ultra (defaults to the Codex configuration)"`
	Role         string            `json:"role,omitempty" jsonschema:"Worker role: read-only (default) or writing (dedicated Git worktree)"`
	AskApprovals bool              `json:"ask_approvals,omitempty" jsonschema:"Let a writing worker ask for approvals (default: false)"`
	NoQuestions  *bool             `json:"no_questions,omitempty" jsonschema:"Tell the worker to proceed on its own and state assumptions in its reply. Automatically handle supported structured questions."`
	Base         string            `json:"base,omitempty" jsonschema:"Git ref (branch, tag or SHA) a writing worker's worktree starts from instead of the checkout's HEAD; fetch first, the service does not"`
	DiffBase     string            `json:"diff_base,omitempty" jsonschema:"Git ref (branch, tag or SHA) a read-only worker reviews the checkout against: the service captures the diff to the checkout's HEAD, the uncommitted changes and the commit log as files the worker can read. Includes staged, unstaged and untracked files (not ignored ones); the capture holds at most 8 MiB, past that the diff is incomplete and the note names the largest paths. Not for writing workers, which use base"`
	DiffPaths    []string          `json:"diff_paths,omitzero" jsonschema:"Git pathspecs that narrow the diff of diff_base, tracked and untracked files alike: patterns such as *.py include, :(exclude)data or :!data exclude. Only with diff_base. Use it to leave out large data when the diff exceeds 8 MiB"`
	Commit       worker.CommitMode `json:"commit,omitempty" jsonschema:"Writing workers only: auto (default) lets the worker commit its work on its branch; never makes the Git broker refuse git commit, the worker leaves its changes in the worktree and you commit them. Put a ticket key a commit message needs into the task"`
	GitHubRead   []string          `json:"github_read,omitzero" jsonschema:"GitHub repositories (OWNER/REPO) the worker may read through the service. An explicit list replaces a profile setting. An empty list disables the tool."`
	ReadPaths    []string          `json:"read_paths,omitzero" jsonschema:"Absolute directories outside the repository the worker may read but never write, for example specs and tickets in another repository. Each must exist and resolves to a directory without symbolic links at start. Refused: the home directory, its parents and /, dot directories directly under the home directory and everything in them, ~/Library/Keychains, /System/Volumes, the service state, the workers' runtime directories and directories that contain the repository. External links must resolve outside home or into another named read path of this worker, and must pass the same location rules. Dangling links and links to refused targets fail the check at start and each time the runtime opens. Overrides a profile's read paths; an empty list starts without them. Codex workers gain nothing: their sandbox already reads every file"`

	DiffCommitFiles bool `json:"diff_commit_files,omitempty" jsonschema:"Only with diff_base. List changed paths under each commit in commits.txt, narrowed by diff_paths. The 1 MiB log limit includes the paths."`

	MCPServers    []string       `json:"mcp_servers,omitzero" jsonschema:"Names of MCP servers to select for a supported runtime. For Codex, names come from the effective configuration, from plugins, or codex_apps for the ChatGPT connectors, checked at start and again when the thread opens. Replaces a profile's selection. An empty list disables all MCP servers; omission uses the Codex configuration by default."`
	Skills        []string       `json:"skills,omitzero" jsonschema:"Names of skills to import when the selected runtime supports skill imports. An explicit list replaces the profile's list."`
	CopilotConfig string         `json:"copilot_config,omitempty" jsonschema:"Configuration import mode for runtimes that support it: isolated (default) or user. User mode excludes a server or skill selection."`
	RequiredCases []RequiredCase `json:"required_cases,omitzero" jsonschema:"Writing workers only. Fixed independent stdout checks set before start and repeated on every completed turn and joint tree. At most eight commands including check_commands."`
	// CheckCommands are the worker's check (check.go).
	CheckCommands []string `json:"check_commands,omitzero" jsonschema:"Writing workers only: shell commands the service runs itself, in order, in the worker's worktree in the host sandbox (no network, writes only the worktree and private directories) after each request of the worker completes and before any review starts, for example mvn -q test-compile. A command that exits non-zero or runs longer than the time limit (10 minutes, BETTER_ORCHESTRATOR_CHECK_TIMEOUT) fails the check: with correction_rounds left the failure goes back to the same writer as a correction and the review starts only after a passing check, otherwise the request ends with the failed check and review_outcome says the review did not run. At most 8 commands. Overrides a profile's check commands; an empty list starts without them. The result is the request's check"`
	// EnvFile and AllowLocalhost give a writer's service-run commands a test
	// database (env_file.go).
	EnvFile        *string `json:"env_file,omitempty" jsonschema:"Writing workers only: absolute path of an env file (KEY=VALUE per line, # comments, no export, quotes or expansion, at most 64 KiB) whose variables the service sets for the commands it runs itself: the check and, for Claude Code and OpenCode, the host sandbox runs; it reads the file at each command and records only the path. Output masks values of at least eight bytes and shorter credentials as whole words. Refused: the home directory, anything below a dot entry of it, the secret stores, the service state, the worktrees, files not owned by you or writable by group or other, and keys such as PATH, DYLD_*, GIT_*, *_OPTIONS, *_OPTS, MAVEN_ARGS and those the host sandbox sets. Commands in a runtime's own sandbox and Codex's own commands get none; Codex workers can read the file. Overrides a profile's env file; an empty string starts without it"`
	AllowLocalhost []int   `json:"allow_localhost,omitzero" jsonschema:"Writing workers only: TCP ports on localhost (1 to 65535) the commands the service runs itself may connect to, for example 5432 for a test database: the check and, for Claude Code and OpenCode, the host sandbox runs. The network stays closed otherwise; Seatbelt's localhost also covers the Mac's own interface addresses on these ports. Overrides a profile's ports; an empty list starts without them"`
	// SimulatorTests lets a Codex writer run the repository's listed
	// simulator tests through the service (simulator_tests.go).
	SimulatorTests *bool  `json:"simulator_tests,omitempty" jsonschema:"Codex writing workers only: offer the worker a tool through which the service runs the simulator tests that .better-orchestrator/simulator-tests in the worktree's base commit lists (xcodebuild test, test-without-building or build-for-testing with a simulator destination), in the host sandbox for simulator tests: no network, writes only the worktree and private directories, after a heavy-command slot is free. The list needs no confirmation in the TUI; a worker's edit of it changes nothing. Processes the simulator starts run outside every sandbox. Overrides a profile's setting; false starts without it"`
	SubmissionID   string `json:"submission_id,omitempty" jsonschema:"Caller-chosen unique ID to reuse when retrying this submission"`
	// StallAfterSeconds is the worker's stall limit (stall.go).
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty" jsonschema:"Seconds the runtime may stay silent, with no command running and nothing waiting for the user, before the request is shown as stalled; 0 turns stalls off. Default: the service limit, 10 minutes or BETTER_ORCHESTRATOR_STALL_LIMIT"`
	MaxCredits        *int `json:"max_credits,omitempty" jsonschema:"Copilot CLI only: soft AI credit cap per session, minimum 30. The final model call may overshoot. The model sees its budget and may cut its task short."`
	// MaxSteps is a read-only worker's step limit (step_limit.go).
	MaxSteps *int `json:"max_steps,omitempty" jsonschema:"Read-only workers only: after this many steps (tool calls) of a request, the service asks the worker once, through send now, to answer with its result so far. Only a runtime that keeps that message in the running turn is asked (Codex); for one that might run it as a turn of its own or cannot take it mid-turn, the request records a notice instead. Nothing is canceled and no turn is added. At least 1; without it there is no limit. The request's step_limit shows what happened"`

	ConversationLabel string      `json:"conversation_label,omitempty" jsonschema:"Label of your conversation in the TUI, for all its workers, old and new, until you set it again. Name the topic of the work, not the directory. Without it the label stays the directory name"`
	WorkerOwner       WorkerOwner `json:"-"`

	Reviewer ReviewerOptions `json:"reviewer,omitzero" jsonschema:"Independent read-only review and optional correction rounds for this writing request"`
	NoReview bool            `json:"no_review,omitempty" jsonschema:"Start without the profile's review"`

	// adopt hands a restarted worker's worktree to the new worker instead of
	// creating one; restartOf names the restarted request (restart_request.go).
	adopt     *adoptedWorktree
	restartOf string
	// profileName and commitConvention carry the restarted worker's profile
	// and its commit convention, which a start otherwise takes from the
	// profile it applies.
	profileName      string
	commitConvention string
}

type SubmitInput struct {
	// Only the user socket accepts a precondition on the displayed worker.
	MessageTarget *MessageTarget `json:"-"`

	WorkerID     string  `json:"worker_id,omitempty" jsonschema:"ID of a single worker receiving the request. Excludes run_label."`
	RunLabel     string  `json:"run_label,omitempty" jsonschema:"Send to each worker of your conversation with this run label. Excludes worker_id."`
	Profile      string  `json:"profile,omitempty" jsonschema:"Apply a user-local profile's review and Codex model defaults to this request"`
	Task         string  `json:"task" jsonschema:"Task or follow-up for the worker"`
	Model        *string `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version. Other runtimes accept only the worker's own model"`
	Effort       *string `json:"effort,omitempty" jsonschema:"Reasoning effort supported by the selected model; other runtimes accept only the worker's own effort"`
	SubmissionID string  `json:"submission_id,omitempty" jsonschema:"Caller-chosen unique ID to reuse when retrying this submission"`
	// Delivery is when the message reaches a working worker (delivery_mode.go).
	Delivery DeliveryMode `json:"delivery,omitempty" jsonschema:"When the message reaches a worker that is working: queue (default) waits for the running request to end; interrupt stops the running request without a WIP commit, starts this message at once ahead of queued ones, and keeps the worker and, where its runtime allows, its session (when the stop ends the session and the next session does not resume it, context_loss names the stopped request to resend); now sends the message into the running turn, which goes on, records it as a step of the running request (the receipt names that request and sets sent_into_running_request) and includes it in that request's review. An idle worker takes interrupt and now as a normal submit. Both are refused for a worker of another conversation; interrupt for a runtime that cannot keep its session after a stopped turn, now for a runtime that cannot take a message mid-turn and while the running request has no turn that takes messages"`

	ConversationLabel string      `json:"conversation_label,omitempty" jsonschema:"Label of your conversation in the TUI, for all its workers, old and new, until you set it again. Name the topic of the work, not the directory. Without it the label stays as it is"`
	WorkerOwner       WorkerOwner `json:"-"`
	BudgetOwnerID     string      `json:"-"` // Private session identity for budget authorization.

	Reviewer ReviewerOptions `json:"reviewer,omitzero" jsonschema:"Independent read-only review and optional correction rounds for this writing request"`
	NoReview bool            `json:"no_review,omitempty" jsonschema:"Send without the profile's review"`
}

type Sender string

const (
	Coordinator  Sender = "coordinating agent"
	User         Sender = "user"
	ServiceActor Sender = "service"
)

type Receipt struct {
	AccessReport *WorkerAccessReport `json:"access_report,omitempty"`
	WorkerID     string              `json:"worker_id"`
	RequestID    string              `json:"request_id"`
	Runtime      Runtime             `json:"runtime"`
	receiptModel

	IgnoredProfileFields []string `json:"ignored_profile_fields,omitempty"`
	// InterruptedRequestID names the running request this message stopped
	// when it was sent with delivery interrupt.
	InterruptedRequestID string `json:"interrupted_request_id,omitempty"`
	// ContextLoss is set when stopping the interrupted request ends the
	// worker's runtime session (interrupt.go). The receipt carries it when
	// the stop is known to end the session; otherwise the request's status
	// gets it once the stop ended it.
	ContextLoss *ContextLoss `json:"context_loss,omitempty"`
	// SentIntoRunningRequest reports that the message went into the running
	// turn of RequestID (delivery now) instead of becoming a request.
	SentIntoRunningRequest bool `json:"sent_into_running_request,omitempty"`
	// Request exposes its recorded reviewer settings and live correction loop.
	Reviewer   *ReviewerOptions   `json:"reviewer,omitempty"`
	Correction *ReceiptCorrection `json:"correction,omitempty"`
}

// Request embeds Receipt. The extra level gives RequestWorkerStatus's
// current model precedence when both are embedded in RequestStatus.
type receiptModel struct {
	Model string `json:"model,omitempty"`
}

type ReceiptCorrection struct {
	Limit RoundLimit `json:"limit"`
}

type Request struct {
	Approvals []Approval `json:"approvals,omitempty"`
	Questions []Question `json:"questions,omitempty"`
	Receipt
	Task       string          `json:"task"`
	Sender     Sender          `json:"sender"`
	Sequence   int             `json:"sequence"`
	Status     string          `json:"status"`
	Revision   RequestRevision `json:"revision,omitzero"`
	StartedAt  time.Time       `json:"started_at,omitzero"`
	FinishedAt time.Time       `json:"finished_at,omitzero"`
	ResultRead bool            `json:"result_read,omitempty"`
	Reply      string          `json:"reply,omitempty"`
	Error      string          `json:"error,omitempty"`
	// ModelRefused is set when the model, or its provider, refused the
	// request (worker.ModelRefusedError). A request recorded by an older
	// build lacks it and shows only the old error text.
	ModelRefused bool `json:"model_refused,omitempty"`
	// UncertainWrite keeps the retry warning across service restarts.
	UncertainWrite bool        `json:"uncertain_write,omitempty"`
	ToolGroups     []ToolGroup `json:"tool_groups,omitempty"`

	// SubmittedAt records when the service accepted the task.
	SubmittedAt time.Time `json:"submitted_at,omitzero"`

	// MCPTitleCoverage records the Copilot servers known to use the recorded
	// title format for this request. Older requests did not record this.
	MCPTitleCoverage []string `json:"mcp_title_coverage,omitempty"`

	// Cost is what this request alone cost, as its runtime reported it
	// (cost.go). A request of an older build has none; outputs show it as
	// not reported. The sum with the reviews and correction rounds that
	// belong to the request is CostTotal, which is never stored.
	Cost      *CostRecord `json:"cost,omitempty"`
	CostTotal *CostSum    `json:"cost_total,omitempty"`

	// CanceledBy says who stopped the request; it is recorded when the
	// service accepts the cancel.
	CanceledBy *CancelSource `json:"canceled_by,omitempty"`

	// RuntimeRecord points at the runtime's own record of the conversation,
	// kept when the request was canceled, restarted or failed
	// (runtime_record.go).
	RuntimeRecord *worker.RuntimeRecord `json:"runtime_record,omitempty"`

	// WIPCommit is the commit that saved a canceled writer's partial changes.
	// WIPMessage says why the changes were not committed, when they were not.
	// Both are empty for a request that was not canceled, whose writer was
	// not to commit, or whose worktree had no changes.
	WIPCommit  string `json:"wip_commit,omitempty"`
	WIPMessage string `json:"wip_message,omitempty"`

	// InterruptedBy names the request whose delivery interrupt stopped this
	// one. The request ends canceled; canceled_by.action says interrupt.
	InterruptedBy string `json:"interrupted_by,omitempty"`

	// SentNow are the messages that went into this request's running turn
	// (delivery now), in the order the runtime took them.
	SentNow []SentNowMessage `json:"sent_now,omitempty"`
	// StepLimit is set once the request reached its worker's step limit
	// (step_limit.go): when, and whether the worker was asked for its result.
	StepLimit *StepLimit `json:"step_limit,omitempty"`
	// CarriedSentNow are the messages sent now into the requests this
	// request stopped (an interrupt), which may not have read them all. They
	// came before this request's task, which overrides them.
	CarriedSentNow []SentNowMessage `json:"carried_sent_now,omitempty"`
	// RepeatedSentNow are the messages sent now into the failed run this
	// request repeats (a retry), and into the runs that one repeated. They
	// came after the task, as later instructions.
	RepeatedSentNow []SentNowMessage `json:"repeated_sent_now,omitempty"`
	// RetryOf names the failed request this request runs again.
	RetryOf string `json:"retry_of,omitempty"`

	// RestartedAs names the worker and request a restart started in place of
	// this canceled request; RestartOf names the request this one restarted.
	RestartedAs *RestartLink `json:"restarted_as,omitempty"`
	RestartOf   string       `json:"restart_of,omitempty"`

	FinishedRevision RequestRevision `json:"finished_revision,omitzero"`
	// CleanTree is the tree verified against HEAD at completion. Preserve
	// it in both request history and independent delivery bundle records.
	CleanTree string `json:"clean_tree,omitempty"`
	RequestWorktreeOutcome
	// Check is the outcome of the worker's check commands, run after the
	// request's turn and before any review (check.go).
	Check    *CheckRun       `json:"check,omitempty"`
	Reviewer ReviewerOptions `json:"reviewer,omitzero"`
	Review   *Review         `json:"review,omitempty"`
	// LoopEnd is what ended a correction loop after its first round. It is
	// set on the root request's status only and never stored: each later
	// round's check and panel sit on that round's correction request.
	LoopEnd          *LoopEnd        `json:"loop_end,omitempty"`
	ReviewHistory    []Review        `json:"review_history,omitempty"`
	Correction       *CorrectionLoop `json:"correction,omitempty"`
	CorrectionRootID string          `json:"correction_root_id,omitempty"`

	// RunCostGroup is projected in snapshots when the request belongs to a
	// different accounting group than its worker.
	RunCostGroup string `json:"run_cost_group,omitempty"`
	costOwner    *WorkerOwner

	submission *submission
	delivered  bool
	// unsettledNow are the messages sent now under a submission ID that the
	// runtime has neither confirmed nor refused (send_now.go). Persisted, so
	// that no restart lets a retry send one of them a second time.
	unsettledNow []SentNowMessage
	thinking     []ThinkingBlock // persisted separately and exposed in the TUI snapshot
	// messages are the worker's messages between its steps, taken from
	// thinking for a status result (resultLocked); never stored.
	messages []WorkerMessage
	// The first time the service verified this request and its worker were finished.
	finishedSince time.Time
}

type RequestStatus struct {
	Request
	RequestWorkerStatus
	AwaitingAnswer bool `json:"awaiting_answer,omitempty"`
	// CredentialSources is set on a status read, not on a wait
	// (credential_sources.go).
	CredentialSources *CredentialSources `json:"credential_sources,omitempty"`
	WorktreeRecovery  *WorktreeRecovery  `json:"worktree_recovery,omitempty"`
	// AlsoStalled lists the other requests of a wait on several that are
	// stalled when the wait returns (stall.go).
	AlsoStalled        []StalledRequest       `json:"also_stalled,omitempty"`
	AlsoProgressChecks []RequestProgressCheck `json:"also_progress_checks,omitempty"`
	// AckID identifies the result, questions and stalls to confirm together.
	AckID string `json:"ack_id,omitempty"`
}

type RequestWorkerStatus struct {
	Profile string `json:"profile,omitempty"`
	Role    string `json:"role"`
	worker.StartPolicy
	Runtime        Runtime            `json:"runtime"`
	Provider       string             `json:"provider,omitempty"`
	EffectiveModel string             `json:"effective_model,omitempty"`
	BillingMode    worker.BillingMode `json:"billing_mode,omitempty"`
	AccountQuota   *AccountQuota      `json:"account_quota,omitempty"`
	CreditCap      *CreditCapStatus   `json:"credit_cap,omitempty"`
	// MCPServerStatuses are the states reported by the worker's runtime.
	MCPServerStatuses []worker.MCPServerStatus `json:"mcp_server_statuses,omitempty"`
	// ModelSilence is set while the runtime has sent nothing for longer than
	// the silence threshold, with no command running (docs/connection-loss.md).
	ModelSilence *ModelSilence    `json:"model_silence,omitempty"`
	ModelCall    *ModelCallStatus `json:"model_call,omitempty"`
	// Stalled is set while the request's runtime has been silent longer than
	// its stall limit (stall.go). The request stays working.
	Stalled       *Stall         `json:"stalled,omitempty"`
	ProgressCheck *ProgressCheck `json:"progress_check,omitempty"`
	// StallAfterSeconds is the worker's own stall limit; without it the
	// service's applies.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
	// MaxSteps is the read-only worker's step limit (step_limit.go).
	MaxSteps *int `json:"max_steps,omitempty"`
	// HeavySlot is set while a heavy command of the worker waits for a slot
	// of the machine-wide limit or runs with one (heavy_slots.go).
	HeavySlot *HeavySlotStatus `json:"heavy_slot,omitempty"`
	WorkerIdentity
	codex.ModelSettings
	Worktree        *Worktree `json:"worktree,omitempty"`
	WorktreeRemoved bool      `json:"worktree_removed,omitempty"`
	DiffBase        *DiffBase `json:"diff_base,omitempty"`
	worker.StartAccess
	RequiredCases []RequiredCase `json:"required_cases,omitzero"`
	WorkerClosed  bool           `json:"worker_closed,omitempty"`
	Usage         *WorkerUsage   `json:"usage,omitempty"`
	// CanRetry reports that the request failed and can run again: the worker
	// accepts a follow-up with the same task, in its worktree.
	CanRetry bool `json:"can_retry,omitempty"`
	// RetryNote warns when repeating a failed task could duplicate changes
	// or lead to another model refusal. CanRetry reports availability only.
	RetryNote string `json:"retry_note,omitempty"`
}

type Worker struct {
	WorkerIdentity
	RunBudget      *RunBudget         `json:"run_budget,omitempty"`
	RunCostGroup   string             `json:"run_cost_group,omitempty"`
	Profile        string             `json:"profile,omitempty"`
	Runtime        Runtime            `json:"runtime"`
	Provider       string             `json:"provider,omitempty"`
	EffectiveModel string             `json:"effective_model,omitempty"`
	BillingMode    worker.BillingMode `json:"billing_mode,omitempty"`
	AccountQuota   *AccountQuota      `json:"account_quota,omitempty"`
	MaxCredits     *int               `json:"max_credits,omitempty"`
	CreditCap      *CreditCapStatus   `json:"credit_cap,omitempty"`
	// MCPServerStatuses are the states reported by the worker's runtime.
	MCPServerStatuses []worker.MCPServerStatus `json:"mcp_server_statuses,omitempty"`
	codex.ModelSettings
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Role       string `json:"role"`
	worker.StartPolicy
	// CommitConvention is the profile's commit message convention the worker
	// started with; only a worker that commits carries it.
	CommitConvention string `json:"commit_convention,omitempty"`
	Status           string `json:"status"`
	LatestActivity   string `json:"latest_activity"`
	// ListActivity is supplied by the TUI snapshot, for selected and unselected workers.
	ListActivity *TUIWorkerActivity `json:"list_activity,omitempty"`
	// PendingQuestion is set only on the copies returned by ListWorkers.
	PendingQuestion string `json:"pending_question,omitempty"`
	// Stalled is set only on the copies returned by List, ListWorkers and
	// Snapshot, while the worker's active request is stalled.
	Stalled       *Stall         `json:"stalled,omitempty"`
	ProgressCheck *ProgressCheck `json:"progress_check,omitempty"`
	// ModelSilence is set only on the copies returned by List, ListWorkers and
	// Snapshot, while the worker's active request has been silent longer than
	// the silence threshold, below its stall limit as well.
	ModelSilence *ModelSilence    `json:"model_silence,omitempty"`
	ModelCall    *ModelCallStatus `json:"model_call,omitempty"`
	// StallAfterSeconds is the worker's own stall limit (stall_after_seconds);
	// without it the service's applies, and 0 turns stalls off.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
	// MaxSteps is a read-only worker's step limit per request (step_limit.go).
	MaxSteps *int `json:"max_steps,omitempty"`
	// HeavySlot is set only on the copies returned by List, ListWorkers and
	// Snapshot, while a heavy command of the worker waits for a slot or
	// runs with one (heavy_slots.go).
	HeavySlot *HeavySlotStatus `json:"heavy_slot,omitempty"`
	// InCorrectionLoop is set only on the copies returned by List, ListWorkers
	// and Snapshot, while the worker belongs to an active correction loop that
	// will send it another request, also during a correction hold when the
	// worker itself is ready.
	InCorrectionLoop bool `json:"in_correction_loop,omitempty"`
	// SendNowUnavailable is set only on the copies returned by List,
	// ListWorkers and Snapshot: why the runtime session of the worker's
	// running request cannot take a message mid-turn (delivery now).
	SendNowUnavailable string `json:"send_now_unavailable,omitempty"`
	// InterruptUnavailable is set only on the copies returned by List,
	// ListWorkers and Snapshot while the worker works: why its runtime does
	// not take a message with delivery interrupt (a stop ends its session).
	InterruptUnavailable string `json:"interrupt_unavailable,omitempty"`
	// LatestRequestCost is the cost record of the latest request, set only
	// on the copies returned by List, ListWorkers and Snapshot. The worker's
	// usage stays the session total; request_status adds the sum with a
	// request's reviews and correction rounds.
	LatestRequestCost *CostRecord `json:"latest_request_cost,omitempty"`
	// NextPaidStep identifies the optional follow-up to consider on an idle
	// writer. The reservation comes from RunBudget. Actual price is unknown.
	NextPaidStep string `json:"next_paid_step,omitempty"`
	// LatestCheckStatus is set on coordinator lists without command details.
	LatestCheckStatus string    `json:"latest_check_status,omitempty"`
	LatestRequestID   string    `json:"latest_request_id"`
	RequestIDs        []string  `json:"request_ids,omitempty"`
	Worktree          *Worktree `json:"worktree,omitempty"`
	WorktreeRemoved   bool      `json:"worktree_removed,omitempty"`
	// WorktreeHold is projected from service state for the TUI snapshot.
	WorktreeHold string `json:"worktree_hold,omitempty"`
	// DiffBase records the commits and snapshot directory of a read-only
	// worker started with diff_base.
	DiffBase *DiffBase `json:"diff_base,omitempty"`
	worker.StartAccess
	RequiredCases []RequiredCase `json:"required_cases,omitzero"`
	// WorktreeHandedTo names the worker a restart handed this worker's
	// worktree and branch to; the worktree is no longer this worker's.
	WorktreeHandedTo string `json:"worktree_handed_to,omitempty"`
	// AdoptedFrom names the worker a restart took this worker's worktree
	// from. Recovery of a start that never completed gives the worktree back.
	AdoptedFrom string `json:"adopted_from,omitempty"`
	Closed      bool   `json:"closed,omitempty"`
	ClosedBy    Sender `json:"closed_by,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
	ReviewOf    string `json:"review_of,omitempty"`
	// KeepsRunOpen is the run label whose writers this worker's start asked
	// to keep open (keep_run_open.go). A rename does not change it.
	KeepsRunOpen string `json:"keeps_run_open,omitempty"`
	// keepsRunOpenOwner is the conversation that declared KeepsRunOpen,
	// fixed at admission. A later owner of this worker does not change it.
	// Unexported so that no list carries it.
	keepsRunOpenOwner string

	// ClosedAt is recorded when the worker closes. Older records can omit it.
	ClosedAt time.Time `json:"closed_at,omitzero"`
	// LatestRequestStatus is filled in for the closed worker list.
	LatestRequestStatus string `json:"latest_request_status,omitempty"`

	// StartupFailed marks a worker whose runtime never started. Recovery keeps
	// its single failed request queryable without resurrecting the worker.
	StartupFailed  bool `json:"startup_failed,omitempty"`
	StartupPending bool `json:"startup_pending,omitempty"`
	// NativeSessionID is the backend-stored session the worker runs on.
	// Recovery retires the abandoned one when a replacement opens.
	NativeSessionID       string   `json:"native_session_id,omitempty"`
	AbandonedSessionIDs   []string `json:"abandoned_session_ids,omitempty"`
	NativeSessionRevision uint64   `json:"native_session_revision,omitempty"`
	copilotSessionCredits map[string]worker.SessionCredits
	// startsFreshSession keeps a restarted service from resuming the stored
	// session: the worker's last cancel gave it up (afterSessionEndedByCancel).
	startsFreshSession bool
	worktreeReturned   bool

	PendingModelSettings *codex.ModelSettings `json:"pending_model_settings,omitempty"`
	Usage                *WorkerUsage         `json:"usage,omitempty"`

	WorkerOwner
	// Requests predating per-request attribution use the owner from the
	// first worker record read by a build that supports it.
	legacyCostOwner *WorkerOwner
}

type WorkerList struct {
	Workers        []Worker                 `json:"workers"`
	Omitted        int                      `json:"omitted,omitempty"`
	RunCostReports map[string]RunCostReport `json:"run_cost_reports,omitempty"`
}

type Snapshot struct {
	AutoClosed []string `json:"auto_closed,omitempty"`
	// HistoryProblems is what the service could not restore at its start.
	HistoryProblems  []HistoryProblem   `json:"history_problems,omitempty"`
	Workers          []Worker           `json:"workers"`
	Requests         map[string]Request `json:"requests"`
	PlanLimits       *PlanLimits        `json:"plan_limits,omitempty"`
	ClaudePlanLimits *ClaudePlanLimits  `json:"claude_plan_limits,omitempty"`
	// RunCosts retains the label-only view for unambiguous labels.
	// RunCostReports separates each owner's runs and their visible costs.
	RunCosts       map[string]CostSum       `json:"run_costs,omitempty"`
	RunCostReports map[string]RunCostReport `json:"run_cost_reports,omitempty"`
	// ClosedWorkers carries the closed worker metadata requested by ps --run.
	ClosedWorkers []Worker `json:"closed_workers,omitempty"`

	Thinking map[string][]ThinkingBlock `json:"thinking,omitempty"`
}

const (
	readOnly  = "read-only"
	writing   = "writing"
	working   = "working"
	ready     = "ready"
	queued    = "queued"
	completed = "completed"
	failed    = "failed"

	// toolRunning is the status of a tool group whose call has not finished.
	toolRunning = "running"
)

var (
	ErrRequestNotFound = errors.New("request not found")
	ErrWorkerNotFound  = errors.New("worker not found")
)

type workerRun struct {
	worker  Worker
	active  *requestRun
	queue   []*requestRun
	wake    chan struct{}
	stopped chan struct{}

	activityEvidence toolActivityEvidence

	mcpStatusSource worker.MCPServerStatusSource
	// A Copilot cap still blocks this worker if writing the history failed.
	unsavedCopilotCap map[string]worker.SessionCredits
	// cleanupDone closes when the background cleanup of a close that found the
	// request loop already ended has finished.
	cleanupDone    chan struct{}
	openCodeAccess worker.Access
	startupDone    chan struct{}
	// reopenSession makes the next request open a fresh backend session, so a
	// changed model takes effect; it also drops a pending resume.
	reopenSession bool
	// resumeStoredSession makes the next session the worker opens resume the
	// stored session it owns: the first one after a service restart, and the
	// one after a cancel whose runtime process the service had to end
	// (cancel.go). Every other reopen (a lost session, a model change, a
	// cancel of a stalled request) starts fresh.
	resumeStoredSession bool
	// What can still change the worktree between two requests
	// (settleWorktree): holder is the worker's last session until its end is
	// confirmed, unconfirmed is set while it could not end what it started, and
	// leftovers ends what an earlier service left.
	holder      worker.WorktreeHolder
	unconfirmed bool
	leftovers   func(context.Context) error
	// A sweep can only clear the attempts it observed when it began.
	leftoversGeneration uint64
	settling            sync.Mutex
	// stopEndedSession says what showed, at a cancel, that the worker's
	// runtime ends its session when a turn is stopped; interrupt & send is
	// off for the worker from then on (stopEndsSession).
	stopEndedSession string
	// missingSince is when the finished-worker monitor first found the
	// worker's checkout missing in a row of checks; zero while it is present.
	missingSince time.Time
	// base is the resolved start point of a writing worker's worktree; the
	// zero value means the checkout's HEAD.
	base worktreeBase
	// adopt is the worktree a restart hands to this worker at start.
	adopt *adoptedWorktree
	// restarting is the request a restart is handing over to a new worker;
	// meanwhile the worker takes no follow-up and cannot be closed.
	restarting *requestRun
	// heavy is the worker's share of the heavy-command slots.
	heavy heavyUse
}

type requestRun struct {
	startDirty       *bool // For the revision notice sent to this turn only.
	unrecordedEnd    bool
	budgetReserved   bool
	budgetReturned   bool
	budgetMeterError bool
	output           runtimeOutput
	request          Request
	modelChange      codex.ModelSettings
	done             chan struct{}
	cancelContext    context.Context
	cancel           context.CancelFunc
	// wip is set when the cancel asked for the request's partial changes to
	// be committed; wipDone, once that was tried. wipBlocked is why it must
	// not be tried: a process of the worker may still change the worktree.
	wip, wipDone bool
	wipBlocked   string
	// front marks a message that was queued ahead of the others by its
	// delivery mode; a later one of the same kind goes behind it.
	front bool
	// steering takes messages into the request's running turn (delivery
	// now) while the backend attaches it.
	steering *worker.Steering
	// sending is open while a message sent now is being handed to the
	// running turn and closed when it was recorded or refused. One message
	// is handed over at a time, so they are recorded in the order the
	// runtime took them, and the turn's end waits for it (awaitSendNow).
	sending chan struct{}
	// unconfirmedNow are the messages sent now that the runtime has not
	// confirmed: the one being handed over, and those whose Send now
	// reported the outcome unknown. A late confirmation records them.
	unconfirmedNow []*pendingSentNow
	nextSentNowID  uint64
	// steps counts the runtime's steps of the request for its worker's step
	// limit; askingForResult is open while the service asks the worker for
	// its result at that limit, and the turn's end waits for it
	// (step_limit.go).
	steps           int
	askingForResult chan struct{}
	progressTimer   *time.Timer
	// A model, provider or billing observation also needs a worker save.
	workerProgressPending bool
	// grants are the command classes the user allowed for this worker during
	// this request (Allow for this worker); they end with the request.
	grants []sandbox.Pattern
	// trusted is the repository's list of trusted commands from the
	// worktree's base commit, read when the request started.
	trusted worker.TrustedCommands

	// Only the original request uses these during a live correction loop.
	// Recovery keeps its durable links and stops the loop.
	correctionOwner string
	reviewedCode    string
	// correctionBasis is set on a correction round when it is reserved: the
	// checkout its prompt may go out on.
	correctionBasis *correctionBasis

	// malformedVerdict is a reviewer's first reply when it held no verdict
	// and the service asked again.
	malformedVerdict string
	// Retain the original capture until the panel can hand it to its verifier.
	verificationSnapshot *reviewSnapshot
	modelCallStarted     time.Time

	// lastEvent is when the runtime last sent anything for this request.
	// silent is set while the worker shows that the model provider stays
	// silent; silenceActivity is the text it shows (model_silence.go).
	lastEvent       time.Time
	silenceTimer    *time.Timer
	silent          bool
	silenceActivity string

	// watching is set from the prompt until the request stops running.
	// quietEpisode counts the restarts of its silence clock; stalled is set
	// while the current silence passed the stall limit, since stalledAt.
	// stallConfirmed records, per conversation, the last episode it
	// confirmed with an ack (stall.go).
	watching       bool
	quietEpisode   int
	stalled        bool
	stalledAt      time.Time
	stallConfirmed map[string]int
	toolProgress   toolProgress
	// restart is set once a restart of this request has begun (restart_request.go).
	restart *requestRestart
	// stalledAtCancel is set when the request was stalled as it was
	// canceled: its session may carry the fault, so it ends (finishTurn).
	stalledAtCancel bool
	// permissions are the runtime's permission requests that wait for the
	// service's answer (runtime_permissions.go).
	permissions runtimePermissions
	// heavyWaiting counts the request's commands that wait for a
	// heavy-command slot; the stall clock does not run meanwhile.
	// heavyHolds are the places that end with an event of the request or
	// its turn; heavyClosed is set once the turn ended (heavy_slots.go).
	heavyWaiting int
	heavyHolds   map[string]*heavyHold
	heavyClosed  bool
}

type Service struct {
	budgetStarts   map[string]budgetStart
	budgetError    error
	context        context.Context
	privateSession bool
	binary         string
	requestState
	backends         *worker.Registry
	mu               sync.Mutex
	tuiSnapshotState tuiSnapshotState
	// sendingNow are the submission IDs of messages that are being handed
	// to a running turn (delivery now) outside the service lock.
	sendingNow map[string]bool
	// unknownNow holds unconfirmed Send now outcomes until a late
	// confirmation arrives. A restart restores those whose submission ID the
	// request record still lists as unsettled (restoreUnsettledSendNow).
	unknownNow       map[string]unknownSendNow
	startingFrom     map[string]int
	removing         map[string]bool
	active           sync.WaitGroup
	pendingApprovals map[string]pendingApproval
	pendingQuestions map[string]pendingQuestion
	approvalSequence uint64
	deliveryChanged  chan struct{}
	// bundles are the issued, unconfirmed ack IDs by ID; confirmedAcks the
	// confirmed ones of the last seven days (delivery_bundle.go).
	bundles        map[string]*deliveryBundle
	confirmedAcks  map[string]confirmedAck
	bundleSequence int64
	// bundleLeftovers are the entries a run bundle left out for its byte
	// budget; the next wait returns them without debounce (run_wait.go).
	bundleLeftovers  map[string]bool
	planLimits       *PlanLimits
	claudePlanLimits *ClaudePlanLimits
	readPlanLimits   sync.Once
	// planLimitsFile is the file of the state root that every service writes
	// what it reads to (plan_limits_file.go); planLimitsRefresh is how often
	// an open Codex session is asked again (plan_limits_refresh.go).
	planLimitsFile    *planLimitsFile
	planLimitsRefresh time.Duration
	// memoryPlanLimits stands in for the file in a service without one.
	memoryPlanLimits     *planLimitsFile
	memoryPlanLimitsOnce sync.Once
	// quotaReads are the account quota reads of other sources than Copilot
	// (account_quotas_reads.go).
	quotaReads quotaReads
	cleanupKey string
	autoClosed []string

	// historyProblems is what the restore could not restore.
	historyProblems []HistoryProblem

	notifyAttention   func(WorkerAttention)
	notifyFinished    func(WorkerFinished)
	conversationViews map[string]int
	// attentionWatches are the connected TUIs, oldest first.
	attentionWatches []*attentionWatch
	// pendingAttention holds notification offers and reservations by event ID.
	pendingAttention map[string]*pendingAttention

	providerQuotaPath string
	// copilotQuota is the cached remaining Copilot AI credits.
	copilotQuota copilotQuotaCache
	// silenceThreshold is how long a runtime can stay quiet before its worker
	// shows the silence; zero turns that off.
	silenceThreshold time.Duration
	// stallLimit is how long a runtime can stay quiet before its request is
	// stalled, for workers started without their own limit; zero turns it off.
	stallLimit    time.Duration
	reviewTimeout time.Duration
	// correctionHold is how long a correction waits for dismissals when the
	// reviewed change carries later instructions. now and afterFunc are the
	// clock of that hold, replaceable in tests.
	correctionHold time.Duration
	// checkTimeout is the time limit of each check command; checkRunner runs
	// one, the host sandbox unless a test replaces it (check.go).
	checkTimeout time.Duration
	checkRunner  func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error)
	// releaseCheck removes the record of a check's processes once nothing of
	// the check runs; tests replace it (check.go).
	releaseCheck func(*runtimeowner.Attempt) error
	now          func() time.Time
	afterFunc    func(time.Duration, func())
	// heavySlots is the machine-wide store of heavy-command slots, shared
	// with the other services of the state root; nil limits nothing.
	heavySlots *heavyslots.Store
	// trustedCommandsFile records the repository lists the user confirmed.
	trustedCommandsFile string

	workerProfilesDirectory string

	githubClient       githubpr.Client
	githubObservations map[string]cachedGitHubPR

	// signInCheck refuses a start whose runtime is not signed in; nil skips
	// the check.
	signInCheck SignInCheck

	// versionReader reads a runtime's --version for runtime_capabilities;
	// versions caches what it read. versionsMu guards both, apart from mu,
	// because a read runs a program.
	versionsMu    sync.Mutex
	versionReader VersionReader
	versions      map[Runtime]cachedVersion

	// models holds what list_models fetches and caches (model_catalog.go).
	models modelCatalogs
}

func NewService(ctx context.Context, stateDir, codexBinary, providerQuotaPath string) (*Service, error) {
	return newLiveService(ctx, stateDir, codexBinary, providerQuotaPath, false)
}

// NewSessionService restores a private session, whose delivery scope is its
// session ID even when individual workers have no owner ID.
func NewSessionService(ctx context.Context, stateDir, codexBinary, providerQuotaPath string) (*Service, error) {
	return newLiveService(ctx, stateDir, codexBinary, providerQuotaPath, true)
}

func newLiveService(ctx context.Context, stateDir, codexBinary, providerQuotaPath string, private bool) (*Service, error) {
	// Workers can open long before gh runs. Keep the same absolute config
	// paths in the service environment for both consumers.
	config, err := sandbox.GitHubConfigEnv()
	if err != nil {
		return nil, err
	}
	for name, path := range config {
		if err := os.Setenv(name, path); err != nil {
			return nil, fmt.Errorf("set %s for the service: %w", name, err)
		}
	}
	s := newService(ctx, stateDir, codexBinary, providerQuotaPath)
	s.privateSession = private
	if err := s.restore(); err != nil {
		return nil, err
	}
	s.restoreBudgetStarts()
	s.watchLeftovers()
	s.restoreBundles()
	s.removeStaleDiffSnapshots()
	s.reportCopilotScratch()
	// It reads the workers before retryLeftoverCleanup starts to change them.
	s.endLeftoversInBackground()
	s.startRuntimeCleanup()
	s.retryLeftoverCleanup()
	s.resumeAcceptedRemovals()
	s.startRuntimeRecordPruning()

	return s, nil
}

// CheckHistory reads stateDir the way a service start restores it and
// returns what the start would not restore. An error means the start would
// fail. It takes no lock, writes nothing and changes no checkout, so it can
// run beside the service that owns stateDir.
func CheckHistory(stateDir string) ([]HistoryProblem, error) {
	problems, _, err := CheckHistoryMigration(stateDir)
	return problems, err
}

// CheckHistoryMigration also reports where the next start will back up
// combined records. An empty path means no migration is planned.
func CheckHistoryMigration(stateDir string) ([]HistoryProblem, string, error) {
	s := newService(context.Background(), stateDir, "", "")
	s.historyCheck = true
	if err := s.restore(); err != nil {
		return nil, "", err
	}
	return s.historyProblems, s.migrationBackup, nil
}

// restore loads the recorded history into a new service.
func (s *Service) restore() error {
	if err := s.restoreHistory(); err != nil {
		return fmt.Errorf("restore history: %w", err)
	}
	// A worker whose removal record cannot be read is set aside too.
	_ = s.restoreWorktreeRemovals(func(run *workerRun, err error) error {
		s.setWorkerAside(run, err)
		return nil
	})
	if err := s.restoreRestarts(); err != nil {
		return err
	}
	s.restoreUnsettledSendNow()
	if s.historyCheck {
		return s.planMigration()
	}
	return nil
}

func newService(ctx context.Context, stateDir, codexBinary, providerQuotaPath string) *Service {
	s := &Service{
		context: ctx, requestState: newRequestState(stateDir), binary: codexBinary, providerQuotaPath: providerQuotaPath, cleanupKey: rand.Text(),
		sendingNow:       make(map[string]bool),
		unknownNow:       make(map[string]unknownSendNow),
		startingFrom:     make(map[string]int),
		removing:         make(map[string]bool),
		pendingApprovals: make(map[string]pendingApproval),
		pendingQuestions: make(map[string]pendingQuestion),
		silenceThreshold: DefaultSilenceThreshold,
		stallLimit:       DefaultStallLimit,
		reviewTimeout:    15 * time.Minute,
		correctionHold:   DefaultCorrectionHold,
		now:              time.Now,

		workerProfilesDirectory: stateDir,
	}
	s.afterFunc = func(delay time.Duration, run func()) {
		timer := time.AfterFunc(delay, run)
		// A stopped service leaves the hold to recovery, which records interrupted.
		context.AfterFunc(ctx, func() { timer.Stop() })
	}
	s.planLimitsRefresh = DefaultPlanLimitsRefresh
	// The cache reads the clock of the service, so a test that sets one sees
	// the same time everywhere.
	s.copilotQuota.now = func() time.Time { return s.currentTime() }
	s.copilotQuota.saved = func(snapshot *storedCopilot) {
		s.persistPlanLimits(func(doc *planLimitsDocument) { doc.mergeCopilot(snapshot) })
	}
	s.backends = newBackends(s)
	return s
}

// Start admits a worker request before provisioning its backend so a runtime
// startup failure stays queryable by request ID and replayable through the
// submission ID. Pre-admission validation errors return directly: a missing
// task or repository, invalid launch settings, a repository that is not a
// Git checkout, or a submission ID that identifies a different submission.
// Everything after admission — worktree
// creation and external runtime startup — completes the recorded request
// with the failure instead.
func (s *Service) Start(input StartInput) (Receipt, error) {
	if strings.TrimSpace(input.Task) == "" {
		return Receipt{}, errors.New("task is required")
	}
	if strings.TrimSpace(input.Repository) == "" {
		return Receipt{}, errors.New("repository is required")
	}
	repositoryPath, err := filepath.Abs(input.Repository)
	if err != nil {
		return Receipt{}, err
	}

	if err := input.validateRunBudget(); err != nil {
		return Receipt{}, err
	}
	if input.KeepRunOpen && workerLabel(input.RunLabel) == "" {
		return Receipt{}, errors.New("keep_run_open requires a run_label")
	}
	input.RunBudget = clonePtr(input.RunBudget)
	asked := askedStart(input.Options())
	submission, prepared, err := s.prepareStart(asked, input, repositoryPath)
	if err != nil {
		return Receipt{}, err
	}

	s.mu.Lock()
	receipt, found, err := s.replayLocked(submission, input.Task, Coordinator)
	budgetErr := s.budgetError
	s.mu.Unlock()
	if found {
		return receipt, err
	}
	if input.RunBudget != nil && budgetErr != nil {
		return Receipt{}, budgetErr
	}

	launch, err := s.resolveStart(asked, prepared)
	if err != nil {
		return Receipt{}, err
	}
	if input.KeepRunOpen && launch.Role != writing {
		return Receipt{}, errors.New("keep_run_open applies only to writing workers")
	}
	// Without an identity the run would take in every unowned writer of the
	// shared service. A private session has only one conversation.
	if input.KeepRunOpen && !s.privateSession && input.WorkerOwner.OwnerID == "" {
		return Receipt{}, errors.New("keep_run_open requires a conversation ID (CODEX_THREAD_ID or CLAUDE_CODE_SESSION_ID)")
	}

	repository, err := filepath.EvalSymlinks(repositoryPath)
	if err != nil {
		return Receipt{}, fmt.Errorf("resolve repository: %w", err)
	}
	if _, err := os.Stat(filepath.Join(repository, ".git")); err != nil {
		return Receipt{}, fmt.Errorf("%s is not a Git checkout: %w", repository, err)
	}

	// Refuse sign-in and MCP selection problems before creating a worker or
	// worktree.
	if err := s.checkStartRuntime(s.context, launch, repository); err != nil {
		return Receipt{}, err
	}
	if err := s.resolveLaunchModels(s.context, &launch); err != nil {
		return Receipt{}, err
	}
	if err := s.validateReviewModel(s.context, launch.Reviewer); err != nil {
		return Receipt{}, err
	}

	inspectionContext, cancel := context.WithTimeout(s.context, cleanupTimeout)
	sourceUse, err := lockSourceCheckout(inspectionContext, repository)
	cancel()
	if err != nil {
		return Receipt{}, err
	}

	run := &workerRun{
		worker:      launch.newWorker("worker_"+rand.Text(), repository, input),
		wake:        make(chan struct{}, 1),
		startupDone: make(chan struct{}),
		base:        launch.base,
		adopt:       input.adopt,
	}

	s.mu.Lock()
	if err := s.context.Err(); err != nil {
		s.mu.Unlock()
		sourceUse.Close()
		return Receipt{}, err
	}
	if receipt, found, err := s.replayLocked(submission, input.Task, Coordinator); found {
		s.mu.Unlock()
		sourceUse.Close()
		return receipt, err
	}
	if s.removing[repository] {
		s.mu.Unlock()
		sourceUse.Close()
		return Receipt{}, errors.New("source checkout is being removed")
	}
	owner, err := s.adoptOwnerLocked(input.WorkerOwner, input.ConversationLabel)
	if err != nil {
		s.mu.Unlock()
		sourceUse.Close()
		return Receipt{}, err
	}
	run.worker.WorkerOwner = owner
	if run.worker.KeepsRunOpen != "" {
		run.worker.keepsRunOpenOwner = owner.OwnerID
	}
	if err := s.checkBudgetMembershipLocked(run.worker); err != nil {
		s.mu.Unlock()
		sourceUse.Close()
		return Receipt{}, err
	}
	submission.ResolvedAccess = launch.accessReport()
	request := s.newRequest(run.worker, input.Task, Coordinator, submission, launch.Reviewer)
	request.request.RestartOf = input.restartOf
	if err := s.recordStartLocked(run, request); err != nil {
		s.mu.Unlock()
		sourceUse.Close()
		return Receipt{}, err
	}

	receipt = request.request.Receipt.withReview(launch.Reviewer)
	receipt.AccessReport = clonePtr(submission.ResolvedAccess)
	go s.startWorker(run, run.worker, request, sourceUse, nil)
	s.mu.Unlock()
	return receipt, nil
}

func (s *Service) recordStartLocked(run *workerRun, request *requestRun) error {
	if err := s.admitWorker(run, request); err != nil {
		request.cancel()
		return fmt.Errorf("record accepted start: %w", err)
	}

	run.stopped = make(chan struct{})
	s.startingFrom[run.worker.Repository]++
	s.active.Add(1)
	return nil
}

// A failed start is no longer addressable. Only its owner may learn about it.
func (s *Service) visibleFailedStartLocked(workerID, ownerID string) (Worker, bool) {
	w := s.failedStarts[workerID]
	owns := s.privateSession || (ownerID != "" && ownerID == w.OwnerID)
	if !owns || !w.StartupFailed || s.setAside[workerID] {
		return Worker{}, false
	}
	return w, true
}

func (s *Service) Submit(input SubmitInput, sender Sender) (Receipt, error) {
	if input.RunLabel != "" {
		return Receipt{}, errors.New("run_label requires a run submission")
	}
	return s.submit(input, sender, nil, nil)
}

// submit accepts a request. A non-nil prepare runs under the service lock once
// the worker accepts requests, so a check or change it makes and the queued
// request form one step. Its returned undo runs under the lock when the
// request is then refused.
// A retry names the failed request it repeats in retry (restart.go); it is
// not part of SubmitInput, which callers fill from JSON.
func (s *Service) submit(input SubmitInput, sender Sender, retry *retryOrigin, prepare func(*workerRun) (undo func(), err error)) (Receipt, error) {
	receipt, err := s.submitScoped(s.context, input, sender, retry, prepare, nil)
	var closed *closedWorkerError
	if errors.As(err, &closed) {
		err = closed.explain(s.context)
	}
	return receipt, err
}

func validateSubmit(input SubmitInput, sender Sender) (codex.ModelSettings, error) {
	if strings.TrimSpace(input.Task) == "" {
		return codex.ModelSettings{}, errors.New("task is required")
	}
	if input.SubmissionID != "" && sender != Coordinator && !(sender == User && input.Delivery == DeliveryNow) {
		return codex.ModelSettings{}, errors.New("only the coordinating agent can supply a submission ID")
	}
	if input.Profile != "" && sender != Coordinator {
		return codex.ModelSettings{}, errors.New("only the coordinating agent can apply a worker profile to a request")
	}
	if input.NoReview && (input.Reviewer.requested() || input.Reviewer.VerifyFindings != nil) {
		return codex.ModelSettings{}, errNoReviewWithReviewer
	}
	if err := input.Delivery.validate(); err != nil {
		return codex.ModelSettings{}, err
	}
	return requestModelChange(input, sender)
}

func (s *Service) submitScoped(ctx context.Context, input SubmitInput, sender Sender, retry *retryOrigin, prepare func(*workerRun) (undo func(), err error), target *runSubmitTarget) (Receipt, error) {
	change, validationErr := validateSubmit(input, sender)
	if validationErr != nil && target == nil {
		return Receipt{}, validationErr
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	submission := submission{ID: input.SubmissionID, Target: input.WorkerID, Profile: input.Profile, Delivery: input.Delivery.normalized(),
		ModelSettings: change, Reviewer: input.Reviewer, NoReview: input.NoReview}
	var profile WorkerProfile
	var run *workerRun
	var err, lookupErr error
	var applied codex.ModelSettings
	reviewer := input.Reviewer
	modelChecked := false
	for {
		if err := s.waitContextError(ctx); err != nil {
			return Receipt{}, err
		}
		// Recheck ownership and closure after selecting the run, including
		// after waiting for startup or checking a profile.
		if target != nil {
			run, err = s.runSubmitWorkerLocked(input.WorkerID, target)
			if err != nil {
				return Receipt{}, err
			}
		}
		if validationErr != nil {
			return Receipt{}, validationErr
		}
		if targetRun, err := s.workerLocked(input.WorkerID); err == nil {
			if err := checkBudgetSubmit(targetRun.worker, input, sender); err != nil {
				return Receipt{}, err
			}
			if targetRun.worker.RunBudget != nil {
				submission.BudgetOwner = targetRun.worker.OwnerID
			}
		}
		if receipt, found, err := s.replayLocked(submission, input.Task, sender); found {
			return receipt, err
		}
		if target != nil && target.closed {
			return Receipt{}, errWorkerClosed
		}
		if lookupErr != nil {
			return Receipt{}, lookupErr
		}
		if input.Profile != "" && profile.Name == "" {
			s.mu.Unlock()
			profile, lookupErr = s.WorkerProfile(input.Profile)
			s.mu.Lock()
			if lookupErr != nil && target == nil {
				return Receipt{}, lookupErr
			}
			if !input.NoReview {
				reviewer = reviewer.withDefaults(profile.Reviewer)
			}
			continue
		}

		if target == nil {
			run, err = s.workerLocked(input.WorkerID)
			if err != nil {
				if w, ok := s.visibleFailedStartLocked(input.WorkerID, input.WorkerOwner.OwnerID); ok && w.Closed {
					return Receipt{}, newClosedWorkerError(w)
				}
				return Receipt{}, err
			}
		}
		if run.worker.StartupPending {
			s.mu.Unlock()
			select {
			case <-run.startupDone:
			case <-ctx.Done():
			case <-s.context.Done():
			}
			s.mu.Lock()
			continue
		}

		if run.worker.ReviewOf != "" {
			return Receipt{}, errors.New("an independent reviewer accepts only its assigned review")
		}
		if run.worker.ProjectOnly && reviewer.requested() {
			return Receipt{}, errProjectReview
		}
		if err := s.validateReviewers(reviewer, run.worker.Role); err != nil {
			return Receipt{}, err
		}
		if sender != Coordinator && reviewer.requested() {
			return Receipt{}, errors.New("only the coordinating agent can request an independent review")
		}
		if modelChecked {
			break
		}
		runtime := run.worker.Runtime.orDefault()
		if s.runtimeModelChange(runtime).InSession {
			applied = change
			if s.profileModelSettingsApply(profile, run.worker) {
				applied.Model = cmp.Or(change.Model, profile.Model)
				applied.Effort = cmp.Or(change.Effort, profile.Effort)
			}
		}
		if !needsCodexFamily(runtime, applied.Model) && !s.needsReviewModelLookup(reviewer) {
			break
		}

		s.mu.Unlock()
		resolve := s.codexModelResolver(ctx)
		applied, lookupErr = resolve(runtime, applied)
		if lookupErr == nil {
			reviewer, lookupErr = reviewer.resolveModelFamilies(resolve)
		}
		if lookupErr == nil {
			lookupErr = s.validateReviewModel(ctx, reviewer)
		}
		s.mu.Lock()
		if lookupErr != nil && target == nil {
			return Receipt{}, lookupErr
		}
		modelChecked = true
	}

	if run.worker.Closed {
		return Receipt{}, newClosedWorkerError(run.worker)
	}
	if handed := run.restarting; handed != nil {
		return Receipt{}, fmt.Errorf("request %s of this worker is being restarted with another model; wait for the restart and send the follow-up to the new worker", handed.request.RequestID)
	}
	// A backend without in-session changes accepts the worker's own values.
	if !s.runtimeModelChange(run.worker.Runtime).InSession {
		if !sameModelSettings(change, run.worker.ModelSettings) {
			return Receipt{}, fmt.Errorf("model changes on follow-up requests are unavailable for %s", run.worker.Runtime.Label())
		}
	}
	if run.worker.WorktreeRemoved {
		return Receipt{}, errors.New("worker worktree was removed")
	}
	if tree := run.worker.Worktree; tree != nil && s.removing[tree.Path] {
		return Receipt{}, errors.New("worker worktree is being removed")
	}

	if err := run.checkMessageTargetLocked(input); err != nil {
		return Receipt{}, err
	}
	plan, err := s.planDeliveryLocked(run, input, sender)
	if err != nil {
		return Receipt{}, err
	}
	if plan.into != nil {
		if run.worker.RunBudget != nil {
			return Receipt{}, refuseSendNow("a budgeted run requires a separate reservation for each new prompt; queue the message")
		}
		return s.sendNowLocked(ctx, run, plan.into, input, sender, target)
	}

	var undo func()
	if prepare != nil {
		var err error
		if undo, err = prepare(run); err != nil {
			return Receipt{}, err
		}
	}

	var owner WorkerOwner
	if sender == Coordinator && input.WorkerOwner.OwnerID != "" {
		var err error
		if owner, err = s.adoptOwnerLocked(input.WorkerOwner, input.ConversationLabel); err != nil {
			return Receipt{}, err
		}
	}
	worker := run.worker
	if owner.OwnerID != "" {
		worker.WorkerOwner = owner
	}
	request := s.newRequest(worker, input.Task, sender, submission, reviewer)
	request.modelChange = applied
	request.request.Receipt.Model = applied.Model
	request.request.IgnoredProfileFields = s.ignoredFollowUpFields(profile, worker)
	if retry != nil {
		request.request.RetryOf = retry.of
		request.request.CarriedSentNow = slices.Clone(retry.carried)
		request.request.RepeatedSentNow = slices.Clone(retry.repeated)
	}
	receipt, err := s.acceptLocked(run, worker, request, plan)
	if err != nil && undo != nil {
		undo()
	}
	return receipt, err
}

// acceptLocked records a request and hands it to the worker: it starts at
// once on an idle worker and otherwise joins the queue, in the place the
// plan gives it. A plan that stops the running request does so only once the
// new request is recorded.
func (s *Service) acceptLocked(run *workerRun, worker Worker, request *requestRun, plan deliveryPlan) (Receipt, error) {
	var sourceUse *os.File
	if run.stopped == nil {
		ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
		var err error
		sourceUse, err = lockSourceCheckout(ctx, worker.Repository)
		cancel()
		if err != nil && !(worker.Worktree != nil && errors.Is(err, os.ErrNotExist)) {
			request.cancel()
			return Receipt{}, err
		}
	}

	var stopped *requestRun
	// Only the request the plan chose is stopped, and only while it still
	// runs. If it finished meanwhile and a queued request started, that one
	// is not the one the message was meant for: the message just goes to the
	// front of the queue.
	if plan.stop != nil && plan.target != nil && run.active == plan.target && !run.active.isCanceled() {
		stopped = run.active
		request.request.InterruptedRequestID = stopped.request.RequestID
		if stopped.stalled {
			request.request.ContextLoss = interruptContextLoss(run.worker.Runtime, stopped.request.RequestID, stalledSessionEnds)
		}
		request.request.CarriedSentNow = append(request.request.CarriedSentNow, withoutStepLimitRequests(stopped.request.SentNow)...)
	}
	receipt := request.request.Receipt.withReview(request.request.Reviewer)
	ownerChanged := run.worker.OwnerID != worker.OwnerID
	previous := s.requests[run.worker.LatestRequestID]
	endsQueue, err := s.acceptRequest(run, worker, request, plan.front)
	if err != nil {
		request.cancel()
		if sourceUse != nil {
			sourceUse.Close()
		}
		return Receipt{}, fmt.Errorf("record accepted request: %w", err)
	}

	worker = run.worker
	if stopped != nil {
		// Before the correction loop below stops its round for the
		// intervening request: the first source recorded is the one kept.
		// No WIP commit: stopped.wip stays unset.
		stopped.request.InterruptedBy = receipt.RequestID
		if err := s.cancelActiveLocked(run, *plan.stop); err != nil {
			log.Printf("interrupt request %s: %v", stopped.request.RequestID, err)
		}
	}
	// A message that goes ahead of the queue is not intervening in the loop
	// of the last queued request: that one still runs after it.
	if request.request.CorrectionRootID == "" && previous != nil && endsQueue {
		if root := s.activeCorrectionLocked(previous.request); root != nil {
			reason := "intervening request"
			if ownerChanged {
				reason = "ownership changed"
			}
			s.stopCorrectionLocked(root, reason)
			if previous == run.active && previous.request.CorrectionRootID != "" {
				if err := s.cancelActiveLocked(run, CancelSource{Source: CancelFromService, Reason: reason}); err != nil {
					log.Printf("cancel correction round: %v", err)
				}
			}
		}
	}
	if ownerChanged {
		s.notifyDeliveryLocked()
	}
	if run.active == request {
		select {
		case run.wake <- struct{}{}:
		default:
		}
	}

	if run.stopped == nil {
		run.stopped = make(chan struct{})
		s.active.Add(1)
		go func() {
			defer s.active.Done()
			defer close(run.stopped)
			s.run(run, worker, sourceUse, nil)
		}()
	}

	return receipt, nil
}

// List lists every worker of the service for a coordinating agent.
func (s *Service) List() WorkerList {
	return s.ListWorkers("", true)
}

// ListWorkers lists the workers for a coordinating agent. Without all, it
// lists those of the conversation ownerID; a caller without a conversation
// identity cannot be told apart and gets every worker. Each worker shows its
// owner's label. The filter is a visibility default that keeps conversations
// from mistaking each other's workers for their own, not isolation: all
// returns everything, and any local process can reach the coordinator socket.
// The owner ID stays out of the list only because the list has no use for it.
func (s *Service) ListWorkers(ownerID string, all bool) WorkerList {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.listWorkersLocked(ownerID, all)
	list.RunCostReports = s.runCostReportsLocked(list.Workers, ownerID, all)
	return list
}

func (s *Service) listWorkersLocked(ownerID string, all bool) WorkerList {
	workers := s.workerSnapshotsLocked()
	if !all && ownerID != "" {
		workers = slices.DeleteFunc(workers, func(worker Worker) bool { return worker.OwnerID != ownerID })
	}

	questions := make(map[string]Question, len(s.pendingQuestions))
	for _, pending := range s.pendingQuestions {
		id := pending.worker.worker.ID
		question := pending.request.request.Questions[pending.index]
		if earliest, found := questions[id]; !found || question.RequestedAt.Before(earliest.RequestedAt) {
			questions[id] = question
		}
	}
	for i := range workers {
		owner := workers[i].WorkerOwner
		workers[i].WorkerOwner = WorkerOwner{}
		if owner.OwnerID != "" {
			workers[i].OwnerLabel = owner.normalized().OwnerLabel
		}
		workers[i].PendingQuestion = questions[workers[i].ID].summary()
		if latest := s.requests[workers[i].LatestRequestID]; latest != nil && latest.request.Check != nil {
			workers[i].LatestCheckStatus = latest.request.Check.Status
		}
		workers[i].ClosedAt = time.Time{}
	}

	return CompactWorkerList(WorkerList{Workers: workers})
}

// MaxListedActivity is the longest latest_activity a worker list returns.
const MaxListedActivity = 120

// CompactWorkerList shortens what a coordinator reads in a worker list:
// latest_activity becomes one line of at most MaxListedActivity characters,
// and an unknown billing mode is left out. The full command stays in the
// request's steps. It is idempotent, so a client can apply it to the answer of
// an older service.
func CompactWorkerList(list WorkerList) WorkerList {
	workers := slices.Clone(list.Workers)
	for i := range workers {
		workers[i].omitCheckDetails()
		workers[i].LatestActivity = OneLineActivity(workers[i].LatestActivity, MaxListedActivity)
		if workers[i].BillingMode == worker.BillingUnknown {
			workers[i].BillingMode = ""
		}
	}
	list.Workers = workers

	return list
}

// OneLineActivity joins the lines of text and cuts it to at most limit
// characters, ending in an ellipsis when it was cut.
func OneLineActivity(text string, limit int) string {
	line := strings.Join(strings.Fields(text), " ")
	runes := []rune(line)
	if len(runes) <= limit {
		return line
	}

	return string(runes[:limit-1]) + "…"
}

func (s *Service) Snapshot() Snapshot {
	return s.SnapshotForRun("")
}

// SnapshotForRun includes the closed workers of label for a filtered ps.
func (s *Service) SnapshotForRun(label string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	workers := s.snapshotWorkersLocked(true)
	data := s.snapshotMetadataLocked(workers)
	data.Workers, data.Requests = workers, make(map[string]Request)
	if label = workerLabel(label); label != "" {
		data.ClosedWorkers = s.closedWorkersForRunLocked(label)
	}
	for _, worker := range data.Workers {
		for _, id := range worker.RequestIDs {
			request, thinking := s.snapshotRequestLocked(id)
			request.RunCostGroup = s.projectRunCostGroupLocked(worker, request)
			if len(thinking) != 0 {
				if data.Thinking == nil {
					data.Thinking = make(map[string][]ThinkingBlock)
				}
				data.Thinking[id] = thinking
			}
			data.Requests[id] = request
		}
	}
	return data
}

func (s *Service) snapshotMetadataLocked(workers []Worker) Snapshot {
	reports := s.runCostReportsLocked(workers, "", true)
	return Snapshot{
		AutoClosed: slices.Clone(s.autoClosed), HistoryProblems: cloneHistoryProblems(s.historyProblems),
		PlanLimits: s.planLimits, ClaudePlanLimits: s.claudePlanLimits, RunCosts: legacyRunCosts(reports), RunCostReports: reports,
	}
}

func (s *Service) snapshotRequestLocked(id string) (Request, []ThinkingBlock) {
	r := s.requests[id].request.snapshot()
	thinking := slices.Clone(r.thinking)
	r.thinking = nil
	if r.Correction != nil {
		r.Correction = s.correctionResultLocked(r)
	}
	r.Cost, r.CostTotal = costView(r.Cost), s.costTotalLocked(id)
	r.Approvals, r.Questions = slices.Clone(r.Approvals), slices.Clone(r.Questions)
	s.showPendingOperations(r.Approvals)
	return r, thinking
}

func (s *Service) workerSnapshotsLocked() []Worker {
	return s.snapshotWorkersLocked(false)
}

func (s *Service) snapshotWorkersLocked(tui bool) []Worker {
	readReport := sync.OnceValue(func() quotaReport { return readQuotaReport(s.providerQuotaPath) })
	workers := make([]Worker, 0, len(s.workers))
	for _, run := range s.workers {
		if run.worker.Closed && run.hasStopped() {
			continue
		}

		if run.openCodeAccess.CredentialID != "" {
			run.refreshAccountQuota(readReport())
		}
		s.applyCopilotQuota(run)
		worker := run.worker.snapshot()
		worker.WorktreeHold = s.workerHoldLocked(worker, run)
		worker.RunCostGroup = s.runCostWorkerLocked(worker).costGroup()
		if run.mcpStatusSource != nil {
			worker.MCPServerStatuses = run.mcpStatusSource.MCPServerStatuses()
		}
		if run.active != nil {
			worker.Stalled = s.stallLocked(run, run.active)
			worker.ProgressCheck, _ = s.progressCheckLocked(run, run.active)
			worker.ModelSilence = s.modelSilenceLocked(run, run.active)
			worker.ModelCall = modelCallStatus(run, run.active)
			worker.SendNowUnavailable = run.active.steering.Unavailable()
			worker.InterruptUnavailable = s.stopEndsSession(run)
		}
		worker.HeavySlot = s.heavySlotStatusLocked(run)
		if latest := s.requests[worker.LatestRequestID]; latest != nil {
			worker.LatestRequestCost = costView(latest.request.Cost)
			if run.active == nil && len(run.queue) == 0 {
				worker.NextPaidStep = nextPaidStep(worker, latest.request)
			}
		}
		worker.InCorrectionLoop = !worker.Closed && s.inCorrectionLoopLocked(run)
		if worker.Closed {
			worker.Status = "closing"
			worker.LatestActivity = "Closing worker"
		}
		if tui {
			worker.ListActivity = s.tuiWorkerActivityLocked(run, worker.LatestActivity)
		}
		workers = append(workers, worker)
	}

	return workers
}

func (w Worker) snapshot() Worker {
	w.RunBudget = clonePtr(w.RunBudget)
	// The start of a reviewer must succeed before anything reports the read
	// paths it inherits.
	if w.ReviewOf != "" && w.StartupPending {
		w.ReadPaths = nil
	}
	w.WorkerIdentity = w.displayIdentity()
	w.Runtime = w.Runtime.orDefault()
	w.RequestIDs = slices.Clone(w.RequestIDs)
	w.Usage = w.Usage.snapshot()
	w.DiffBase = w.DiffBase.clone()
	w.StartAccess = w.StartAccess.Clone()
	w.RequiredCases = slices.Clone(w.RequiredCases)
	w.AccountQuota = w.accountQuotaSnapshot(time.Now())
	w.CreditCap = w.creditCapStatus()
	w.MaxCredits = clonePtr(w.MaxCredits)
	w.MaxSteps = clonePtr(w.MaxSteps)
	if w.Runtime == RuntimeOpenCode && w.BillingMode == "" {
		w.BillingMode = worker.BillingUnknown
	}
	return w
}

func (r Request) snapshot() Request {
	r.RequestWorktreeOutcome = r.displayWorktreeOutcome()
	r.Reviewer = r.Reviewer.snapshot()
	r.IgnoredProfileFields = slices.Clone(r.IgnoredProfileFields)
	r.MCPTitleCoverage = slices.Clone(r.MCPTitleCoverage)
	r.ToolGroups, _, _ = r.outcomes()
	r.Review = r.Review.snapshot()
	r.LoopEnd = r.LoopEnd.snapshot()
	r.Check = r.Check.snapshot()
	r.ReviewHistory = snapshotReviews(r.ReviewHistory)
	r.Cost = r.Cost.clone()
	r.CostTotal = r.CostTotal.clone()
	r.StepLimit = clonePtr(r.StepLimit)
	return r
}

func (s *Service) Status(requestID string) (RequestStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.inspectedStatusLocked(requestID)
}

func (s *Service) inspectedStatusLocked(requestID string) (RequestStatus, error) {
	status, err := s.statusLocked(requestID)
	if err == nil {
		status.CredentialSources = credentialSources(status.RequestWorkerStatus)
	}
	return status, err
}

func (s *Service) statusLocked(requestID string) (RequestStatus, error) {
	run, exists := s.requests[requestID]
	if !exists {
		return RequestStatus{}, ErrRequestNotFound
	}

	worker, err := s.workerLocked(run.request.WorkerID)
	if err != nil {
		// A start whose backend failed keeps its request queryable even
		// though its worker never became addressable.
		dropped, found := s.failedStarts[run.request.WorkerID]
		if !found {
			return RequestStatus{}, err
		}
		return RequestStatus{
			Request:             s.resultLocked(run.request),
			RequestWorkerStatus: dropped.failedStartStatus(),
		}, nil
	}

	if worker.openCodeAccess.CredentialID != "" {
		worker.refreshAccountQuota(readQuotaReport(s.providerQuotaPath))
	}
	return RequestStatus{
		Request:             s.resultLocked(run.request),
		RequestWorkerStatus: s.requestWorkerStatusLocked(worker, run),
	}, nil
}

func (w Worker) failedStartStatus() RequestWorkerStatus {
	if w.WorktreeRemoved {
		w.Worktree = nil
	}

	return w.snapshot().startStatus()
}

func (s *Service) requestWorkerStatusLocked(worker *workerRun, run *requestRun) RequestWorkerStatus {
	s.applyCopilotQuota(worker)
	snapshot := worker.worker.snapshot()
	status := snapshot.startStatus()
	status.Provider = snapshot.Provider
	status.EffectiveModel = snapshot.EffectiveModel
	status.BillingMode = snapshot.BillingMode
	status.AccountQuota = snapshot.AccountQuota
	status.CreditCap = snapshot.CreditCap
	if worker.mcpStatusSource != nil {
		status.MCPServerStatuses = worker.mcpStatusSource.MCPServerStatuses()
	}
	status.WorkerClosed = snapshot.Closed
	status.Usage = snapshot.Usage
	status.CanRetry = worker.retryable(run.request)
	status.RetryNote = run.request.retryNote()
	status.ModelSilence = s.modelSilenceLocked(worker, run)
	status.ModelCall = modelCallStatus(worker, run)
	status.Stalled = s.stallLocked(worker, run)
	status.ProgressCheck, _ = s.progressCheckLocked(worker, run)
	status.HeavySlot = s.heavySlotStatusLocked(worker)
	return status
}

func (s *Service) Wait(ctx context.Context, requestID string) (Request, error) {
	run, err := s.awaitRequest(ctx, requestID)
	if err != nil {
		return Request{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resultLocked(run.request), nil
}

// WaitStatus waits for the request to finish and returns its status.
func (s *Service) WaitStatus(ctx context.Context, requestID string) (RequestStatus, error) {
	if _, err := s.awaitRequest(ctx, requestID); err != nil {
		return RequestStatus{}, err
	}
	return s.Status(requestID)
}

func (s *Service) awaitRequest(ctx context.Context, requestID string) (*requestRun, error) {
	s.mu.Lock()
	run, exists := s.requests[requestID]
	s.mu.Unlock()
	if !exists {
		return nil, ErrRequestNotFound
	}

	select {
	case <-run.done:
		return run, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.context.Done():
		return nil, s.context.Err()
	}
}

func (s *Service) WaitForShutdown() {
	// The service context is canceled. No new operations can register after this lock barrier.
	s.mu.Lock()
	s.mu.Unlock()
	s.active.Wait()
	// Worker shutdown can retire an attempt after the periodic collector stops.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.context), cleanupTimeout)
	defer cancel()
	s.collectRuntimeDirectories(ctx, make(map[string]string))
}

func (s *Service) run(run *workerRun, w Worker, sourceUse *os.File, session worker.Session) {
	if sourceUse != nil {
		defer sourceUse.Close()
	}

	checkout := w.Repository
	if w.Worktree != nil {
		checkout = w.Worktree.Path
	}

	defer func() {
		s.mu.Lock()
		closed := run.worker.Closed
		s.mu.Unlock()

		if closed {
			// A closed worker never resumes, so its stored sessions go now.
			s.deleteClosedWorkerSessions(run, session)
			s.removeDiffSnapshot(w)
		}
		if session != nil {
			if closed {
				if err := session.StopBackgroundTerminals(); err != nil {
					log.Printf("stop background terminals for worker %s: %v", w.ID, err)
				}
			}
			session.Close()
		}
	}()

	for s.context.Err() == nil {
		request, retired := s.nextRequest(run)
		if retired {
			return
		}

		if request == nil {
			session = worker.WaitForSessionWork(s.context, session, run.wake)
			continue
		}

		afterRequestTaken(run, request)
		s.noteSendNowSupport(request, w, session)
		if w.Worktree != nil && s.refuseHeldWorktree(run, request) {
			continue
		}
		if request.isCanceled() {
			// No turn runs, so the runtime has nothing left to stop.
			s.saveCanceledWIP(run, request)
			s.complete(run, request, "", nil)
			continue
		}

		if w.Worktree != nil {
			ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
			stop := context.AfterFunc(request.cancelContext, cancel)
			err := verifyWorktree(ctx, w.Worktree, w.ID)
			stop()
			cancel()

			if err != nil {
				if request.isCanceled() {
					err = nil
				} else {
					err = fmt.Errorf("verify worker checkout: %w", err)
					if session != nil {
						session.Close()
						session = nil
						if held := s.settleWorktree(s.context, run, request); held != nil {
							s.blockWIP(request, heldWorktreeReason)
							err = errors.Join(err, held)
						}
					}
				}

				s.saveCanceledWIP(run, request)
				s.complete(run, request, "", err)
				continue
			}
		}

		session = worker.PrepareSessionForRequest(session, s.takeSessionReopen(run))
		if session == nil && w.Worktree != nil && s.refuseHeldWorktree(run, request) {
			continue
		}
		session = s.runWorkerRequest(run, request, w.Runtime, session, checkout)
	}
}

// afterRequestTaken lets a test act between the moment a request becomes the
// worker's active one and the moment its turn starts, as a cancel can.
var afterRequestTaken = func(*workerRun, *requestRun) {}

func (s *Service) nextRequest(run *workerRun) (*requestRun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for run.active == nil && len(run.queue) != 0 && s.context.Err() == nil {
		request := run.queue[0]
		if err := s.startRequest(run, run.worker, request); err != nil {
			s.completeLocked(run, request, "", fmt.Errorf("record request start: %w", err), finishEvidence{})
		}
	}

	return run.active, (run.worker.WorktreeRemoved || run.worker.Closed) && run.active == nil
}

func (s *Service) complete(run *workerRun, request *requestRun, reply string, runError error) {
	revision := s.captureFinish(run, request, runError)
	if revision.interrupted {
		s.leaveInterrupted(run, request)
		return
	}
	s.mu.Lock()
	checked := request.request.Check != nil && request.isCanceled() && request.wipBlocked == ""
	s.mu.Unlock()
	if checked {
		// A cancel during the check ended its commands, so the worktree is
		// quiet and the request's WIP commit, which the cancel asked for, is
		// made now, before the finished revision is read, as a cancel
		// without a check does.
		s.saveCanceledWIP(run, request)
		revision.revision = s.finishedRevision(run)
	}
	s.completeWithEvidence(run, request, reply, runError, revision, nil)
}

// completeWithEvidence captures the worktree outcome outside the service lock.
// For a session being kept, a cancel can still win the race to finish. In that
// case finishTurn stops the background work and saves WIP before it tries again.
func (s *Service) completeWithEvidence(run *workerRun, request *requestRun, reply string, runError error, evidence finishEvidence, keepSession worker.Session) bool {
	s.mu.Lock()
	if keepSession != nil && request.isCanceled() {
		s.mu.Unlock()
		return false
	}
	w, r, blocked := run.worker, request.request, request.wipBlocked != ""
	s.mu.Unlock()

	ctx := s.context
	if keepSession != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(request.cancelContext, cancel)()
	}
	evidence.worktreeOutcome = captureRequestWorktreeOutcome(ctx, w, r, evidence.revision, blocked)

	s.mu.Lock()
	defer s.mu.Unlock()
	if keepSession != nil && (request.isCanceled() || !keepSession.Reusable()) {
		return false
	}
	s.completeLocked(run, request, reply, runError, evidence)
	return true
}

// leaveInterrupted keeps a request whose check a service stop cut short in
// progress, with the check still running, as the stop of its runtime does.
// Recovery marks both interrupted after the restart.
func (s *Service) leaveInterrupted(run *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if request.progressTimer != nil {
		request.progressTimer.Stop()
	}
	stopSilenceWatchLocked(run, request)
	s.persistProgress(request)
}

func (s *Service) completeLocked(run *workerRun, request *requestRun, reply string, runError error, evidence finishEvidence) {
	if request.request.finished() {
		return
	}
	if request.progressTimer != nil {
		request.progressTimer.Stop()
	}
	stopSilenceWatchLocked(run, request)

	s.expireQuestionsLocked(request)
	status := completed
	switch {
	case runError != nil:
		status = failed
	case request.isCanceled():
		status = canceled
	}
	end := run.ending(request, status, nil)
	end.request.FinishedRevision, end.request.Reply = evidence.revision, reply
	end.request.RequestWorktreeOutcome = evidence.worktreeOutcome
	if dirty := evidence.worktreeOutcome.Uncommitted; dirty != nil && !*dirty {
		end.request.CleanTree = evidence.revision.Tree
	}
	if runError != nil {
		end.request.Error = runError.Error()
		end.request.UncertainWrite = errors.Is(runError, worker.ErrUncertainWrite)
		var refused *worker.ModelRefusedError
		end.request.ModelRefused = errors.As(runError, &refused)
	} else if status == canceled && request.wip && !request.wipDone {
		end.request.WIPMessage = "no WIP commit was made: the request ended before its runtime stopped; " +
			"any changes stay uncommitted in the worktree"
	}
	s.refreshCopilotQuota(run)
	if s.context.Err() != nil {
		end.worker.Status, end.worker.LatestActivity = ready, finishedRequestActivity(status)
	}
	if end.worker.ReviewOf != "" {
		end.request.recordReviewerOutcome(end.worker, request.cancelContext, request.malformedVerdict)
		end.request.Reply = s.reviewReplyLocked(end.request)
	}
	var reviewers []*workerRun
	root := s.activeCorrectionLocked(end.request)
	// A check that did not pass keeps the review from starting; inside a
	// correction loop the writer gets the failure instead.
	checkBlocked := status == completed && end.request.Check.blocksReview()
	reviewing := status == completed && !checkBlocked && shouldReviewChanges(end.request.Reviewer, root, evidence.snapshot)
	if reviewing {
		reviewers = s.preparePanelLocked(end.worker, &end.request, end.request.Reviewer, evidence.snapshot)
	}
	s.finishRequestLocked(run, request, end, func() {
		if checkBlocked && request.request.Status == completed && root != nil {
			s.failedCheckLocked(run, request, root)
		} else if root != nil && !reviewing && run.worker.ReviewOf == "" {
			reason := request.request.Status
			if reason == completed {
				reason = "unchanged code"
			}
			s.stopCorrectionLocked(root, reason)
		}
		if reviewing {
			if request.request.Status == completed {
				_ = s.launchPanelLocked(run.worker, request, reviewers, evidence.snapshot)
			} else {
				cancelUnlaunchedReviewers(reviewers, request.request.Status)
				s.stopCorrectionLocked(root, failed)
			}
		}
		if run.worker.ReviewOf != "" {
			s.finishReviewLocked(request, evidence.reviewCheckout)
		}
	})
	s.announceFinishedLocked(run.worker, request.request)
}

func shouldReviewChanges(options ReviewerOptions, root *requestRun, snapshot *reviewSnapshot) bool {
	if snapshot == nil {
		return false
	}
	if options.CorrectionRounds == 0 {
		return true
	}
	if root == nil {
		return false
	}
	return snapshot.Incomplete != "" || snapshot.codeDigest != root.reviewedCode
}

func finishedRequestActivity(status string) string {
	switch status {
	case completed:
		return "Reply received"
	case failed:
		return "Request failed"
	case canceled:
		return "Request canceled"
	case interrupted:
		return "Request interrupted"
	default:
		return ""
	}
}
