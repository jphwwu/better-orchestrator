// Package worker defines the boundary between the orchestrator core and the
// runtimes it supervises. A backend registers itself for one Runtime and
// implements opening sessions and running requests. The core dispatches
// through the Registry without importing backend types into its request
// execution. Model catalogs, plan limits and account quota remain keyed on
// Runtime because these service-wide views aggregate data by its source,
// including data kept after a worker or its session has gone.
package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Runtime identifies one worker backend.
type Runtime string

const (
	Codex      Runtime = "codex"
	OpenCode   Runtime = "opencode"
	ClaudeCode Runtime = "claude-code"
)

// Role selects the filesystem permissions of a worker.
type Role string

const (
	ReadOnly Role = "read-only"
	Writing  Role = "writing"
)

// ModelSettings select a model and a reasoning effort level.
type ModelSettings struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// ErrModelChangeRejected reports a backend's refusal of requested model
// settings.
var ErrModelChangeRejected = errors.New("model change rejected")

// ModelRejectedError reports that the model provider refused a worker's
// model at a prompt, as opposed to a failure of the runtime or the network.
// Err keeps the provider's own message.
type ModelRejectedError struct {
	Model string
	Err   error
}

func (e *ModelRejectedError) Error() string {
	return "the provider rejected model " + e.Model + ": " + e.Err.Error()
}

func (e *ModelRejectedError) Unwrap() error { return e.Err }

// ModelRefusedError reports that the model, or its provider, ended a turn
// with the ACP stop reason refusal. Better Orchestrator did not refuse
// anything. The same task will probably be refused again. Model may be empty
// when the runtime did not confirm one.
type ModelRefusedError struct {
	Model string
}

func (e *ModelRefusedError) Error() string {
	if e.Model == "" {
		return "the model refused the request (ACP stop reason refusal)"
	}
	return "the model " + e.Model + " refused the request (ACP stop reason refusal)"
}

// RefusalNote starts each note a backend adds behind a finished reply, after
// an empty line, for an operation the service refused during the turn. The
// notes are for the coordinating agent and no text of the model.
const RefusalNote = "Better Orchestrator refused "

// WithoutRefusalNotes returns the model's own text of such a reply, for a
// caller that parses it.
func WithoutRefusalNotes(reply string) string {
	text, _, _ := strings.Cut("\n\n"+reply, "\n\n"+RefusalNote)
	return strings.TrimPrefix(text, "\n\n")
}

// ErrInterrupted reports that a service shutdown cut a request short before
// its turn completed. A backend returns it, wrapped around the underlying
// cause, from Run; the core then keeps the request in progress so that
// recovery marks it interrupted instead of recording a failure. A turn that
// completed is never reported this way, even when the service stopped
// meanwhile, and neither is a request its own sender canceled.
var ErrInterrupted = errors.New("request interrupted by service shutdown")

// UncertainWriteNote applies when a writer's last operation has no known
// outcome. A missing prompt response cannot rule out a file edit or commit.
const UncertainWriteNote = "The worker may have changed files or made commits. Inspect changes REQUEST_ID (MCP request_changes) and git log before requesting only the remaining work."

// ErrUncertainWrite accompanies the runtime error so status can warn about a
// retry without interpreting text supplied by a provider.
var ErrUncertainWrite = errors.New(UncertainWriteNote)

// PromptSent reports, when anyone observes it, that the session is open and
// the request's prompt goes to the runtime now.
func (r Request) PromptSent() {
	if r.ObservePrompt != nil {
		r.ObservePrompt()
	}
}

// MarkInterrupted wraps err in ErrInterrupted when it ended a request because
// the service stopped. It leaves nil errors, canceled requests, and rejected
// model changes alone.
func MarkInterrupted(req Request, err error) error {
	return MarkInterruptedBy(req.Service, req.Cancel, err)
}

// MarkInterruptedBy is MarkInterrupted for a backend that holds the service
// and request contexts instead of a Request.
func MarkInterruptedBy(service, cancel context.Context, err error) error {
	if err == nil || errors.Is(err, ErrModelChangeRejected) {
		return err
	}
	if service.Err() == nil || cancel.Err() != nil {
		return err
	}

	return fmt.Errorf("%w: %w", ErrInterrupted, err)
}

// StartupTimeout bounds session creation for one request.
const StartupTimeout = 30 * time.Second

// StoredSessionDeletionTimeout bounds deleting a worker's stored sessions as
// a whole, including starting the runtime only to reach its storage.
const StoredSessionDeletionTimeout = StartupTimeout + 10*time.Second

// OpenDuringRequest opens a session for a request whose previous session is
// spent, binding the startup timeout to the request's cancellation.
func OpenDuringRequest(backend Backend, req Request) (Session, OpenInfo, error) {
	ctx, cancel := context.WithTimeout(req.Service, StartupTimeout)
	stop := context.AfterFunc(req.Cancel, cancel)
	defer stop()

	opened, info, err := backend.Open(req.Service, ctx, req.Descriptor, req.Checkout, req.History)
	cancel()
	return opened, info, MarkInterrupted(req, err)
}

// ForeignSessionError reports a session a backend cannot drive.
func ForeignSessionError(runtime string) error {
	return fmt.Errorf("the %s backend received a foreign session", runtime)
}

// Session represents a backend conversation. Backend.Run executes requests on
// it. A SpentSessionRetainer can still describe a conversation after its
// process ends.
type Session interface {
	Close()
	Reusable() bool
	WaitForWork(wake <-chan struct{}) bool
	StopBackgroundTerminals() error
}

// ProcessEnder is a session that can end every process its worker started,
// including ones that left the runtime's process tree. The service calls it
// when a request ends, before its last checks of the worktree.
type ProcessEnder interface {
	EndWorkerProcesses() error
}

// WorktreeHolder is a session that holds the worktree from its start until
// EndWorkerProcesses succeeded after its last request and after its end.
// Meanwhile something may still change the worktree: the service makes no WIP
// commit, starts no request in it, and neither removes it nor hands it to
// another worker.
type WorktreeHolder interface {
	Session
	ProcessEnder
	HoldsWorktree()
}

// LeftoverEnder is a backend whose worker's processes can outlive the service
// that started them. The service calls it after a restart, before anything
// else happens in the worker's worktree.
type LeftoverEnder interface {
	EndLeftoverProcesses(ctx context.Context, d Descriptor) error
}

// StopRestorer is a session that can tell, after the service ended its process
// because of a stopped turn, that the stored session is fine and the next
// request should restore it, for a writer too.
type StopRestorer interface {
	RestoresAfterStop() bool
}

// ClosedWorktreeParent is a backend whose sandbox cannot keep a writer from
// moving its worktree away and leaving a link in its place. The service puts
// each of its worktrees into a directory of its own that is closed for
// writing.
type ClosedWorktreeParent interface {
	ClosesWorktreeParent() bool
}

// StopObserver is a session that can tell, after a stopped turn ended it,
// whether its runtime ended the session or process itself.
type StopObserver interface {
	// StopEndedSession returns what showed that the runtime ended the
	// session or its process after the stop, or "" when it kept them or
	// the service ended the process.
	StopEndedSession() string
}

// SessionDeleter is a live session whose backend keeps sessions in
// persistent storage. DeleteStoredSessions deletes the given owned sessions
// from that storage and returns the IDs it could not remove.
type SessionDeleter interface {
	DeleteStoredSessions(ctx context.Context, ids []string) []string
}

// SessionStore is a backend that keeps sessions in persistent storage.
// DeleteStoredSessions deletes the given owned sessions of the described
// worker without a live session and returns the IDs it could not remove.
type SessionStore interface {
	DeleteStoredSessions(ctx context.Context, d Descriptor, checkout string, ids []string) []string
}

// AccessSession is a session that reports its provider access metadata.
type AccessSession interface {
	Access() Access
	AccessForPrompt(context.Context) Access
}

// Descriptor describes the admitted worker a backend opens a session for.
type Descriptor struct {
	Runtime Runtime
	Role    Role
	StartPolicy
	StartAccess
	ModelSettings
	// MaxCredits is the Copilot CLI session soft cap; zero leaves it unset.
	MaxCredits int
	// CommitConvention is the profile's free-text commit message convention,
	// for a writer that commits.
	CommitConvention string
	Repository       string // the source checkout the worker was started from
	MergeBase        string // the only ref or commit this worker may merge
	BaseCommit       string // the commit a writing worker's checkout was created from
	Branch           string // the branch the orchestrator created for a writing worker
	CommonGitDir     string // the shared Git directory of an assigned worktree
	GitDir           string // the assigned worktree's own Git directory, CommonGitDir/worktrees/<name>

	// ReadDirectories are directories outside the checkout that the worker
	// may read but never write: its read paths and the diff snapshot of a
	// worker started with diff_base. A backend grants read access to these
	// paths and nothing more.
	ReadDirectories []string

	// StateDirectories are the service's state directories, which hold
	// every worker's state and the writing workers' worktrees. The OpenCode
	// and Claude Code profiles deny reading them (sandbox.SecretStores),
	// apart from the worker's own checkout and read directories.
	StateDirectories []string

	// RuntimeHome is the directory the service keeps for the worker's
	// runtime state across its processes, for a runtime that keeps one
	// there (Copilot CLI's COPILOT_HOME). It goes with the worker's stored
	// sessions (SessionDeleter, SessionStore).
	RuntimeHome string

	// OwnerDirectory is where a writing worker's runtime saves the record of
	// each start attempt before it starts anything (runtimeowner.Begin), so
	// that the service can settle what a crash of the service left. Empty for
	// a read-only worker, and in tests that do not look at it: the runtime
	// then makes no record.
	OwnerDirectory string

	// ResumeSessionID is the stored session the worker owned before a
	// service restart, set only for the first open after the restart. A
	// backend that can continue it does so, and otherwise opens a fresh
	// session that carries the history excerpts. ResumeMissesRequests
	// reports that the worker also owns later sessions, which may have run
	// requests the resumed session never saw, so it still needs the excerpts.
	ResumeSessionID      string
	ResumeMissesRequests bool
	// CopilotSessionCredits holds the durable checkpoints of owned sessions.
	CopilotSessionCredits map[string]SessionCredits

	// RecordSession, when set, persists ownership of the stored session Open
	// creates before anything else can fail. An empty ID reports that Open
	// removed that session again.
	RecordSession func(id string) error
}

// OpenInfo reports the effective provider and model of an opened session.
type OpenInfo struct {
	Provider string
	Model    string
	// VerifiedModel and EffectiveEffort are the model and reasoning effort
	// the runtime confirmed for the session, when it confirms them at open.
	// VerifiedModel is the full name the worker was asked for, such as
	// provider/model; EffectiveEffort is empty when the model offers no
	// effort variants.
	VerifiedModel   string
	EffectiveEffort string
	// SessionID identifies the opened session in the backend's persistent
	// storage, when it keeps one.
	SessionID string
}

// Request carries one turn's execution inputs.
type Request struct {
	// WorkerID and RequestID name the request in the service log lines a
	// backend writes.
	WorkerID  string
	RequestID string
	Task      string
	// Service bounds the session lifetime; Cancel ends with this request.
	Service context.Context
	Cancel  context.Context

	Descriptor Descriptor
	Checkout   string
	History    string

	// Current are the worker's persisted settings and Requested are the
	// settings for this request. Verify persists settings the backend
	// confirmed against its runtime.
	Current   ModelSettings
	Requested ModelSettings
	Verify    func(ModelSettings) error

	Approvals *runtime.ApprovalObserver
	Questions *QuestionObserver
	// Steering takes messages into the running turn (delivery now); it may
	// be nil.
	Steering *Steering

	// HeavySlotGate waits for a slot of the machine-wide limit of heavy
	// commands before a backend runs a command itself in the host sandbox
	// (HeavySlotGate.Wait); it may be nil.
	HeavySlotGate HeavySlotGate

	// SimulatorTests is the repository's list of simulator tests from the
	// worktree's base commit, for a worker started with --simulator-tests;
	// nil when the list could not be read or the option is off.
	SimulatorTests *SimulatorTests

	// RetireSessions contains owned sessions superseded by a replacement.
	// RecordSession persists the new session and any outstanding removals.
	RetireSessions []string
	RecordSession  func(opened string, abandoned []string) error

	// ProtectOutput registers automatically supplied credentials before
	// the runtime reports its first output, also after a session replacement.
	ProtectOutput func([]string)

	// ObservePrompt reports that the session is open and the backend now
	// hands the request's prompt to the runtime; backends call it through
	// PromptSent. ObserveEvent reports that the runtime sent anything at all
	// for this request, including events that change nothing the other
	// observers show. The core uses both to tell a silent model provider
	// from a busy one: the silence clock starts at the prompt, so a slow
	// open never counts as silence.
	ObservePrompt    func()
	ObserveEvent     func()
	ObserveModelCall func(open bool)
	// ObservePermission reports a permission request of the runtime that
	// waits for Better Orchestrator's answer (open), by the runtime's
	// callback ID, with the tool call it asks for, and its answer (closed).
	// A stall names such a request instead of a silent model provider. It
	// can be called with the core's lock held (an approval's answer), so it
	// must not take that lock.
	ObservePermission func(callbackID, tool string, open bool)
	ObserveTool       func(runtime.ToolUpdate)
	ObserveThinking   func(runtime.ThinkingUpdate)
	ObserveReply      func(string)
	ObserveModel      func(string)
	// ObserveProvider reports the provider and model of a session the backend
	// reopened during the request, so status keeps what the new session verified.
	ObserveProvider   func(provider, model string)
	ObserveAccess     func(provider, model string, access Access)
	ObserveMCPServers func(MCPServerStatusSource)
	// ObserveMCPTitleCoverage reports the imported servers known to use
	// the recorded title format for this request.
	ObserveMCPTitleCoverage func(servers []string)
	ObserveUsage            func(UsageUpdate)
	// ObserveRequestUsage reports the usage of this request alone
	// (RequestUsage). Unlike ObserveUsage, which feeds the worker's
	// session total, a count reported after the request ended still reaches
	// this request; a backend that can see late counts must keep the callback
	// until they have arrived.
	ObserveRequestUsage func(RequestUsage)
	// RecordCopilotCredits commits a checkpoint and its request's credit
	// measurement together. It can also be called after the request ended.
	RecordCopilotCredits func(sessionID string, state SessionCredits, usage RequestUsage) error
}

// HeavySlotGate takes a slot for command when it is heavy (xcodebuild, simctl)
// and returns at once otherwise. It waits until a slot is free or ctx ends;
// release frees the slot and is safe to call more than once.
type HeavySlotGate func(ctx context.Context, command string) (release func(), err error)

// Wait takes a heavy-command slot for command, or nothing when the request
// has no limit (a nil gate). Without an error the caller runs the command
// and calls release when it ended; with one, ctx ended and the command must
// not run.
func (h HeavySlotGate) Wait(ctx context.Context, command string) (release func(), err error) {
	if h == nil {
		return func() {}, ctx.Err()
	}
	return h(ctx, command)
}

// Run runs a command in the host sandbox once it holds a slot, so the wait
// never counts toward the command's time limit, and frees the slot when the
// run returns: sandbox.RunCommand has then ended the command's process
// group. A wait that ctx ends runs nothing and returns a canceled run.
func (h HeavySlotGate) Run(ctx context.Context, command sandbox.HostCommand, run func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error)) (sandbox.CommandRun, error) {
	release, err := h.Wait(ctx, command.Command)
	if err != nil {
		return sandbox.CommandRun{Canceled: true}, nil
	}
	defer release()
	return run(ctx, command)
}

// Backend implements one runtime behind the worker boundary.
type Backend interface {
	// PreparesAtStart reports whether Service.Start opens the session before
	// the request loop runs. Backends that resolve per-request model settings
	// at session creation open with the first request instead.
	PreparesAtStart() bool
	// Open starts a new session for the described worker at checkout.
	Open(ctx, startup context.Context, d Descriptor, checkout, history string) (Session, OpenInfo, error)
	// Run executes one request. A nil session makes the backend open one for
	// this request. A session that opts into SpentSessionRetainer can arrive
	// spent or already closed. Run closes that handle and reports the
	// replacement. Run returns the session for turn cleanup and possible
	// reuse, or nil if no handle remains. An error wrapping ErrInterrupted
	// reports that a service shutdown cut the request short. A nil error
	// means the turn ended without a runtime failure.
	Run(session Session, req Request) (Session, string, error)
}

// SendNowSupport is implemented by a backend that can say before a turn
// runs whether a worker's session can take a message mid-turn.
type SendNowSupport interface {
	// SendNowUnavailable returns why the described worker's session cannot
	// take a message while a turn runs (delivery now), or "" when it can or
	// the backend cannot tell yet. session is the worker's open session, or
	// nil. The backend's Run says the same through Request.Steering once it
	// runs; this answer covers the time before.
	SendNowUnavailable(session Session, d Descriptor) string
}

// TurnBoundSteering is implemented by a backend whose messages sent now join
// the running turn or are refused: its runtime never runs one as a turn of
// its own, also not one that arrives as the turn ends. Claude Code, OpenCode
// and Copilot CLI run such a late message as a further turn
// (docs/send-now.md, "Late messages"), so they do not implement it.
type TurnBoundSteering interface {
	SteeringStaysInTurn() bool
}

// StoredSessionResumer is implemented by a backend whose Open continues the
// stored session named in Descriptor.ResumeSessionID. A backend without it
// opens a new session that carries history excerpts instead.
type StoredSessionResumer interface {
	ResumesStoredSession() bool
}

// SessionAfterStop is implemented by a backend that says whether the session
// of a worker survives the stop of a request's turn, as a cancel or an
// interrupt makes it. A session that survives continues with the worker's
// next request; one that does not is replaced by a new session that gets
// excerpts of the conversation. A backend without it is taken not to keep
// its session.
type SessionAfterStop interface {
	// StopEndsSession returns why stopping a turn ends the described
	// worker's session, or "" when the session stays open for the next
	// request.
	StopEndsSession(d Descriptor) string
}

// ModelValidator checks explicit settings against the runtime catalog without sending a prompt.
// stateDirectories are the service's (Descriptor.StateDirectories); the
// check runs in the worker sandbox, which denies reading them.
type ModelValidator interface {
	ValidateModel(ctx context.Context, checkout string, stateDirectories []string, settings ModelSettings) error
}

// Registry maps runtimes to their backends. A replacement can overlap
// recovery of an earlier worker. Existing callers retain the adapter they read.
type Registry struct {
	mu       sync.RWMutex
	backends map[Runtime]Backend
	order    []Runtime
}

func NewRegistry() *Registry {
	return &Registry{backends: make(map[Runtime]Backend)}
}

func (r *Registry) Register(runtime Runtime, backend Backend) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.backends[runtime]; !exists {
		r.order = append(r.order, runtime)
	}
	r.backends[runtime] = backend
}

// Registered returns the adapter, or nil for an unknown runtime.
func (r *Registry) Registered(runtime Runtime) Backend {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.backends[runtime]
}

func (r *Registry) Lookup(runtime Runtime) (Backend, error) {
	backend := r.Registered(runtime)
	if backend == nil {
		return nil, fmt.Errorf("unsupported worker runtime %q", string(runtime))
	}

	return backend, nil
}

// Runtimes lists available adapters in registration order.
func (r *Registry) Runtimes() []Runtime {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var available []Runtime
	for _, runtime := range r.order {
		if r.backends[runtime] != nil {
			available = append(available, runtime)
		}
	}
	return available
}

// HostAccess is what the worker's commands in the host sandbox may use
// outside the worktree: the shared Git directory, the read and state
// directories, and a writer's env file and localhost ports.
func (d Descriptor) HostAccess() sandbox.HostAccess {
	return sandbox.HostAccess{
		CommonGitDir: d.CommonGitDir, ReadPaths: d.ReadDirectories, StateDirectories: d.StateDirectories,
		EnvFile: d.EnvFile, LocalhostPorts: d.AllowLocalhost,
	}
}
