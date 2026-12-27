package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type incomingMessage struct {
	message message
	err     error
}

const invalidParamsCode = -32602

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return e.Message
}

type Session struct {
	Approvals *ApprovalObserver
	Questions *QuestionObserver
	// ObserveEvent is worker.Request.ObserveEvent, called for every message
	// the App Server sends.
	ObserveEvent    func()
	ObserveThinking func(runtime.ThinkingUpdate)

	context     context.Context
	writeMu     sync.Mutex
	process     *exec.Cmd
	credentials []string
	input       *os.File
	incoming    chan incomingMessage
	closing     chan struct{}
	readDone    chan struct{}
	nextID      int
	// verifyAccess is set only by the confined offline process. Its first
	// initialize request contains no worker data and establishes readiness.
	verifyAccess func() error
	// steerID numbers steering messages, which decisions from the TUI
	// can send outside the reading goroutine.
	steerID atomic.Int64
	// sentNow waits for Codex's answers to messages sent into the running
	// turn (sendNow).
	sentNow worker.PendingCalls[*rpcError]
	// Steering is worker.Request.Steering: Run attaches sendNow to it while
	// a turn runs.
	Steering *worker.Steering
	// checkout and branch are the writing worker's worktree and assigned
	// branch; the branch guard denies commands that leave the branch.
	checkout     string
	branch       string
	askApprovals bool
	// git locates the branch's shared Git metadata, and private is the
	// writing worker's own temporary directory, removed on Close.
	git     sandbox.GitMetadata
	private string
	// environment switches the command environment of a writing worker
	// between its sandbox and commands the user allowed outside it.
	environment *workerEnvironment
	// processes finds every process of the worker's sandbox.
	processes sandbox.ProcessMarker
	closeOnce sync.Once
	// Close and a process sweep share this lock so that the App Server's PID
	// cannot be reaped by Close while a sweep still uses it as a parent.
	processSweepMu  sync.Mutex
	outsideEndError error
	// evidence holds the environment's directories back while a closed session
	// has no confirmed end.
	evidence worker.ProcessEvidence
	// ownProcesses are the App Server's own children (MCP servers, say),
	// recorded when a turn starts; EndWorkerProcesses keeps them.
	ownProcesses map[int]bool
	thread       string
	settings     ModelSettings
	// selectsMCPServers is set for a worker with a selection of MCP servers.
	// Codex's errors can then quote their configuration.
	selectsMCPServers bool
	turn              *turnResult
	retired           bool

	githubRead []string
	// offersSimulatorTests is set for a writer started with
	// --simulator-tests: its thread offers the simulator test tool.
	offersSimulatorTests bool
	// SimulatorTests and HeavySlotGate are those of the running request
	// (worker.Request): the repository's list from the base commit, and the
	// slot a simulator test waits for.
	SimulatorTests *worker.SimulatorTests
	HeavySlotGate  worker.HeavySlotGate
	// host holds what a simulator test's host sandbox reads besides the
	// worktree (simulatorHostAccess); runSimulatorTest runs
	// the test, sandbox.RunSimulatorTest unless a test replaces it.
	host             sandbox.HostAccess
	runSimulatorTest func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error)

	usageObserver func(UsageUpdate)
	usage         threadUsage
	// ObserveRequestUsage is worker.Request.ObserveRequestUsage of the
	// request Run serves: it receives the token counts of that request's
	// turn, also those that arrive after Run returned.
	ObserveRequestUsage func(worker.RequestUsage)

	observePlanLimits func(PlanLimits, bool)
}

func Open(ctx, startup context.Context, binary string, descriptor worker.Descriptor, checkout string, git sandbox.GitMetadata, settings, replacement ModelSettings, history string, observePlanLimits func(PlanLimits, bool)) (*Session, error) {
	if err := startup.Err(); err != nil {
		return nil, err
	}

	// Even discovery starts an App Server and can read user configuration.
	if descriptor.ProjectOnly {
		return nil, ErrProjectOnly
	}

	var unconfigured unconfiguredMCPServers
	if descriptor.MCPServers != nil {
		var err error
		if _, unconfigured, err = listMCPServers(startup, binary, checkout); err != nil {
			return nil, err
		}
	}

	policy := policyFor(descriptor.Role)
	var environment *workerEnvironment
	private := ""
	if policy == WorkspaceWrite {
		var err error
		if environment, err = newWorkerEnvironment(checkout); err != nil {
			return nil, err
		}
		private = environment.sandbox
		git.MessageTemp = environment.messageTemp
		git.MessageTempAlias = environment.current()
	}
	var processes sandbox.ProcessMarker
	if environment != nil {
		var err error
		if processes, err = sandbox.NewProcessMarker(environment.sandbox, environment.escalated); err != nil {
			environment.close()
			return nil, err
		}
	}

	// The record names the sandbox before the App Server can run anything in
	// it, and the App Server only after its identity is saved
	// (runtimeowner.Attempt.Start). Without the record nothing starts.
	var attempt *runtimeowner.Attempt
	if environment != nil && descriptor.OwnerDirectory != "" {
		var err error
		marker := runtimeowner.Marker{Writable: environment.sandbox, Protected: environment.escalated}
		attempt, err = runtimeowner.BeginWithTemporary(descriptor.OwnerDirectory, "codex", &marker, environment.base)
		if err != nil {
			environment.close()
			return nil, err
		}
		environment.attempt = attempt
	}

	// Even an implicit selection can write raw MCP settings to stderr.
	session, err := openAppServerAs(ctx, binary, checkout, nil, observePlanLimits, attempt)
	if err != nil {
		if environment != nil {
			// A registered directory stays for collection after delivery.
			if attempt == nil {
				environment.close()
			}
		}
		return nil, err
	}

	session.checkout, session.branch, session.git, session.private = checkout, git.Branch, git, private
	session.selectsMCPServers = descriptor.MCPServers != nil
	session.askApprovals = policy == WorkspaceWrite && descriptor.AskApprovals
	session.offersSimulatorTests = policy == WorkspaceWrite && descriptor.SimulatorTests
	session.githubRead = descriptor.GitHubRead
	session.host = simulatorHostAccess(descriptor)
	session.environment, session.processes = environment, processes
	err = session.initialize(startup)
	if err != nil && descriptor.MCPServers != nil {
		err = privateRPCError("initialize", err)
	}
	if err == nil && replacement.Model != "" {
		settings, err = session.resolveModelChange(startup, settings, replacement)
	}
	if err == nil {
		err = session.startThread(startup, descriptor.Charter(checkout), policy, settings, descriptor.MCPServers, unconfigured)
		if replacement.Model != "" {
			var rejection *rpcError
			if errors.As(err, &rejection) && rejection.Code == invalidParamsCode {
				err = fmt.Errorf("%w: %v", ErrModelChangeRejected, err)
			}
		}
	}

	if err == nil && history != "" {
		item := map[string]any{"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": history}}}
		err = session.call(startup, "thread/inject_items", map[string]any{"threadId": session.thread, "items": []any{item}}, nil, nil)
		if err != nil && descriptor.MCPServers != nil {
			err = privateRPCError("thread/inject_items", err)
		}
	}

	if err != nil {
		// The same order as after a request: confirm the end, then close.
		_ = session.EndWorkerProcesses()
		session.Close()
		return nil, startNextStep(err)
	}

	return session, nil
}

func openAppServer(ctx context.Context, binary, repository string, stderr *os.File, observePlanLimits func(PlanLimits, bool)) (*Session, error) {
	return openAppServerAs(ctx, binary, repository, stderr, observePlanLimits, nil)
}

// openAppServerAs starts the App Server. With an attempt, the record names its
// process group and start time before it runs anything.
func openAppServerAs(ctx context.Context, binary, repository string, stderr *os.File, observePlanLimits func(PlanLimits, bool), attempt *runtimeowner.Attempt) (*Session, error) {
	process := exec.CommandContext(ctx, binary, "app-server", "--listen", "stdio://")
	process.Dir = repository
	process.Env = sandbox.RuntimeEnvironment("CODEX_HOME")
	if stderr != nil {
		process.Stderr = stderr
	}
	return startAppServer(ctx, process, observePlanLimits, attempt, nil)
}

func startAppServer(ctx context.Context, process *exec.Cmd, observePlanLimits func(PlanLimits, bool), attempt *runtimeowner.Attempt, verifyAccess func() error) (*Session, error) {
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	process.Cancel = func() error {
		err := syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	input, err := process.StdinPipe()
	if err != nil {
		if attempt != nil {
			err = errors.Join(err, attempt.Release())
		}
		return nil, err
	}
	output, err := process.StdoutPipe()
	if err != nil {
		input.Close()
		if attempt != nil {
			err = errors.Join(err, attempt.Release())
		}
		return nil, err
	}
	start := process.Start
	if attempt != nil {
		start = func() error { return attempt.Start(process) }
	}
	if err := start(); err != nil {
		input.Close()
		output.Close()
		return nil, fmt.Errorf("start Codex App Server: %w", err)
	}

	const maxMessageSize = 16 << 20
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 64<<10), maxMessageSize)
	session := &Session{
		context: ctx, process: process, verifyAccess: verifyAccess, credentials: redact.Environment(process.Env), input: input.(*os.File),
		incoming: make(chan incomingMessage, 16), closing: make(chan struct{}), readDone: make(chan struct{}),
		sentNow:           worker.PendingCalls[*rpcError]{Prefix: "send-now-"},
		observePlanLimits: observePlanLimits,
	}
	if attempt != nil {
		session.evidence.ReleaseOnConfirmedEnd(attempt.ReleaseIfEnded)
	}
	go session.read(scanner)

	return session, nil
}

// Close is safe to call again. It keeps the worker's directories while the last
// EndWorkerProcesses could not confirm that its processes ended, so that a later
// one can still find them.
func (s *Session) Close() {
	s.closeOnce.Do(s.close)
}

func (s *Session) close() {
	s.processSweepMu.Lock()
	defer s.processSweepMu.Unlock()
	close(s.closing)
	_ = s.input.Close()
	_ = s.process.Cancel()
	_ = s.process.Wait()
	<-s.readDone
	for entry := range s.incoming {
		s.observeUsage(entry.message)
	}
	if s.environment != nil && s.environment.attempt == nil {
		s.evidence.Close(s.environment.close)
	} else {
		s.evidence.Close(nil)
	}
}

func (s *Session) Reusable() bool {
	if s.retired {
		return false
	}

	select {
	case <-s.readDone:
		return false
	default:
		return true
	}
}

// WaitForWork keeps consuming App Server notifications between turns.
func (s *Session) WaitForWork(work <-chan struct{}) bool {
	for {
		select {
		case <-work:
			return s.Reusable()
		case <-s.context.Done():
			return false
		case entry, ok := <-s.incoming:
			if !ok || entry.err != nil {
				return false
			}

			event := entry.message
			if event.Method != "" && event.ID != nil {
				if err := s.handleRequest(event); err != nil {
					return false
				}
			} else {
				s.observeUsage(event)
			}
		}
	}
}

func (s *Session) initialize(ctx context.Context) error {
	client := map[string]string{"name": "better-orchestrator", "version": "0.1.0"}
	options := map[string]any{
		"clientInfo":   client,
		"capabilities": map[string]bool{"experimentalApi": true},
	}
	if err := s.call(ctx, "initialize", options, nil, nil); err != nil {
		return err
	}
	return s.send(message{Method: "initialized"})
}

func (s *Session) startThread(ctx context.Context, charter string, policy WorkerPolicy, settings ModelSettings, mcpServers []string, unconfigured unconfiguredMCPServers) error {
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		effectiveWorkerPolicy
		ActivePermissionProfile struct{ ID string }
		Model                   string `json:"model"`
		Effort                  string `json:"reasoningEffort"`
	}
	approvalPolicy := policy.approvalPolicy(s.askApprovals)
	options := policy.threadOptions(s.checkout, charter, s.private, s.environmentPath(), approvalPolicy, settings, s.offersSimulatorTests)
	if mcpServers != nil {
		selection, err := s.selectMCPServers(ctx, unconfigured, mcpServers)
		if err != nil {
			return err
		}
		selection.apply(options["config"].(map[string]any))
	}
	if err := s.configureGitHubRead(options, policy); err != nil {
		return err
	}
	if err := s.call(ctx, "thread/start", options, &started, nil); err != nil {
		if mcpServers != nil {
			err = privateRPCError("thread/start", err)
		}
		return err
	}
	if len(s.githubRead) > 0 && started.ActivePermissionProfile.ID != options["permissions"] {
		return errors.New("Codex did not confirm the filesystem profile protecting GitHub credentials")
	}
	if started.Thread.ID == "" {
		return errors.New("Codex did not return a worker thread ID")
	}
	if err := policy.verify(s.checkout, s.private, approvalPolicy, started.effectiveWorkerPolicy); err != nil {
		return err
	}

	if err := verifySettings(settings, ModelSettings{Model: started.Model, Effort: started.Effort}); err != nil {
		return fmt.Errorf("%w: %v", ErrModelChangeRejected, err)
	}
	if mcpServers != nil {
		if err := s.verifyMCPServerSelection(ctx, started.Thread.ID, mcpServers); err != nil {
			return err
		}
	}

	s.thread = started.Thread.ID
	s.settings = ModelSettings{Model: started.Model, Effort: started.Effort}
	return nil
}

// An unresponsive server must not keep a canceled worker's queue blocked.
const controlTimeout = 2 * time.Second

func (s *Session) Run(ctx context.Context, task string, settings ModelSettings, verified func(ModelSettings) error, observeTool func(ToolUpdate), observeReply func(string)) (reply string, failure error) {
	// A writer's uncertain write already says what to inspect and do next.
	defer func() {
		if errors.Is(failure, errAppServerDisconnected) && !errors.Is(failure, worker.ErrUncertainWrite) {
			failure = fmt.Errorf("%w. Nothing restarts on its own; send a follow-up to continue", failure)
		}
	}()
	if ctx.Err() != nil {
		if verified != nil {
			s.retired = true
		}
		return "", nil
	}

	result := turnResult{
		context: ctx, threadID: s.thread, approvals: s.Approvals, questions: s.Questions,
		thinking: s.ObserveThinking,
	}
	s.turn = &result
	// However the turn ends, the reply is not repeated in the history.
	defer result.removeReplyFromHistory()
	if s.environment != nil {
		s.ownProcesses, _ = sandbox.Descendants(s.process.Process.Pid)
	}
	// Token counts that arrive after the turn ended still belong to this
	// request; its usage turn stays attributable by turn ID.
	requestUsage := s.beginRequestUsage(s.ObserveRequestUsage)
	defer func() { s.endRequestUsage(requestUsage, result.status == "completed") }()
	defer func() {
		s.turn = nil
		if s.environment != nil {
			s.environment.finishAll()
		}
	}()

	modelChange := pendingModelChange{expected: settings, verified: verified}
	observe := func(event message) error {
		if err := s.observeModelSettings(event, &modelChange); err != nil {
			return err
		}

		return result.observe(event, observeTool, observeReply)
	}

	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	input := []map[string]any{{"type": "text", "text": task, "text_elements": []any{}}}
	options := map[string]any{"threadId": s.thread, "input": input}
	overridingModel := verified != nil && settings != s.settings
	if overridingModel {
		options["model"], options["effort"] = settings.Model, settings.Effort
	}

	if err := s.call(ctx, "turn/start", options, &started, observe); err != nil {
		s.retired = true
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			if result.turnID != "" {
				_ = s.interrupt(&result, observe)
			}
			return result.reply, nil
		}

		var rejection *rpcError
		if errors.As(err, &rejection) {
			if overridingModel && rejection.Code == invalidParamsCode {
				return result.reply, fmt.Errorf("%w: %v", ErrModelChangeRejected, err)
			}
		} else if s.branch != "" && result.turnID == "" {
			return result.reply, fmt.Errorf("%w. Codex did not confirm the prompt. %w", err, worker.ErrUncertainWrite)
		} else if s.branch != "" && result.status == "" && errors.Is(err, errAppServerDisconnected) {
			return result.reply, fmt.Errorf("%w. %w", err, worker.ErrUncertainWrite)
		}

		return result.reply, err
	}

	if started.Turn.ID == "" || (result.turnID != "" && result.turnID != started.Turn.ID) {
		s.retired = true
		return result.reply, errors.New("Codex returned an unexpected turn ID")
	}
	result.turnID = started.Turn.ID
	s.bindUsageTurn(requestUsage, started.Turn.ID)
	turnID := result.turnID
	detach := s.Steering.Attach(func(ctx context.Context, text string) error { return s.sendNow(ctx, turnID, text) })
	defer detach()

	modelChange.started = true
	if err := s.verifyModelChange(&modelChange); err != nil {
		s.retired = true
		return result.reply, err
	}

	err := s.awaitCompletion(ctx, &result, observe)
	interrupted := errors.Is(err, context.Canceled) && ctx.Err() != nil
	if interrupted {
		err = s.interrupt(&result, observe)
	}
	if err != nil {
		s.retired = true
		if interrupted {
			return result.reply, nil
		}
		if s.branch != "" && errors.Is(err, errAppServerDisconnected) {
			return result.reply, fmt.Errorf("%w. %w", err, worker.ErrUncertainWrite)
		}
		return result.reply, err
	}

	if modelChange.verified != nil {
		s.retired = true
		if !interrupted {
			return result.reply, fmt.Errorf("%w: Codex did not confirm model %q with reasoning effort %q", ErrModelChangeRejected, settings.Model, settings.Effort)
		}
	}

	if result.status == "failed" && result.connectionLost {
		return result.reply, fmt.Errorf("Codex lost the connection to the model provider after its retries: %s", result.errorMessage)
	}
	if result.status != "completed" && !(interrupted && result.status == "interrupted") {
		return result.reply, fmt.Errorf("Codex turn %s: %s", result.status, result.errorMessage)
	}
	return result.reply, nil
}

func (s *Session) awaitCompletion(ctx context.Context, result *turnResult, observe func(message) error) error {
	for result.status == "" {
		event, err := s.receive(ctx)
		if err != nil {
			return err
		}
		if err := observe(event); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) interrupt(result *turnResult, observe func(message) error) error {
	ctx, cancel := context.WithTimeout(s.context, controlTimeout)
	defer cancel()
	if err := s.call(ctx, "turn/interrupt", map[string]string{"threadId": s.thread, "turnId": result.turnID}, nil, observe); err != nil && result.status == "" {
		return err
	}

	return s.awaitCompletion(ctx, result, observe)
}

// Interrupting a turn leaves Unified Exec processes attached to the thread.
func (s *Session) StopBackgroundTerminals() error {
	ctx, cancel := context.WithTimeout(s.context, controlTimeout)
	defer cancel()
	err := s.call(ctx, "thread/backgroundTerminals/clean", map[string]string{"threadId": s.thread}, nil, nil)
	if err != nil {
		s.retired = true
	}
	return err
}

type turnResult struct {
	context   context.Context
	threadID  string
	turnID    string
	started   bool
	approvals *ApprovalObserver
	questions *QuestionObserver
	// brokered are the results of commands Better Orchestrator ran in its
	// broker, and refused the reasons it refused commands, by item ID. Codex
	// shows both as declined escalations.
	// A simulator test records its result from its own goroutine
	// (handleSimulatorTest), so ownMu guards both.
	ownMu        sync.Mutex
	brokered     map[string]brokerRun
	refused      map[string]string
	status       string
	reply        string
	errorMessage string
	replyItemID  string
	partialReply strings.Builder

	thinking  func(runtime.ThinkingUpdate)
	reasoning map[string]reasoningStream
	// completedMessage is the last message that completed. It is the reply
	// until another item starts; then it goes to the request's history
	// (recordMessage).
	completedMessage completedMessage
	// replyMessageID is the message the reply is the text of, and
	// recordedMessages are the ones already in the history.
	replyMessageID   string
	recordedMessages map[string]bool

	// reconnecting is set while Codex retries a lost model connection.
	reconnecting   bool
	connectionLost bool
}

type turnNotification struct {
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	RequestID json.RawMessage `json:"requestId"`
	ItemID    string          `json:"itemId"`
	Item      toolItem        `json:"item"`
	Delta     string          `json:"delta"`
	Message   string          `json:"message"`
	Changes   json.RawMessage `json:"changes"`
	WillRetry bool            `json:"willRetry"`
	Error     json.RawMessage `json:"error"`
	Turn      struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"turn"`

	SummaryIndex int `json:"summaryIndex"`
	ContentIndex int `json:"contentIndex"`
}

func (t *turnResult) observe(event message, observeTool func(ToolUpdate), observeReply func(string)) error {
	switch event.Method {
	case "turn/started", "item/started", "item/completed", "turn/completed",
		"item/reasoning/summaryTextDelta", "item/reasoning/summaryPartAdded", "item/reasoning/textDelta",
		"item/commandExecution/outputDelta", "item/fileChange/outputDelta",
		"item/fileChange/patchUpdated", "item/mcpToolCall/progress", "item/agentMessage/delta", "serverRequest/resolved", "error":
	default:
		return nil
	}

	var params turnNotification
	if err := json.Unmarshal(event.Params, &params); err != nil {
		if event.Method == "serverRequest/resolved" {
			return nil
		}
		return err
	}
	if params.ThreadID != t.threadID {
		return nil
	}
	if event.Method == "serverRequest/resolved" {
		if t.approvals != nil {
			t.approvals.Resolved(string(params.RequestID))
		}
		if t.questions != nil {
			t.questions.Resolved(string(params.RequestID))
		}
		return nil
	}

	turnID := params.TurnID
	if turnID == "" {
		turnID = params.Turn.ID
	}
	if turnID == "" {
		return nil
	}

	// Terminal cleanup can emit late item events after an interrupted turn ends.
	if t.turnID == "" && event.Method == "turn/started" {
		t.turnID = turnID
	}

	if turnID != t.turnID {
		return nil
	}
	if t.approvals != nil {
		t.approvals.observe(event.Method, params)
	}
	if event.Method == "error" {
		t.observeError(params, observeTool)
		return nil
	}
	if t.reconnecting && event.Method != "turn/completed" {
		// The model answers again; later events set their own activity.
		t.reconnecting = false
		observeTool(ToolUpdate{TurnID: turnID, Activity: "working"})
	}

	switch event.Method {
	case "turn/started":
		t.started = true
		observeTool(ToolUpdate{TurnID: turnID, Activity: "working"})
	case "item/started", "item/completed":
		completed := event.Method == "item/completed"
		if !completed || params.Item.Type == "agentMessage" {
			// An item that starts, or another message, ends the message
			// before it: it is not the reply, which is the last one.
			t.recordMessage(params.Item.ID)
		}
		if params.Item.Type == "reasoning" {
			t.observeReasoningItem(params.Item, completed)
			break
		}
		if completed && params.Item.Type == "agentMessage" {
			t.completedMessage = completedMessage{itemID: params.Item.ID, text: params.Item.Text}
			t.replyMessageID = params.Item.ID
			t.reply = params.Item.Text
			observeReply(t.reply)
		}

		if update, ok := params.Item.update(turnID, completed); ok {
			t.applyOwnAnswer(&update)
			observeTool(update)
		}
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		t.observeReasoningDelta(event.Method, params)
	case "item/reasoning/summaryPartAdded":
		if t.thinking != nil {
			t.thinking(runtime.ThinkingUpdate{TurnID: turnID, ItemID: params.ItemID})
		}
	case "item/agentMessage/delta":
		if t.replyItemID != params.ItemID {
			t.partialReply.Reset()
			t.replyItemID = params.ItemID
		}
		t.replyMessageID = params.ItemID

		t.partialReply.WriteString(params.Delta)
		t.reply = t.partialReply.String()
		observeReply(t.reply)
	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		observeTool(ToolUpdate{TurnID: turnID, ItemID: params.ItemID, Delta: params.Delta})
	case "item/fileChange/patchUpdated":
		observeTool(ToolUpdate{TurnID: turnID, ItemID: params.ItemID, Output: rawOutput(params.Changes)})
	case "item/mcpToolCall/progress":
		observeTool(ToolUpdate{TurnID: turnID, ItemID: params.ItemID, Delta: params.Message + "\n"})
	case "turn/completed":
		t.status = params.Turn.Status
		t.errorMessage = params.Turn.Error.Message
	}
	return nil
}

type turnError struct {
	Message   string          `json:"message"`
	ErrorInfo json.RawMessage `json:"codexErrorInfo"`
}

// connectionErrors are the codexErrorInfo variants Codex reports for a model
// connection that failed or dropped.
var connectionErrors = map[string]bool{
	"httpConnectionFailed": true, "responseStreamConnectionFailed": true, "responseStreamDisconnected": true,
}

// kind returns the codexErrorInfo variant, which Codex sends as a bare
// string or as an object keyed by the variant.
func (e turnError) kind() string {
	var name string
	if json.Unmarshal(e.ErrorInfo, &name) == nil {
		return name
	}

	var variant map[string]json.RawMessage
	if json.Unmarshal(e.ErrorInfo, &variant) == nil && len(variant) == 1 {
		for name := range variant {
			return name
		}
	}
	return ""
}

// observeError handles Codex's error notification. With willRetry, Codex is
// reconnecting to the model provider, and the worker shows that as its
// activity. Without willRetry, Codex has given up; a final error after a
// lost connection lets the failed turn name that cause.
func (t *turnResult) observeError(params turnNotification, observeTool func(ToolUpdate)) {
	var failure turnError
	if json.Unmarshal(params.Error, &failure) != nil {
		return
	}

	connection := connectionErrors[failure.kind()]
	if params.WillRetry {
		if !connection {
			return
		}

		t.reconnecting = true
		activity := "Reconnecting to the model provider"
		if attempt, found := strings.CutPrefix(failure.Message, "Reconnecting... "); found && attempt != "" {
			activity += " (" + attempt + ")"
		}
		observeTool(ToolUpdate{TurnID: t.turnID, Activity: activity})
		return
	}

	// After spent reconnects Codex reports the final error as "other"; a
	// specific variant such as unauthorized names a different cause. The
	// failed turn/completed that follows carries the same message.
	t.connectionLost = connection || (t.reconnecting && failure.kind() == "other")
	t.reconnecting = false
}

func (s *Session) call(ctx context.Context, method string, params any, result any, observe func(message) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	s.nextID++
	id := strconv.Itoa(s.nextID)
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if err := s.send(message{ID: json.RawMessage(id), Method: method, Params: body}); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}

	for {
		event, err := s.receive(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if event.Method == "" && string(event.ID) == id {
			if event.Error != nil {
				return fmt.Errorf("%s: %w", method, redact.New(s.credentials).Error(event.Error))
			}
			if result == nil {
				return nil
			}
			return json.Unmarshal(event.Result, result)
		}
		if observe != nil {
			if err := observe(event); err != nil {
				return err
			}
		}
	}
}

func (s *Session) send(event message) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.verifyAccess != nil && event.Method != "initialize" {
		if err := s.verifyAccess(); err != nil {
			return err
		}
	}
	if err := s.input.SetWriteDeadline(time.Now().Add(controlTimeout)); err != nil {
		return err
	}
	return json.NewEncoder(s.input).Encode(event)
}

var errAppServerDisconnected = errors.New("Codex App Server disconnected")

// startNextStep names what to do about an App Server that ended or stayed
// silent while it started, as an outdated or incompatible CLI does. Other
// errors, among them a canceled start and an answered refusal, stay as they are.
func startNextStep(err error) error {
	var garbled *json.SyntaxError
	switch {
	case errors.Is(err, errAppServerDisconnected) || errors.Is(err, syscall.EPIPE) || errors.As(err, &garbled):
		return fmt.Errorf("%w. The Codex CLI could not serve a worker: check codex --version and update it "+
			"(npm install -g @openai/codex), or set BETTER_ORCHESTRATOR_CODEX to a current one, then send the task again", err)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w. The Codex CLI did not answer in time: check codex login status and the network, then send the task again", err)
	}

	return err
}

func (s *Session) receive(ctx context.Context) (message, error) {
	for {
		var event message
		select {
		case <-ctx.Done():
			return message{}, ctx.Err()
		case <-s.context.Done():
			return message{}, s.context.Err()
		case entry, ok := <-s.incoming:
			if !ok {
				return message{}, errAppServerDisconnected
			}
			if entry.err != nil {
				return message{}, entry.err
			}
			event = entry.message
		}

		if s.ObserveEvent != nil {
			s.ObserveEvent()
		}

		if event.Method == "" || event.ID == nil {
			s.observeUsage(event)
			return event, nil
		}

		if err := s.handleRequest(event); err != nil {
			return message{}, err
		}
	}
}

func (s *Session) read(output *bufio.Scanner) {
	defer close(s.readDone)
	defer close(s.incoming)

	for output.Scan() {
		var event message
		if err := json.Unmarshal(output.Bytes(), &event); err != nil {
			s.publish(incomingMessage{err: fmt.Errorf("decode Codex App Server message: %w", err)})
			return
		}

		if s.handlePlanLimits(event) || s.takeSteerAnswer(event) {
			continue
		}

		if !s.publish(incomingMessage{message: event}) {
			return
		}
	}

	if err := output.Err(); err != nil {
		s.publish(incomingMessage{err: fmt.Errorf("read Codex App Server: %w", err)})
	}
}

func (s *Session) publish(entry incomingMessage) bool {
	select {
	case s.incoming <- entry:
		return true
	case <-s.closing:
		return false
	}
}
