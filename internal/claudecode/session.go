package claudecode

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	loginRemedy = "run claude auth login"
	loginError  = "Claude Code authentication failed; " + loginRemedy + " or check the credentials for your configured provider"
)

var readOnlyTools = []string{"Glob", "Grep", "Read"}
var writingTools = []string{"Bash", "Edit", "Glob", "Grep", "Read", "Write"}

const writingPermissionMode = "acceptEdits"

type Session struct {
	ObserveModel      func(string)
	observePlanLimits func(PlanLimits)

	context          context.Context
	launch           launcher
	id               string
	history          string
	instructions     string
	instructionsNote string
	role             worker.Role
	charter          string

	provider     string
	subscription bool
	// costBase is total_cost_usd at the end of the latest request that got a
	// result. Claude Code restores a resumed session's totals, so each
	// result's total includes the requests before it. Measured on December
	// 11, 2026 with Claude Code 2.1.341 (--print, then --resume): the second
	// result's usage was per process (output_tokens 4), but total_cost_usd
	// (0.268438, then 0.3134111) and modelUsage were cumulative over the
	// session. The base needs no persisting: it lives as long as the native
	// session can be resumed. A Session opened again, after a service restart
	// or a retired one, starts a new native session (newSessionID with
	// --session-id and excerpts of the conversation), whose total starts at 0.
	costBase float64
	resume   bool
	retired  bool
	// evidence holds the launcher's directories back while a closed session
	// has no confirmed end.
	evidence worker.ProcessEvidence
}

func Open(ctx, startup context.Context, descriptor worker.Descriptor, checkout, history string) (*Session, error) {
	binary := os.Getenv("BETTER_ORCHESTRATOR_CLAUDE")
	if binary == "" {
		binary = "claude"
	}

	binary, err := exec.LookPath(binary)
	if err != nil {
		return nil, errors.New("Install Claude Code or set BETTER_ORCHESTRATOR_CLAUDE to its executable")
	}

	launch, err := newLauncher(binary, checkout, descriptor)
	if err != nil {
		return nil, err
	}
	if descriptor.Role == worker.Writing {
		launch.owner = descriptor.OwnerDirectory
	}

	// The sandbox's processes are found by the kernel, wherever they are, so
	// the record of the attempt needs no process to be named. It is saved
	// before the first command runs in the sandbox, and no command runs
	// without it.
	var attempt *runtimeowner.Attempt
	if descriptor.Role == worker.Writing && descriptor.OwnerDirectory != "" && launch.processes != nil {
		attempt, err = runtimeowner.Begin(descriptor.OwnerDirectory, "claude-code", &launch.marker, false)
		if err != nil {
			launch.close()
			return nil, err
		}
	}

	auth, err := launch.verify(startup, descriptor.Role)
	if err != nil {
		if attempt != nil {
			// A record stays unless the end of the sandbox's processes is
			// confirmed: a later service settles it.
			if _, endErr := launch.processes.EndProcesses(nil); endErr == nil {
				_ = attempt.Release()
			}
		}
		launch.close()
		return nil, err
	}

	session := &Session{
		context: ctx, launch: launch, id: newSessionID(),
		history: history, provider: auth.provider(), subscription: auth.subscription(launch.env),
		role: descriptor.Role, charter: descriptor.Charter(checkout),
	}
	if attempt != nil {
		session.evidence.ReleaseOnConfirmedEnd(attempt.ReleaseIfEnded)
	}
	if launch.readOnlyScope != nil {
		session.charter += sandbox.ReadOnlyCacheCommandsInstructions
	}
	if session.role == worker.Writing {
		session.instructions, err = worker.CommittedInstructions(startup, checkout, descriptor.BaseCommit)
		if err != nil {
			session.instructionsNote = "Skipped the repository's AGENTS.md: " + err.Error()
			log.Printf("Claude Code worker in %s: %s", checkout, session.instructionsNote)
		}
	}

	return session, nil
}

// Close is safe to call again. It keeps the worker's directories while the last
// EndWorkerProcesses could not confirm that its processes ended.
func (s *Session) Close() {
	s.retired = true
	s.evidence.Close(s.launch.close)
}

func (s *Session) Reusable() bool {
	return !s.retired && s.context.Err() == nil
}

func (s *Session) WaitForWork(work <-chan struct{}) bool {
	select {
	case <-work:
		return s.Reusable()
	case <-s.context.Done():
		return false
	}
}

// EndWorkerProcesses ends every process of a writing worker's sandbox,
// also one that left Claude Code's process tree. Claude Code itself runs
// once per request and has exited by now.
func (s *Session) EndWorkerProcesses() error {
	if s.launch.processes == nil {
		return nil
	}
	_, err := s.launch.processes.EndProcesses(nil)
	s.evidence.Ended(err)
	return err
}

func (s *Session) StopBackgroundTerminals() error {
	// Run waits for the CLI, and cancellation terminates the entire process group.
	return nil
}

func (s *Session) Provider() string {
	return s.provider
}

// Run executes one turn. A canceled request returns its partial text and no
// error. A turn that a service shutdown cut short returns its partial text and
// worker.ErrInterrupted; a turn whose result arrived completed.
func (s *Session) Run(req worker.Request) (string, error) {
	ctx, cancel := context.WithCancel(req.Cancel)
	defer cancel()
	stop := context.AfterFunc(s.context, cancel)
	defer stop()

	s.refuseSendNow(req)
	task := req.Task
	if s.instructionsNote != "" && req.ObserveTool != nil {
		req.ObserveTool(runtime.ToolUpdate{Activity: s.instructionsNote})
	}
	if s.history != "" {
		task = s.history + "\nNew request:\n" + task
	}

	// The instructions come first so that only the task follows a
	// "New request:" marker.
	if s.instructions != "" {
		separator := "\n\nNew request:\n"
		if s.history != "" {
			separator = "\n\n"
		}
		task = "The repository's AGENTS.md instructions follow; honor them for this request.\n\n" +
			s.instructions + separator + task
	}

	reply, turn, err := s.runTurn(ctx, req, task)
	if err == nil || turn == nil || !turn.loginRejected() || s.provider != "anthropic" || ctx.Err() != nil {
		return reply, err
	}

	// Claude Code cannot save a renewed login inside the worker sandbox
	// (ticket 17 of the OpenCode integration), so it is renewed outside.
	if req.ObserveTool != nil {
		req.ObserveTool(runtime.ToolUpdate{Activity: "Renewing the Claude Code login outside the worker sandbox"})
	}
	if err := s.launch.renewLogin(ctx); err != nil {
		if ctx.Err() != nil {
			if req.Cancel.Err() != nil {
				return reply, nil
			}
			return reply, worker.MarkInterruptedBy(s.context, req.Cancel, ctx.Err())
		}
		log.Printf("Claude Code worker in %s: %v", s.launch.checkout, err)
		return reply, loginNotRenewed(turn.result.LoginExpired)
	}
	if !turn.retrySafe() {
		return reply, errors.New("Claude Code authentication failed during the request" +
			loginDetail(http.StatusUnauthorized, turn.result.LoginExpired) + "; Better " +
			"Orchestrator renewed the login outside the worker sandbox, so send the request again")
	}

	// The failed turn may have stored its session; a first request starts
	// a new one instead of reusing the ID.
	if !s.resume {
		s.id = newSessionID()
	}
	reply, turn, err = s.runTurn(ctx, req, task)
	if err != nil && turn != nil && turn.loginRejected() {
		return reply, loginNotRenewed(turn.result.LoginExpired)
	}
	return reply, err
}

// runTurn runs Claude Code once for task. It returns the turn's updates
// whenever Claude Code ran, so that the caller can tell why it failed.
func (s *Session) runTurn(ctx context.Context, req worker.Request, task string) (string, *turnUpdates, error) {
	cmd := s.command(ctx)
	if req.ProtectOutput != nil {
		req.ProtectOutput(redact.Environment(cmd.Env))
	}
	var input *controlStream
	var childInput *os.File
	if s.controlled() {
		stream, stdin, err := newControlStream(ctx, cmd)
		if err != nil {
			return "", nil, err
		}
		defer stream.close()
		defer stdin.Close()
		stream.heavySlot = req.HeavySlotGate
		input, childInput = stream, stdin
	} else {
		cmd.Stdin = strings.NewReader(task)
	}

	output, err := cmd.StdoutPipe()
	if err != nil {
		s.retired = true
		return "", nil, fmt.Errorf("open Claude Code worker stream: %w", err)
	}

	release, err := s.launch.start(cmd)
	if err != nil {
		_ = output.Close()
		s.retired = true
		return "", nil, fmt.Errorf("could not start Claude Code in the %s sandbox; check the installation and sandbox support", s.role)
	}

	turn := turnUpdates{
		id: s.id, tool: req.ObserveTool, reply: req.ObserveReply, observeEvent: req.ObserveEvent,
		observePlanLimits: s.observePlanLimits,
	}
	if req.ObserveThinking != nil {
		turn.thinking = thinkingStream{turnID: newSessionID(), observe: req.ObserveThinking}
	}
	if input != nil {
		turn.steering = req.Steering
	}
	// The usage counts for the request however it ended, also a canceled one.
	defer s.reportUsage(req, &turn)
	scanner := bufio.NewScanner(output)
	var readError error
	if input != nil {
		_ = childInput.Close()
		if req.Descriptor.AskApprovals {
			turn.approvals = req.Approvals
		}
		readError = s.readWritingTurn(scanner, &turn, input, task, cmd.Cancel)
	} else {
		readError = s.readTurn(scanner, &turn)
	}
	if readError != nil {
		_ = cmd.Cancel()
	}

	processError := cmd.Wait()
	release()
	s.retired = readError != nil || processError != nil || ctx.Err() != nil

	// The cancellation kills the process, so only a result that arrived before
	// shows that the turn completed.
	finished := readError == nil && turn.result.Seen && !turn.result.Failed
	if ctx.Err() != nil && !finished {
		if req.Cancel.Err() != nil {
			// The sender canceled the request.
			// Both roles resume the same way: every turn is a process of its
			// own with --session-id (the first) or --resume. The session
			// exists once the model produced a message, or earlier.
			if s.resume || turn.startedModel {
				s.markPrompted()
				s.retired = false
			}
			return turn.text.String(), nil, nil
		}

		return turn.text.String(), nil, worker.MarkInterruptedBy(s.context, req.Cancel, ctx.Err())
	}
	if finished && ctx.Err() != nil {
		processError = nil
	}

	if err := turn.writerStreamError(readError); err != nil {
		s.retired = true
		return turn.text.String(), nil, err
	}

	if err := turn.outcome(processError); err != nil {
		s.retired = true
		return turn.text.String(), &turn, err
	}

	// An abrupt EOF can cut a credential in half. Leave unfinished blocks
	// at their last partial projection unless the turn completed.
	turn.thinking.finishMessage()
	s.markPrompted()
	return turn.result.Text, &turn, nil
}

// loginNotRenewed is the error of a rejected login that stays rejected. The
// request is not run again.
func loginNotRenewed(expired bool) error {
	return errors.New("Claude Code authentication failed" + loginDetail(http.StatusUnauthorized, expired) +
		", and renewing the login outside the worker sandbox did not help; " + loginRemedy +
		" or check the configured credentials")
}

func newSessionID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// reportUsage tells the request what Claude Code reported about its usage:
// the totals of its result event, or the completed messages of a request that
// was stopped before one.
func (s *Session) reportUsage(req worker.Request, turn *turnUpdates) {
	usage, reported := turn.usage.report(s.costBase, s.subscription)
	if turn.usage.seenResult && turn.usage.totalCost != nil {
		s.costBase = *turn.usage.totalCost
	}
	if reported && req.ObserveRequestUsage != nil {
		req.ObserveRequestUsage(usage)
	}
}

func (s *Session) markPrompted() {
	s.history = ""
	s.instructions = ""
	s.instructionsNote = ""
	s.resume = true
}

func (s *Session) command(ctx context.Context) *exec.Cmd {
	flag := "--session-id"
	if s.resume {
		flag = "--resume"
	}

	arguments := []string{"--print", "--restricted", "--safe-mode", "--strict-mcp-config"}
	if len(s.launch.githubRead) == 0 {
		arguments = append(arguments, "--disallowedTools", "mcp__*")
	} else {
		arguments = append(arguments, "--allowedTools", githubTool)
	}
	if s.controlled() {
		arguments = append(arguments, "--tools", strings.Join(s.builtinTools(), ","),
			"--permission-mode", s.expectedPermissionMode(), "--permission-prompt-tool", "stdio",
			"--input-format", "stream-json", "--replay-user-messages", "--disable-slash-commands")
	} else {
		arguments = append(arguments, "--tools", strings.Join(readOnlyTools, ","),
			"--permission-mode", "plan", "--permission-prompts", "none")
	}

	arguments = append(arguments, "--no-chrome", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages", "--append-system-prompt", s.charter, "--settings", s.launch.settings, flag, s.id)
	return s.launch.command(ctx, arguments...)
}

const streamRecordLimit = 16 << 20

func (s *Session) readTurn(scanner *bufio.Scanner, turn *turnUpdates) error {
	scanner.Buffer(make([]byte, 64<<10), streamRecordLimit)

	initialized := false
	for scanner.Scan() {
		var event streamEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return errors.New("Claude Code returned an invalid stream event")
		}

		if event.Type == "system" && event.Subtype == "init" {
			tools := slices.Clone(event.Tools)
			slices.Sort(tools)
			if event.SessionID != s.id || event.PermissionMode != "plan" || !slices.Equal(tools, readOnlyTools) || len(event.MCPServers) != 0 {
				return errors.New("Claude Code did not confirm the read-only tool restrictions")
			}

			initialized = true
			if s.ObserveModel != nil && event.Model != "" {
				s.ObserveModel(event.Model)
			}
		}

		if initialized && event.SessionID == s.id {
			turn.observe(event)
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read Claude Code stream: %w", err)
	}

	return nil
}

// readOnlyShellTools are the tools of a read-only worker that may look into
// the dependency caches; Bash runs only what Better Orchestrator runs for it
// (controlStream.readOnlyPermission).
var readOnlyShellTools = []string{"Bash", "Glob", "Grep", "Read"}

// controlled reports whether the session answers Claude Code's permission
// requests over the control stream: a writer, or a read-only worker with the
// Bash tool for the dependency caches or the SDK-hosted GitHub read tool.
func (s *Session) controlled() bool {
	return s.role == worker.Writing || s.launch.readOnlyScope != nil || len(s.launch.githubRead) > 0
}

func (s *Session) expectedTools() []string {
	tools := s.builtinTools()
	if len(s.launch.githubRead) > 0 {
		tools = append(slices.Clone(tools), githubTool)
	}
	return tools
}

func (s *Session) builtinTools() []string {
	if s.role == worker.ReadOnly && s.launch.readOnlyScope == nil {
		return readOnlyTools
	}
	if s.launch.readOnlyScope == nil {
		return writingTools
	}
	return readOnlyShellTools
}

// expectedPermissionMode is acceptEdits for a writer. A read-only worker
// with Bash stays in plan mode: there a bare Bash ask rule prompts for every
// command, also when managed settings turn on the sandbox's
// autoAllowBashIfSandboxed, which skips the rule in the other modes; and
// useAutoModeDuringPlan is off in its settings, so the auto mode classifier
// does not decide in place of the prompt.
func (s *Session) expectedPermissionMode() string {
	if s.role != worker.ReadOnly && s.launch.readOnlyScope == nil {
		return writingPermissionMode
	}
	return "plan"
}

// KeepRecord names the session's transcript, which Claude Code keeps in its
// session storage (CLAUDE_CONFIG_DIR/projects) whatever the service does; the
// service copies nothing. The transcript is found by its file name, the
// session ID. A transcript that is not there is an error that says where it
// was looked for.
func (s *Session) KeepRecord(_ context.Context, _, _ string) (worker.RuntimeRecord, error) {
	record := worker.RuntimeRecord{Kind: worker.RecordTranscript, At: time.Now()}
	name := s.id + ".jsonl"
	matches, _ := filepath.Glob(filepath.Join(s.launch.projects, "*", name))
	if len(matches) == 0 {
		return record, fmt.Errorf("Claude Code's transcript %s is not under %s", name, s.launch.projects)
	}

	record.Path = matches[0]
	return record, nil
}
