package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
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
	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/githubpr"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// newBackends builds a service's backends before it restores its history.
// Tests replace it to keep restore-time work away from installed runtimes.
var newBackends = defaultBackends

func defaultBackends(s *Service) *worker.Registry {
	backends := worker.NewRegistry()
	backends.Register(worker.Codex, &codex.Backend{Binary: s.binary, ObservePlanLimits: s.recordPlanLimits})
	backends.Register(worker.OpenCode, opencode.Backend{})
	backends.Register(worker.ClaudeCode, claudecode.Backend{ObservePlanLimits: s.recordClaudePlanLimits})
	// The Copilot switch (copilot.Enabled): removed by copilot-runtime 09.
	if copilot.Enabled() {
		backends.Register(worker.Runtime(RuntimeCopilot), s.copilotBackend())
	}
	return backends
}

type StartInput struct {
	Profile      string            `json:"profile,omitempty" jsonschema:"User-local worker profile name to supply defaults"`
	Name         string            `json:"name,omitempty" jsonschema:"Display name for the worker (default: repository directory name)"`
	Kind         string            `json:"kind,omitempty" jsonschema:"Descriptive worker kind such as implementer, researcher, or reviewer"`
	RunLabel     string            `json:"run_label,omitempty" jsonschema:"Optional label shared by workers on the same run"`
	Repository   string            `json:"repository" jsonschema:"Path to the Git repository"`
	Task         string            `json:"task" jsonschema:"Task for the worker"`
	Runtime      Runtime           `json:"runtime,omitempty" jsonschema:"Worker runtime: codex (default), opencode or claude-code"`
	Model        string            `json:"model,omitempty" jsonschema:"Prefer a Codex model family such as astra for its newest catalog version. Use a full ID to pin a version, or provider/model for OpenCode. Omit for the runtime default"`
	Effort       *string           `json:"effort,omitempty" jsonschema:"Reasoning effort: low, medium, high, xhigh, max, or ultra (defaults to the Codex configuration)"`
	Role         string            `json:"role,omitempty" jsonschema:"Worker role: read-only (default) or writing (dedicated Git worktree)"`
	AskApprovals bool              `json:"ask_approvals,omitempty" jsonschema:"Let a writing worker ask for approvals (default: false)"`
	NoQuestions  *bool             `json:"no_questions,omitempty" jsonschema:"Tell the worker to proceed on its own and state assumptions in its reply. Automatically handle supported structured questions."`
	Base         string            `json:"base,omitempty" jsonschema:"Git ref (branch, tag or SHA) a writing worker's worktree starts from instead of the checkout's HEAD; fetch first, the service does not"`
	DiffBase     string            `json:"diff_base,omitempty" jsonschema:"Git ref (branch, tag or SHA) a read-only worker reviews the checkout against: the service captures the diff to the checkout's HEAD, the uncommitted changes and the commit log as files the worker can read. Not for writing workers, which use base"`
	Commit       worker.CommitMode `json:"commit,omitempty" jsonschema:"Writing workers only: auto (default) lets the worker commit its work on its branch; never makes the Git broker refuse git commit, the worker leaves its changes in the worktree and you commit them. Put a ticket key a commit message needs into the task"`
	GitHubRead   []string          `json:"github_read,omitzero" jsonschema:"GitHub repositories (OWNER/REPO) the worker may read through the service. An explicit list replaces a profile setting. An empty list disables the tool."`
	ReadPaths    []string          `json:"read_paths,omitzero" jsonschema:"Absolute directories outside the repository the worker may read but never write, for example specs and tickets in another repository. Each must exist and resolves to a directory without symbolic links at start. Refused: the home directory, its parents and /, dot directories directly under the home directory and everything in them, ~/Library/Keychains, /System/Volumes, the service state, the workers' runtime directories and directories that contain the repository. External links must resolve outside home or into another named read path of this worker, and must pass the same location rules. Dangling links and links to refused targets fail the check at start and each time the runtime opens. Overrides a profile's read paths; an empty list starts without them. Codex workers gain nothing: their sandbox already reads every file"`
	// CheckCommands are the worker's check (check.go).
	CheckCommands []string `json:"check_commands,omitzero" jsonschema:"Writing workers only: shell commands the service runs itself, in order, in the worker's worktree in the host sandbox (no network, writes only the worktree and private directories) after each request of the worker completes and before any review starts, for example mvn -q test-compile. A command that exits non-zero or runs longer than the time limit (10 minutes, BETTER_ORCHESTRATOR_CHECK_TIMEOUT) fails the check: with correction_rounds left the failure goes back to the same writer as a correction and the review starts only after a passing check, otherwise the request ends with the failed check and review_outcome says the review did not run. At most 8 commands. Overrides a profile's check commands; an empty list starts without them. The result is the request's check"`
	// EnvFile and AllowLocalhost give a writer's service-run commands a test
	// database (env_file.go).
	EnvFile        *string `json:"env_file,omitempty" jsonschema:"Writing workers only: absolute path of an env file (KEY=VALUE per line, # comments, no export, quotes or expansion, at most 64 KiB) whose variables the service sets for the commands it runs itself: the check and, for Claude Code and OpenCode, the host sandbox runs; it reads the file at each command and records only the path. Values of 8 or more characters are masked in their output. Refused: the home directory, anything below a dot entry of it, the secret stores, the service state, the worktrees, files not owned by you or writable by group or other, and keys such as PATH, DYLD_*, GIT_*, *_OPTIONS, *_OPTS, MAVEN_ARGS and those the host sandbox sets. Commands in a runtime's own sandbox and Codex's own commands get none; Codex workers can read the file. Overrides a profile's env file; an empty string starts without it"`
	AllowLocalhost []int   `json:"allow_localhost,omitzero" jsonschema:"Writing workers only: TCP ports on localhost (1 to 65535) the commands the service runs itself may connect to, for example 5432 for a test database: the check and, for Claude Code and OpenCode, the host sandbox runs. The network stays closed otherwise; Seatbelt's localhost also covers the Mac's own interface addresses on these ports. Overrides a profile's ports; an empty list starts without them"`
	// SimulatorTests lets a Codex writer run the repository's listed
	// simulator tests through the service (simulator_tests.go).
	SimulatorTests *bool  `json:"simulator_tests,omitempty" jsonschema:"Codex writing workers only: offer the worker a tool through which the service runs the simulator tests that .better-orchestrator/simulator-tests in the worktree's base commit lists (xcodebuild test, test-without-building or build-for-testing with a simulator destination), in the host sandbox for simulator tests: no network, writes only the worktree and private directories, after a heavy-command slot is free. The list needs no confirmation in the TUI; a worker's edit of it changes nothing. Processes the simulator starts run outside every sandbox. Overrides a profile's setting; false starts without it"`
	SubmissionID   string `json:"submission_id,omitempty" jsonschema:"Caller-chosen unique ID to reuse when retrying this submission"`
	// StallAfterSeconds is the worker's stall limit (stall.go).
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty" jsonschema:"Seconds the runtime may stay silent, with no command running and nothing waiting for the user, before the request is shown as stalled; 0 turns stalls off. Default: the service limit, 10 minutes or BETTER_ORCHESTRATOR_STALL_LIMIT"`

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
	WorkerID     string  `json:"worker_id,omitempty" jsonschema:"ID of a single worker receiving the request. Excludes run_label."`
	RunLabel     string  `json:"run_label,omitempty" jsonschema:"Send to each worker of your conversation with this run label. Excludes worker_id."`
	Profile      string  `json:"profile,omitempty" jsonschema:"Apply a user-local profile's review and Codex model defaults to this request"`
	Task         string  `json:"task" jsonschema:"Task or follow-up for the worker"`
	Model        *string `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version. Other runtimes accept only the worker's own model"`
	Effort       *string `json:"effort,omitempty" jsonschema:"Reasoning effort supported by the selected model; other runtimes accept only the worker's own effort"`
	SubmissionID string  `json:"submission_id,omitempty" jsonschema:"Caller-chosen unique ID to reuse when retrying this submission"`
	// Delivery is when the message reaches a working worker (delivery_mode.go).
	Delivery DeliveryMode `json:"delivery,omitempty" jsonschema:"When the message reaches a worker that is working: queue (default) waits for the running request to end; interrupt stops the running request without a WIP commit, starts this message at once ahead of queued ones, and keeps the worker and its session; now sends the message into the running turn, which goes on, records it as a step of the running request (the receipt names that request and sets sent_into_running_request) and includes it in that request's review. An idle worker takes interrupt and now as a normal submit. Both are refused for a worker of another conversation; interrupt for a runtime that cannot keep its session after a stopped turn, now for a runtime that cannot take a message mid-turn and while the running request has no turn that takes messages"`

	ConversationLabel string      `json:"conversation_label,omitempty" jsonschema:"Label of your conversation in the TUI, for all its workers, old and new, until you set it again. Name the topic of the work, not the directory. Without it the label stays as it is"`
	WorkerOwner       WorkerOwner `json:"-"`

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
	WorkerID  string  `json:"worker_id"`
	RequestID string  `json:"request_id"`
	Runtime   Runtime `json:"runtime"`
	receiptModel

	IgnoredProfileFields []string `json:"ignored_profile_fields,omitempty"`
	// InterruptedRequestID names the running request this message stopped
	// when it was sent with delivery interrupt.
	InterruptedRequestID string `json:"interrupted_request_id,omitempty"`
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
	ToolGroups []ToolGroup     `json:"tool_groups,omitempty"`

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

	submission *submission
	delivered  bool
	thinking   []ThinkingBlock // persisted separately and exposed in the TUI snapshot
	// The first time the service verified this request and its worker were finished.
	finishedSince time.Time
}

type RequestStatus struct {
	Request
	RequestWorkerStatus
	AwaitingAnswer bool `json:"awaiting_answer,omitempty"`
	// AlsoStalled lists the other requests of a wait on several that are
	// stalled when the wait returns (stall.go).
	AlsoStalled []StalledRequest `json:"also_stalled,omitempty"`
	// AckID confirms, passed as the ack of a later wait, the questions and
	// stalls a confirming client's single wait returned
	// (delivery_bundle.go).
	AckID string `json:"ack_id,omitempty"`
}

type RequestWorkerStatus struct {
	Profile        string             `json:"profile,omitempty"`
	Role           string             `json:"role"`
	AskApprovals   bool               `json:"ask_approvals"`
	NoQuestions    bool               `json:"no_questions,omitempty"`
	Commit         worker.CommitMode  `json:"commit,omitempty"`
	Runtime        Runtime            `json:"runtime"`
	Provider       string             `json:"provider,omitempty"`
	EffectiveModel string             `json:"effective_model,omitempty"`
	BillingMode    worker.BillingMode `json:"billing_mode,omitempty"`
	AccountQuota   *AccountQuota      `json:"account_quota,omitempty"`
	// ModelSilence is set while the runtime has sent nothing for longer than
	// the silence threshold, with no command running (docs/connection-loss.md).
	ModelSilence *ModelSilence `json:"model_silence,omitempty"`
	// Stalled is set while the request's runtime has been silent longer than
	// its stall limit (stall.go). The request stays working.
	Stalled *Stall `json:"stalled,omitempty"`
	// StallAfterSeconds is the worker's own stall limit; without it the
	// service's applies.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
	// HeavySlot is set while a heavy command of the worker waits for a slot
	// of the machine-wide limit or runs with one (heavy_slots.go).
	HeavySlot *HeavySlotStatus `json:"heavy_slot,omitempty"`
	WorkerIdentity
	codex.ModelSettings
	Worktree        *Worktree    `json:"worktree,omitempty"`
	WorktreeRemoved bool         `json:"worktree_removed,omitempty"`
	DiffBase        *DiffBase    `json:"diff_base,omitempty"`
	GitHubRead      []string     `json:"github_read,omitempty"`
	ReadPaths       []string     `json:"read_paths,omitempty"`
	CheckCommands   []string     `json:"check_commands,omitempty"`
	EnvFile         string       `json:"env_file,omitempty"`
	AllowLocalhost  []int        `json:"allow_localhost,omitempty"`
	SimulatorTests  bool         `json:"simulator_tests,omitempty"`
	WorkerClosed    bool         `json:"worker_closed,omitempty"`
	Usage           *WorkerUsage `json:"usage,omitempty"`
	// CanRetry reports that the request failed and can run again: the worker
	// accepts a follow-up with the same task, in its worktree.
	CanRetry bool `json:"can_retry,omitempty"`
}

type Worker struct {
	WorkerIdentity
	Profile        string             `json:"profile,omitempty"`
	Runtime        Runtime            `json:"runtime"`
	Provider       string             `json:"provider,omitempty"`
	EffectiveModel string             `json:"effective_model,omitempty"`
	BillingMode    worker.BillingMode `json:"billing_mode,omitempty"`
	AccountQuota   *AccountQuota      `json:"account_quota,omitempty"`
	codex.ModelSettings
	ID           string `json:"id"`
	Repository   string `json:"repository"`
	Role         string `json:"role"`
	AskApprovals bool   `json:"ask_approvals"`
	NoQuestions  bool   `json:"no_questions,omitempty"`
	// Commit is a writing worker's commit option, auto or never; a worker
	// recorded before the option existed has none and commits as auto.
	Commit worker.CommitMode `json:"commit,omitempty"`
	// CommitConvention is the profile's commit message convention the worker
	// started with; only a worker that commits carries it.
	CommitConvention string `json:"commit_convention,omitempty"`
	Status           string `json:"status"`
	LatestActivity   string `json:"latest_activity"`
	// PendingQuestion is set only on the copies returned by ListWorkers.
	PendingQuestion string `json:"pending_question,omitempty"`
	// Stalled is set only on the copies returned by List, ListWorkers and
	// Snapshot, while the worker's active request is stalled.
	Stalled *Stall `json:"stalled,omitempty"`
	// ModelSilence is set only on the copies returned by List, ListWorkers and
	// Snapshot, while the worker's active request has been silent longer than
	// the silence threshold, below its stall limit as well.
	ModelSilence *ModelSilence `json:"model_silence,omitempty"`
	// StallAfterSeconds is the worker's own stall limit (stall_after_seconds);
	// without it the service's applies, and 0 turns stalls off.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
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
	LatestRequestID   string      `json:"latest_request_id"`
	RequestIDs        []string    `json:"request_ids,omitempty"`
	Worktree          *Worktree   `json:"worktree,omitempty"`
	WorktreeRemoved   bool        `json:"worktree_removed,omitempty"`
	// DiffBase records the commits and snapshot directory of a read-only
	// worker started with diff_base.
	DiffBase   *DiffBase `json:"diff_base,omitempty"`
	GitHubRead []string  `json:"github_read,omitempty"`
	// ReadPaths are the resolved directories outside the repository the
	// worker may read (read_paths).
	ReadPaths []string `json:"read_paths,omitempty"`
	// CheckCommands are the commands the service runs after each request of
	// the worker completes (check_commands).
	CheckCommands []string `json:"check_commands,omitempty"`
	// EnvFile is a writer's resolved env file and AllowLocalhost its
	// localhost ports, for the commands the service runs itself; the record
	// holds the path, never the values.
	EnvFile        string `json:"env_file,omitempty"`
	AllowLocalhost []int  `json:"allow_localhost,omitempty"`
	// SimulatorTests marks a Codex writer that runs the repository's listed
	// simulator tests through the service.
	SimulatorTests bool `json:"simulator_tests,omitempty"`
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

	PendingModelSettings *codex.ModelSettings `json:"pending_model_settings,omitempty"`
	Usage                *WorkerUsage         `json:"usage,omitempty"`

	WorkerOwner
}

type WorkerList struct {
	Workers []Worker `json:"workers"`
	Omitted int      `json:"omitted,omitempty"`
}

type Snapshot struct {
	AutoClosed []string `json:"auto_closed,omitempty"`
	// HistoryProblems is what the service could not restore at its start.
	HistoryProblems  []HistoryProblem   `json:"history_problems,omitempty"`
	Workers          []Worker           `json:"workers"`
	Requests         map[string]Request `json:"requests"`
	PlanLimits       *PlanLimits        `json:"plan_limits,omitempty"`
	ClaudePlanLimits *ClaudePlanLimits  `json:"claude_plan_limits,omitempty"`
	// RunCosts sums the cost of each run label's requests, a request with
	// its reviews and correction rounds counted once (cost_sum.go). A
	// service of an older build sends none.
	RunCosts map[string]CostSum `json:"run_costs,omitempty"`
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
	request       Request
	modelChange   codex.ModelSettings
	done          chan struct{}
	cancelContext context.Context
	cancel        context.CancelFunc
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
	progressTimer  *time.Timer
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

	// Retain the original capture until the panel can hand it to its verifier.
	verificationSnapshot *reviewSnapshot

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
	// confirmed: by an ack, or by a return to a client that does not
	// confirm (stall.go).
	watching       bool
	quietEpisode   int
	stalled        bool
	stalledAt      time.Time
	stallConfirmed map[string]int
	// restart is set once a restart of this request has begun (restart_request.go).
	restart *requestRestart
	// stalledAtCancel is set when the request was stalled as it was
	// canceled: its session may carry the fault, so it ends (finishTurn).
	stalledAtCancel bool
	// heavyWaiting counts the request's commands that wait for a
	// heavy-command slot; the stall clock does not run meanwhile.
	// heavyHolds are the places that end with an event of the request or
	// its turn; heavyClosed is set once the turn ended (heavy_slots.go).
	heavyWaiting int
	heavyHolds   map[string]*heavyHold
	heavyClosed  bool
}

type Service struct {
	context      context.Context
	binary       string
	stateDir     string
	backends     *worker.Registry
	mu           sync.Mutex
	workers      []*workerRun
	failedStarts map[string]Worker
	requests     map[string]*requestRun
	submissions  map[string]*requestRun
	// sendingNow are the submission IDs of messages that are being handed
	// to a running turn (delivery now) outside the service lock.
	sendingNow map[string]bool
	// unknownNow holds unconfirmed Send now outcomes until a late
	// confirmation arrives or the service restarts.
	unknownNow       map[string]unknownSendNow
	startingFrom     map[string]int
	removing         map[string]bool
	active           sync.WaitGroup
	pendingApprovals map[string]pendingApproval
	pendingQuestions map[string]pendingQuestion
	approvalSequence uint64
	workerRevision   uint64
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
	cleanupKey        string
	autoClosed        []string

	// historyProblems is what the restore could not restore; setAside holds
	// the IDs of the workers it loaded closed for that, whose records
	// nothing changes (history_problems.go).
	historyProblems []HistoryProblem
	setAside        map[string]bool
	// historyCheck marks the read-only probe of CheckHistory: it records
	// nothing and acts on no checkout.
	historyCheck bool

	notifyAttention   func(WorkerAttention)
	notifyFinished    func(WorkerFinished)
	conversationViews map[string]int
	// attentionWatches are the connected TUIs, oldest first.
	attentionWatches []*attentionWatch
	// unclaimedAttention holds, by ID, the events a TUI was asked to notify
	// while their claim window is open.
	unclaimedAttention map[string]unclaimedAttention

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
	if err := s.restore(); err != nil {
		return nil, err
	}
	s.restoreBundles()
	s.removeStaleDiffSnapshots()
	s.removeCopilotScratch()
	s.retryLeftoverCleanup()
	s.startRuntimeRecordPruning()

	return s, nil
}

// CheckHistory reads stateDir the way a service start restores it and
// returns what the start would not restore. An error means the start would
// fail. It takes no lock, writes nothing and acts on no checkout, so it can
// run beside the service that owns stateDir.
func CheckHistory(stateDir string) ([]HistoryProblem, error) {
	s := newService(context.Background(), stateDir, "", "")
	s.historyCheck = true
	if err := s.restore(); err != nil {
		return nil, err
	}
	return s.historyProblems, nil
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
	return nil
}

func newService(ctx context.Context, stateDir, codexBinary, providerQuotaPath string) *Service {
	s := &Service{
		context: ctx, stateDir: stateDir, binary: codexBinary, providerQuotaPath: providerQuotaPath, cleanupKey: rand.Text(),
		failedStarts:     make(map[string]Worker),
		requests:         make(map[string]*requestRun),
		submissions:      make(map[string]*requestRun),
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

	submission := submission{ID: input.SubmissionID, Target: repositoryPath, Role: input.Role, Runtime: input.Runtime, Profile: input.Profile,
		AskApprovals: input.AskApprovals, Base: input.Base, DiffBase: input.DiffBase, Commit: input.Commit, ReadPaths: input.ReadPaths, GitHubRead: input.GitHubRead,
		Reviewer: input.Reviewer, NoReview: input.NoReview, NoQuestions: input.NoQuestions, StallAfterSeconds: input.StallAfterSeconds,
		CheckCommands: input.CheckCommands, EnvFile: input.EnvFile, AllowLocalhost: input.AllowLocalhost, SimulatorTests: input.SimulatorTests,
		WorkerIdentity: WorkerIdentity{Name: input.Name, Kind: input.Kind, RunLabel: input.RunLabel}}
	// An empty commit option and auto are the same start, so a retry that
	// only differs there replays instead of being rejected.
	if submission.Commit == worker.CommitAuto {
		submission.Commit = ""
	}
	submission.Model = input.Model
	if input.Effort != nil {
		submission.Effort = *input.Effort
	}

	// Starts without a profile keep the canonical defaults used in old
	// receipts. Profile starts replay the original arguments even if the
	// saved profile has since been edited or removed.
	var launch WorkerStartPreview
	if input.Profile == "" {
		launch, err = s.previewWorkerStart(input.Options(), false)
		if err != nil {
			return Receipt{}, err
		}

		submission.Role = launch.Role
		submission.Runtime = launch.Runtime
		if !launch.NoQuestions {
			submission.NoQuestions = nil
		}
		if !launch.SimulatorTests {
			submission.SimulatorTests = nil
		}
	}

	s.mu.Lock()
	receipt, found, err := s.replayLocked(submission, input.Task, Coordinator)
	s.mu.Unlock()
	if found {
		return receipt, err
	}

	if input.Profile != "" {
		launch, err = s.previewWorkerStart(input.Options(), true)
	} else {
		// The refs resolve only now: a retried submission replayed above
		// without depending on refs that may be gone.
		if input.Base != "" {
			err = resolvePreviewBase(&launch, input.Options())
		}
		if err == nil && input.DiffBase != "" {
			err = resolvePreviewDiffBase(&launch, input.Options())
		}
		if err == nil {
			launch.ReadPaths, err = s.resolveReadPaths(input.ReadPaths, input.Repository)
		}
		if err == nil {
			launch.EnvFile, err = s.resolveEnvFile(input.EnvFile)
		}
	}
	if err != nil {
		return Receipt{}, err
	}

	repository, err := filepath.EvalSymlinks(repositoryPath)
	if err != nil {
		return Receipt{}, fmt.Errorf("resolve repository: %w", err)
	}
	if _, err := os.Stat(filepath.Join(repository, ".git")); err != nil {
		return Receipt{}, fmt.Errorf("%s is not a Git checkout: %w", repository, err)
	}

	// Nothing is created before this: a runtime that is not signed in would
	// only fail after the worker and its worktree exist.
	if err := s.checkSignedIn(s.context, launch); err != nil {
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
		worker: Worker{
			ID: "worker_" + rand.Text(), Repository: repository, Role: launch.Role, Profile: launch.Profile,
			LatestActivity: "Starting " + launch.Runtime.Label(), ModelSettings: launch.ModelSettings, Runtime: launch.Runtime,
			Status: queued, StartupPending: true,
			AskApprovals: launch.AskApprovals, NoQuestions: launch.NoQuestions,
			Commit: launch.Commit, CommitConvention: launch.CommitConvention,
			WorkerIdentity: WorkerIdentity{Name: workerName(input.Name), Kind: launch.Kind, RunLabel: workerLabel(input.RunLabel)},
			DiffBase:       launch.DiffBase,
			ReadPaths:      launch.ReadPaths,
			GitHubRead:     slices.Clone(launch.GitHubRead),
			CheckCommands:  slices.Clone(launch.CheckCommands),
			EnvFile:        launch.EnvFile,
			AllowLocalhost: slices.Clone(launch.AllowLocalhost),
			SimulatorTests: launch.SimulatorTests,

			StallAfterSeconds: launch.StallAfterSeconds,
		},
		wake:        make(chan struct{}, 1),
		startupDone: make(chan struct{}),
		base:        launch.base,
		adopt:       input.adopt,
	}
	if input.restartOf != "" {
		run.worker.Profile = cmp.Or(run.worker.Profile, input.profileName)
		run.worker.CommitConvention = cmp.Or(run.worker.CommitConvention, input.commitConvention)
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
	request := s.newRequest(run.worker, input.Task, Coordinator, submission, launch.Reviewer)
	request.request.RestartOf = input.restartOf
	if err := s.recordStartLocked(run, request); err != nil {
		s.mu.Unlock()
		sourceUse.Close()
		return Receipt{}, err
	}

	receipt = request.request.Receipt.withReview(launch.Reviewer)
	go s.startWorker(run, run.worker, request, sourceUse, nil)
	s.mu.Unlock()
	return receipt, nil
}

func (s *Service) recordStartLocked(run *workerRun, request *requestRun) error {
	run.worker.LatestRequestID = request.request.RequestID
	run.worker.RequestIDs = []string{request.request.RequestID}
	if err := s.persist(run.worker, request.request); err != nil {
		request.cancel()
		return fmt.Errorf("record accepted start: %w", err)
	}

	run.active = request
	run.stopped = make(chan struct{})
	s.startingFrom[run.worker.Repository]++
	s.workers = append(s.workers, run)
	s.indexRequestLocked(request)
	s.active.Add(1)
	return nil
}

// removeWorkerLocked takes a worker out of the addressable worker list.
func (s *Service) removeWorkerLocked(run *workerRun) {
	if index := slices.Index(s.workers, run); index >= 0 {
		s.workers = slices.Delete(s.workers, index, index+1)
	}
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
	return s.submitScoped(s.context, input, sender, retry, prepare, nil)
}

func validateSubmit(input SubmitInput, sender Sender) (codex.ModelSettings, error) {
	if strings.TrimSpace(input.Task) == "" {
		return codex.ModelSettings{}, errors.New("task is required")
	}
	if input.SubmissionID != "" && sender != Coordinator {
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
		if err := reviewer.validate(run.worker.Role); err != nil {
			return Receipt{}, err
		}
		if sender != Coordinator && reviewer.requested() {
			return Receipt{}, errors.New("only the coordinating agent can request an independent review")
		}
		if modelChecked {
			break
		}
		runtime := run.worker.Runtime.orDefault()
		if runtime == RuntimeCodex {
			applied = change
			if profile.modelSettingsApplyTo(run.worker) {
				applied.Model = cmp.Or(change.Model, profile.Model)
				applied.Effort = cmp.Or(change.Effort, profile.Effort)
			}
		}
		if !needsCodexFamily(runtime, applied.Model) && !reviewer.needsModelLookup() {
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
		return Receipt{}, errWorkerClosed
	}
	if handed := run.restarting; handed != nil {
		return Receipt{}, fmt.Errorf("request %s of this worker is being restarted with another model; wait for the restart and send the follow-up to the new worker", handed.request.RequestID)
	}
	// Only Codex applies new model settings to a worker. The other runtimes
	// accept the worker's own values, which change nothing.
	if run.worker.Runtime.orDefault() != RuntimeCodex {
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

	plan, err := s.planDeliveryLocked(run, input, sender)
	if err != nil {
		return Receipt{}, err
	}
	if plan.into != nil {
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
	request.request.IgnoredProfileFields = profile.ignoredFollowUpFields(worker)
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
		request.request.CarriedSentNow = append(request.request.CarriedSentNow, stopped.request.SentNow...)
	}
	receipt := request.request.Receipt.withReview(request.request.Reviewer)
	isIdle := run.active == nil && len(run.queue) == 0
	if isIdle {
		worker.Status = working
		if worker.LatestRequestID != "" {
			worker.LatestActivity = "Starting request"
		}
		request.request.Status = working
		request.request.StartedAt = time.Now()
	}
	// A message ahead of queued ones is not the latest request: the last
	// queued one is, because it ends the worker's work. Rules that ask
	// whether a request is the latest (a correction loop, a restart, a
	// finished worker) must see the end of the queue.
	endsQueue := !plan.front || !slices.ContainsFunc(run.queue, func(queued *requestRun) bool { return !queued.front })
	if endsQueue {
		worker.LatestRequestID = receipt.RequestID
	}
	worker.RequestIDs = append(worker.RequestIDs, receipt.RequestID)
	if err := s.persist(worker, request.request); err != nil {
		request.cancel()
		if sourceUse != nil {
			sourceUse.Close()
		}
		return Receipt{}, fmt.Errorf("record accepted request: %w", err)
	}

	ownerChanged := run.worker.OwnerID != worker.OwnerID
	previous := s.requests[run.worker.LatestRequestID]
	run.worker = worker
	s.indexRequestLocked(request)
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
	if isIdle {
		run.active = request
		select {
		case run.wake <- struct{}{}:
		default:
		}
	} else if plan.front {
		// Behind the messages that were put ahead before it, so that two
		// interrupts run in the order they were sent.
		request.front = true
		ahead := slices.IndexFunc(run.queue, func(queued *requestRun) bool { return !queued.front })
		if ahead < 0 {
			ahead = len(run.queue)
		}
		run.queue = slices.Insert(run.queue, ahead, request)
	} else {
		run.queue = append(run.queue, request)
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

	data := Snapshot{
		AutoClosed:      slices.Clone(s.autoClosed),
		HistoryProblems: cloneHistoryProblems(s.historyProblems),
		Workers:         s.workerSnapshotsLocked(), Requests: make(map[string]Request),
		PlanLimits: s.planLimits, ClaudePlanLimits: s.claudePlanLimits,
		RunCosts: s.runCostsLocked(),
	}
	if label = workerLabel(label); label != "" {
		data.ClosedWorkers = s.closedWorkersForRunLocked(label)
	}
	for _, worker := range data.Workers {
		for _, id := range worker.RequestIDs {
			r := s.requests[id].request.snapshot()
			if len(r.thinking) != 0 {
				if data.Thinking == nil {
					data.Thinking = make(map[string][]ThinkingBlock)
				}
				data.Thinking[id] = slices.Clone(r.thinking)
				r.thinking = nil
			}
			if r.Correction != nil {
				r.Correction = s.correctionResultLocked(r)
			}
			r.Cost, r.CostTotal = costView(r.Cost), s.costTotalLocked(id)
			data.Requests[id] = r
		}
	}
	return data
}

func (s *Service) workerSnapshotsLocked() []Worker {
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
		worker := run.worker.startSnapshot()
		if run.active != nil {
			worker.Stalled = s.stallLocked(run, run.active)
			worker.ModelSilence = s.modelSilenceLocked(run, run.active)
			worker.SendNowUnavailable = run.active.steering.Unavailable()
			worker.InterruptUnavailable = s.stopEndsSession(run)
		}
		worker.HeavySlot = s.heavySlotStatusLocked(run)
		if latest := s.requests[worker.LatestRequestID]; latest != nil {
			worker.LatestRequestCost = costView(latest.request.Cost)
		}
		worker.InCorrectionLoop = !worker.Closed && s.inCorrectionLoopLocked(run)
		if worker.Closed {
			worker.Status = "closing"
			worker.LatestActivity = "Closing worker"
		}
		workers = append(workers, worker)
	}

	return workers
}

// startSnapshot is the snapshot of a worker that may still be starting. The
// start of a reviewer must succeed before anything reports the read paths it
// inherits.
func (w Worker) startSnapshot() Worker {
	snapshot := w.snapshot()
	if snapshot.ReviewOf != "" && snapshot.StartupPending {
		snapshot.ReadPaths = nil
	}

	return snapshot
}

func (w Worker) snapshot() Worker {
	w.WorkerIdentity = w.displayIdentity()
	w.Runtime = w.Runtime.orDefault()
	w.RequestIDs = slices.Clone(w.RequestIDs)
	w.Usage = w.Usage.snapshot()
	w.DiffBase = w.DiffBase.clone()
	w.GitHubRead = slices.Clone(w.GitHubRead)
	w.ReadPaths = slices.Clone(w.ReadPaths)
	w.CheckCommands = slices.Clone(w.CheckCommands)
	w.AllowLocalhost = slices.Clone(w.AllowLocalhost)
	w.AccountQuota = w.accountQuotaSnapshot(time.Now())
	if w.Runtime == RuntimeOpenCode && w.BillingMode == "" {
		w.BillingMode = worker.BillingUnknown
	}
	return w
}

func (r Request) snapshot() Request {
	r.Reviewer = r.Reviewer.snapshot()
	r.IgnoredProfileFields = slices.Clone(r.IgnoredProfileFields)
	r.ToolGroups, _, _ = r.outcomes()
	r.Review = r.Review.snapshot()
	r.LoopEnd = r.LoopEnd.snapshot()
	r.Check = r.Check.snapshot()
	r.ReviewHistory = snapshotReviews(r.ReviewHistory)
	r.Cost = r.Cost.clone()
	r.CostTotal = r.CostTotal.clone()
	return r
}

func (s *Service) Status(requestID string) (RequestStatus, error) {
	return s.status(requestID, false)
}

func (s *Service) DeliveryStatus(requestID string) (RequestStatus, error) {
	return s.status(requestID, true)
}

func (s *Service) status(requestID string, deliver bool) (RequestStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.statusLocked(requestID, deliver)
}

func (s *Service) statusLocked(requestID string, deliver bool) (RequestStatus, error) {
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
		if deliver {
			if err := s.recordDeliveryLocked(dropped, &run.request); err != nil {
				return RequestStatus{}, err
			}
		}

		return RequestStatus{
			Request:             s.resultLocked(run.request),
			RequestWorkerStatus: dropped.failedStartStatus(),
		}, nil
	}

	if deliver {
		if err := s.recordDeliveryLocked(worker.worker, &run.request); err != nil {
			return RequestStatus{}, err
		}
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

	return RequestWorkerStatus{
		WorkerIdentity:  w.displayIdentity(),
		Profile:         w.Profile,
		Role:            w.Role,
		Runtime:         w.Runtime.orDefault(),
		AskApprovals:    w.AskApprovals,
		NoQuestions:     w.NoQuestions,
		Commit:          w.Commit,
		ModelSettings:   w.ModelSettings,
		Worktree:        w.Worktree,
		WorktreeRemoved: w.WorktreeRemoved,
	}
}

func (s *Service) requestWorkerStatusLocked(worker *workerRun, run *requestRun) RequestWorkerStatus {
	s.applyCopilotQuota(worker)
	status := worker.worker.startSnapshot()

	return RequestWorkerStatus{
		WorkerIdentity:  status.WorkerIdentity,
		Profile:         status.Profile,
		Role:            status.Role,
		Runtime:         status.Runtime,
		AskApprovals:    status.AskApprovals,
		NoQuestions:     status.NoQuestions,
		Commit:          status.Commit,
		Provider:        status.Provider,
		EffectiveModel:  status.EffectiveModel,
		BillingMode:     status.BillingMode,
		AccountQuota:    status.AccountQuota,
		ModelSettings:   status.ModelSettings,
		Worktree:        status.Worktree,
		WorktreeRemoved: status.WorktreeRemoved,
		DiffBase:        status.DiffBase,
		ReadPaths:       status.ReadPaths,
		GitHubRead:      status.GitHubRead,
		CheckCommands:   status.CheckCommands,
		EnvFile:         status.EnvFile,
		AllowLocalhost:  status.AllowLocalhost,
		SimulatorTests:  status.SimulatorTests,
		WorkerClosed:    status.Closed,
		Usage:           status.Usage,
		CanRetry:        worker.retryable(run.request),
		ModelSilence:    s.modelSilenceLocked(worker, run),
		Stalled:         s.stallLocked(worker, run),
		HeavySlot:       s.heavySlotStatusLocked(worker),

		StallAfterSeconds: status.StallAfterSeconds,
	}
}

func (s *Service) Wait(ctx context.Context, requestID string) (Request, error) {
	return s.wait(ctx, requestID, false)
}

func (s *Service) WaitForDelivery(ctx context.Context, requestID string) (Request, error) {
	return s.wait(ctx, requestID, true)
}

func (s *Service) WaitStatus(ctx context.Context, requestID string, deliver bool) (RequestStatus, error) {
	if _, err := s.awaitRequest(ctx, requestID); err != nil {
		return RequestStatus{}, err
	}

	return s.status(requestID, deliver)
}

func (s *Service) wait(ctx context.Context, requestID string, deliver bool) (Request, error) {
	run, err := s.awaitRequest(ctx, requestID)
	if err != nil {
		return Request{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if deliver && !run.request.delivered {
		worker := s.failedStarts[run.request.WorkerID]
		if active, err := s.workerLocked(run.request.WorkerID); err == nil {
			worker = active.worker
		}
		if err := s.recordDeliveryLocked(worker, &run.request); err != nil {
			return Request{}, err
		}
	}

	return s.resultLocked(run.request), nil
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
}

func (s *Service) run(run *workerRun, worker Worker, sourceUse *os.File, session worker.Session) {
	if sourceUse != nil {
		defer sourceUse.Close()
	}

	checkout := worker.Repository
	if worker.Worktree != nil {
		checkout = worker.Worktree.Path
	}

	defer func() {
		s.mu.Lock()
		closed := run.worker.Closed
		s.mu.Unlock()

		if closed {
			// A closed worker never resumes, so its stored sessions go now.
			s.deleteClosedWorkerSessions(run, session)
			s.removeDiffSnapshot(worker)
		}
		if session != nil {
			if closed {
				if err := session.StopBackgroundTerminals(); err != nil {
					log.Printf("stop background terminals for worker %s: %v", worker.ID, err)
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

		// Copilot's backend uses the spent session to report why it
		// started a new process for the next request.
		_, copilotSession := session.(*copilot.Session)
		if request == nil {
			if session != nil && (!copilotSession || session.Reusable()) {
				if !session.WaitForWork(run.wake) {
					session.Close()
					if !copilotSession {
						session = nil
					}
				}
				continue
			}
			select {
			case <-run.wake:
				continue
			case <-s.context.Done():
				return
			}
		}

		afterRequestTaken(run, request)
		s.noteSendNowSupport(request, worker, session)
		if request.isCanceled() {
			// No turn runs, so the runtime has nothing left to stop.
			s.saveCanceledWIP(run, request)
			s.complete(run, request, "", nil)
			continue
		}

		if worker.Worktree != nil {
			ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
			stop := context.AfterFunc(request.cancelContext, cancel)
			err := verifyWorktree(ctx, worker.Worktree, worker.ID)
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
					}
				}

				s.saveCanceledWIP(run, request)
				s.complete(run, request, "", err)
				continue
			}
		}

		reopen := s.takeSessionReopen(run)
		if session != nil && (reopen || (!copilotSession && !session.Reusable())) {
			session.Close()
			session = nil
		}

		session = s.runWorkerRequest(run, request, worker.Runtime, session, checkout)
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
		run.queue[0] = nil
		run.queue = run.queue[1:]
		run.active = request
		run.worker.Status = working
		run.worker.LatestActivity = "Starting request"
		request.request.Status = working
		request.request.StartedAt = time.Now()
		if err := s.persist(run.worker, request.request); err != nil {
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
	checked := request.request.Check != nil && request.isCanceled()
	s.mu.Unlock()
	if checked {
		// A cancel during the check ended its commands, so the worktree is
		// quiet and the request's WIP commit, which the cancel asked for, is
		// made now, before the finished revision is read, as a cancel
		// without a check does.
		s.saveCanceledWIP(run, request)
		revision.revision = s.finishedRevision(run)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completeLocked(run, request, reply, runError, revision)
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
	s.persistProgress(run, request)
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
	run.active = nil
	run.worker.Status = ready
	request.request.FinishedRevision = evidence.revision
	request.request.FinishedAt = time.Now()
	request.request.finishThinking(request.request.FinishedAt)
	request.request.Reply = reply
	switch {
	case runError != nil:
		request.request.Status = failed
		request.request.Error = runError.Error()
	case request.isCanceled():
		request.request.Status = canceled
		request.recordServiceCancel()
		if request.wip && !request.wipDone {
			request.request.WIPMessage = "no WIP commit was made: the request ended before its runtime stopped; " +
				"any changes stay uncommitted in the worktree"
		}
		for i := range request.request.ToolGroups {
			group := &request.request.ToolGroups[i]
			if group.Status == toolRunning {
				group.Status = canceled
			}
		}
	default:
		request.request.Status = completed
	}

	run.worker.LatestActivity = finishedRequestActivity(request.request.Status)
	s.refreshCopilotQuota(run)
	if len(run.queue) != 0 && s.context.Err() == nil {
		run.worker.Status = working
		run.worker.LatestActivity = "Starting next request"
	}
	if run.worker.ReviewOf != "" {
		if !run.worker.Closed {
			run.worker.Closed = true
			run.worker.ClosedAt = request.request.FinishedAt
		}
		request.recordReviewerOutcome(run.worker)
		request.request.Reply = s.reviewReplyLocked(request.request)
	}
	var reviewers []*workerRun
	root := s.activeCorrectionLocked(request.request)
	// A check that did not pass keeps the review from starting; inside a
	// correction loop the writer gets the failure instead.
	checkBlocked := request.request.Status == completed && request.request.Check.blocksReview()
	reviewing := request.request.Status == completed && !checkBlocked && shouldReviewChanges(request.request.Reviewer, root, evidence.snapshot)
	if reviewing {
		reviewers = s.preparePanelLocked(run.worker, request, request.request.Reviewer, evidence.snapshot)
	}
	if err := s.persist(run.worker, request.request); err != nil {
		log.Printf("record request %s: %v", request.request.RequestID, err)
		run.worker.LatestActivity = "Could not record result"
		request.request.Status = failed
		// Keep an earlier outcome, such as a cleanup warning, next to the persistence failure.
		recordError := fmt.Sprintf("record result: %v", err)
		if request.request.Error != "" {
			recordError = request.request.Error + "\n" + recordError
		}
		request.request.Error = recordError
		if request.request.Review != nil {
			review := request.request.Review
			if review.verifies(request.request.RequestID) {
				review = s.reviewPanelLocked(request.request).snapshot()
				review.verificationIncomplete(recordError)
				request.request.Review = review
			} else {
				review.fail(recordError)
			}
			if run.worker.ReviewOf != "" {
				request.request.Reply = review.Report()
			}
		}
	}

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
	s.finishRequestLocked(request)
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

func (s *Service) persist(worker Worker, request Request) error {
	if s.setAside[worker.ID] || s.setAside[request.WorkerID] {
		return fmt.Errorf("worker %s was not restored; its records stay unchanged", request.WorkerID)
	}
	// The sequence identifies the conversation order without duplicating its ID list across records.
	requests := max(len(worker.RequestIDs), request.Sequence)
	worker.RequestIDs = nil
	worker.Usage = nil

	// Keep ownership in the history record's existing fields.
	owner := worker.WorkerOwner
	worker.WorkerOwner = WorkerOwner{}
	// The service lock serializes saves. Even a late delivery of an old
	// request writes the current worker, independently of request sequence.
	s.workerRevision++
	record := historyRecord{
		WorkerRevision: s.workerRevision, WorkerRequests: requests,
		Worker: worker, Request: request, Submission: request.submission, Delivered: &request.delivered,
		FinishedSince: request.finishedSince, Thinking: request.thinking, recordedWorkerOwner: recordedWorkerOwner(owner),
	}
	return s.writeState(request.RequestID+".json", record)
}

func (s *Service) writeState(filename string, record any) error {
	if s.historyCheck {
		return nil
	}
	file, err := os.CreateTemp(s.stateDir, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := json.NewEncoder(file).Encode(record); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.stateDir, filename))
}
