package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// subscribedEvents are the Copilot session events initialize asks for: the
// ones measured on December 10, 2026, plus user.message, which ticket 05
// counts as the receipt of a message sent now.
var subscribedEvents = []string{
	"assistant.turn_start", "assistant.idle", "session.idle",
	"model.call_start", "model.call_finished", "session.error",
	"session.usage_checkpoint", "tool.execution_start", "tool.execution_complete",
	"session.warning", "user.message", mcpStatusEvent,
}

// mcpStatusEvent reports the connection of an MCP server. The one of the Git
// tool arrives before the answer to session/new (measured).
const mcpStatusEvent = "session.mcp_server_status_changed"

// The config options a session sets before its first prompt.
const (
	modelOption    = "model"
	effortOption   = "reasoning_effort"
	allowAllOption = "allow_all"
	modeOption     = "mode"
	// allowAllOff makes Copilot ask for every write and every command it
	// does not consider read-only.
	allowAllOff = "off"
	// agentModeSuffix ends the value of the agent mode; plan and autopilot
	// are the others.
	agentModeSuffix = "#agent"
)

// AutoModel lets Copilot pick the model of each request; the model it took
// shows in model.call_start.
const AutoModel = "auto"

// Session is one worker's Copilot process and ACP session.
type Session struct {
	conn        *connection
	sessionID   string
	home        string
	checkout    string
	role        worker.Role
	maxCredits  int
	creditMeter creditMeter
	// reportedUsage is the usage of the process's last prompt answer.
	reportedUsage promptUsage
	imported      importedMCP
	release       string
	// receiveMu lets Close handle buffered idle events after the active
	// turn or idle wait has handed back the connection's reader.
	receiveMu sync.Mutex

	projectOnly    bool
	unlistedServer bool
	// policy is the file access of the sandbox the session's commands run in.
	policy filesystemPolicy
	// askedCommands are the tool call IDs of the commands Copilot asked a
	// permission for (permission).
	askedCommands map[string]bool

	// git is what a writer's Git commands may touch, and gitTool the MCP
	// server Copilot hands them to. A read-only session has neither.
	git     sandbox.GitMetadata
	gitTool *gitTool
	// gitToolStatus is Copilot's connection to it during the open, by the
	// session it was reported for.
	gitToolStatus map[string]gitToolStatus
	mcpStatus     mcpStatuses

	// model and effort are what the session confirmed; catalog is its model
	// list.
	model   string
	effort  string
	catalog []string

	// prefix is the charter and the history excerpts that the first prompt
	// of the session carries; it is dropped once a prompt was sent.
	prefix string

	// resumed is set when the session is the worker's stored one, restored
	// with session/load. keptSessionID is the stored session a load that
	// failed for another reason than "not found" left in place: it stays the
	// worker's for a later restart. note says what the open did instead of
	// what the request expected; the next request reports it once.
	resumed       bool
	keptSessionID string
	note          string

	// restores is set when the service ended a process that still ran, after
	// a canceled or failed request, a turn of its own or a close
	// (RestoresAfterStop).
	restores bool
}

// gitToolStatus is a connection state of the Git tool and why it failed.
type gitToolStatus struct{ status, failure string }

// sessionConfig is the configOptions part of a session/new answer and of a
// set_config_option answer.
type sessionConfig struct {
	ConfigOptions []configOption `json:"configOptions"`
}

type configOption struct {
	ID           string `json:"id"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
	} `json:"options"`
}

func (c sessionConfig) current(id string) string {
	for _, option := range c.ConfigOptions {
		if option.ID == id {
			return option.CurrentValue
		}
	}
	return ""
}

func (c sessionConfig) values(id string) []string {
	var values []string
	for _, option := range c.ConfigOptions {
		if option.ID != id {
			continue
		}
		for _, value := range option.Options {
			values = append(values, value.Value)
		}
	}
	return values
}

// newSession is the answer of session/new, and of session/load without the
// sessionId.
type newSession struct {
	SessionID string `json:"sessionId"`
	Models    struct {
		AvailableModels []struct {
			ModelID string `json:"modelId"`
		} `json:"availableModels"`
	} `json:"models"`
	sessionConfig
}

// openOptions are the inputs of one open.
type openOptions struct {
	binary, home, checkout string
	model, effort          string
	role                   worker.Role
	noQuestions            bool
	// access is what the sandbox policy opens and closes besides the
	// checkout.
	access              sandboxAccess
	configurationSource string
	configuration       worker.StartAccess
	// record persists the ownership of the session before anything else can
	// fail; nil records nothing.
	record func(string) error
	// resume is the worker's stored session, which the open restores with
	// session/load instead of creating one.
	resume           string
	creditsBySession map[string]worker.SessionCredits
	maxCredits       int
	// owner is where a writer's start attempt saves its record
	// (worker.Descriptor.OwnerDirectory); empty makes none.
	owner string
	// measuringProjectRelease is Backend's.
	measuringProjectRelease string
}

func (options openOptions) fileToolsOnly(release string) bool {
	return release == "1.0.129" && options.role == worker.ReadOnly && options.noQuestions &&
		!importsConfiguration(options.configuration)
}

// open starts Copilot in the worker's sandbox, creates or loads the session,
// checks that the sandbox holds and applies its settings, so every session
// passes here before its first prompt: a worker's new and restored ones and
// the throwaway ones. ctx bounds the process's life and startup the
// handshake.
func open(ctx, startup context.Context, options openOptions) (*Session, error) {
	if options.home == "" {
		return nil, errors.New("the Copilot CLI worker has no home directory of its own")
	}
	if err := checkConfigurationHome(options.configurationSource, options.home); err != nil {
		return nil, err
	}
	created, err := prepareHome(options.home, options.access.stateDirectories)
	if err != nil {
		return nil, err
	}
	session, err := openInHome(ctx, startup, options)
	if err != nil && created {
		// No session is on record yet that would remove the home later.
		if removeErr := removeCopilotHome(options.home); removeErr != nil {
			log.Printf("remove the home of a Copilot CLI worker that did not start: %v", removeErr)
		}
	}
	return session, err
}

// openInHome is open once the home exists.
func openInHome(ctx, startup context.Context, options openOptions) (*Session, error) {
	// Nothing may write in the home while its files are checked and written,
	// and two processes must not write one session. The previous process may
	// have outlived a service, and its commands the process.
	if err := endPreviousProcess(startup, options.home); err != nil {
		return nil, err
	}
	temporary, err := newTemporaryDirectory()
	if err != nil {
		return nil, err
	}
	return openWithTemporaryDirectory(ctx, startup, options, temporary)
}

// openWithTemporaryDirectory is openInHome once the process's temporary
// directory exists. From the launch on the directory belongs to the connection
// (start).
func openWithTemporaryDirectory(ctx, startup context.Context, options openOptions, temporary temporaryDirectory) (*Session, error) {
	launched := false
	defer func() {
		if !launched {
			temporary.remove()
		}
	}()
	imported, err := prepareConfiguration(options.configurationSource, options.configuration, mcpImportPaths{
		home: options.home, checkout: options.checkout, temporary: temporary.dir.Path(), writesCheckout: options.role == worker.Writing,
	})
	if err != nil {
		return nil, err
	}
	// The policy opens the bundled skills of the release that will run, so
	// the release is read before the policy is written.
	release, err := installedRelease(startup, options.binary)
	if err != nil {
		return nil, err
	}
	if options.configuration.ProjectOnly {
		if options.measuringProjectRelease == "" || release != options.measuringProjectRelease {
			if err := checkProjectRelease(release); err != nil {
				return nil, err
			}
		}
		if err := checkProjectHome(options.home); err != nil {
			return nil, err
		}
		if err := checkProjectInstructions(options.checkout); err != nil {
			return nil, err
		}
	}
	inputs, err := gatherPolicyInputs(options.home, temporary, options.checkout, options.role, options.access, release)
	if err != nil {
		return nil, err
	}
	inputs.privateMCP = imported.protectPaths(inputs.home)
	if imported.SkillFiles {
		inputs.importedSkills = filepath.Join(inputs.home, skillsDirectory)
	}
	policy, err := sandboxPolicy(inputs)
	if err != nil {
		return nil, err
	}
	if err := writeSettings(options.home, policy); err != nil {
		return nil, err
	}
	// Copilot's report names the directory and the home as it was given them,
	// so it gets the resolved ones the policy has.
	environment := workerEnvironment(inputs.home, inputs.files, inputs.environment)
	imported.credentials = append(imported.credentials, redact.Environment(environment)...)
	session := &Session{
		home: options.home, checkout: inputs.checkout, role: options.role, maxCredits: options.maxCredits,
		projectOnly: options.configuration.ProjectOnly, policy: policy.UserPolicy.Filesystem, askedCommands: map[string]bool{},
	}
	if options.role == worker.Writing {
		if err := session.offerGitTool(options.access, temporary.dir); err != nil {
			return nil, err
		}
	}
	if session.gitTool != nil {
		imported.credentials = append(imported.credentials, session.gitTool.Token)
	}
	imported.filter = redact.New(imported.credentials)
	session.imported = imported
	args := arguments(options.role, imported)
	if options.maxCredits > 0 {
		args = append(args, fmt.Sprintf("--max-ai-credits=%d", options.maxCredits))
	}
	// Only the isolated, noninteractive reader needs no question tool,
	// imported skills, MCP tools or Git broker. The service still checks
	// permissions independently of what the CLI advertises to the model.
	if options.fileToolsOnly(release) {
		args = append(args, "--available-tools", "view", "grep", "glob")
	}
	launched = true
	conn, err := start(ctx, launch{
		binary: options.binary, arguments: args, directory: inputs.checkout, home: options.home, temporary: temporary.root,
		environment: environment, gitRuns: session.gitTool.stillRuns,
		owner: options.owner,
	})
	if err != nil {
		session.gitTool.close()
		return nil, err
	}
	session.conn = conn
	if session.gitTool != nil {
		// One server belongs to one process.
		go func() { <-conn.exited; session.gitTool.close() }()
	}
	if err := session.initialize(startup, options, inputs); err != nil || session.unlistedServer {
		conn.kill()
		if session.unlistedServer {
			return nil, errors.New("project_only: Copilot reported an unlisted MCP server; use a clean installation and start a new worker")
		}
		return nil, imported.redactError(err)
	}
	return session, nil
}

// offerGitTool starts the Git tool of a writer's session, for its branch in
// the recorded worktree. messages is where the worker's commands write commit
// messages.
func (s *Session) offerGitTool(access sandboxAccess, messages sandbox.PrivateDir) error {
	git, err := sandbox.WorktreeMetadata(s.checkout, access.commonGitDir, access.gitDir, access.branch)
	if err != nil {
		return fmt.Errorf("the Git tool of the Copilot CLI worker cannot use its worktree: %w", err)
	}
	git.GitWritePolicy = sandbox.GitWritePolicy{MergeBase: access.mergeBase, MessageTemp: messages, KeepAgentSettings: true}
	git.NoCommit = access.noCommit
	s.git = git
	if s.gitTool, err = startGitTool(s.runGit); err != nil {
		return fmt.Errorf("start the Git tool of the Copilot CLI worker: %w", err)
	}
	return nil
}

// initialize runs the handshake: initialize, session/new or session/load, the
// check of the sandbox and the config options. Each step fails the open with
// a message when Copilot does not answer before startup ends.
func (s *Session) initialize(startup context.Context, options openOptions, inputs policyInputs) error {
	var initialized struct {
		ProtocolVersion int `json:"protocolVersion"`
		AgentInfo       struct {
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	capabilities := object{
		"fs": object{"readTextFile": false, "writeTextFile": false}, "terminal": false,
		"_meta": object{"github.com/copilot": object{"interactive": false, "events": subscribedEvents}},
	}
	if !options.noQuestions {
		capabilities["elicitation"] = object{"form": object{}}
	}
	params := object{
		"protocolVersion":    1,
		"clientInfo":         object{"name": "better-orchestrator", "version": buildinfo.Current().Version},
		"clientCapabilities": capabilities,
	}
	if err := s.conn.call(startup, "initialize", params, &initialized, s.ignore); err != nil {
		return s.startupError("initialize", startup, err)
	}
	if initialized.ProtocolVersion != 1 {
		return fmt.Errorf("the Copilot CLI speaks ACP version %d, not 1", initialized.ProtocolVersion)
	}
	if err := checkRelease("initialize", initialized.AgentInfo.Version); err != nil {
		return err
	}
	if initialized.AgentInfo.Version != inputs.release {
		return fmt.Errorf("initialize reports Copilot CLI %s, but %s --version named %s; the sandbox policy was written for %s", initialized.AgentInfo.Version, options.binary, inputs.release, inputs.release)
	}
	s.release = inputs.release

	if options.resume != "" {
		loaded, ok, err := s.load(startup, options.resume)
		if err != nil {
			return err
		}
		if ok {
			s.creditMeter.load(options.creditsBySession[s.sessionID])
			return s.finishSessionOpen(startup, options, inputs, loaded.sessionConfig)
		}
	}

	var created newSession
	if err := s.conn.call(startup, "session/new", object{"cwd": s.checkout, "mcpServers": s.gitTool.mcpServers()}, &created, s.opening); err != nil {
		return s.startupError("session/new", startup, err)
	}
	if created.SessionID == "" {
		return errors.New("the Copilot CLI created no ACP session")
	}
	s.sessionID = created.SessionID
	s.creditMeter.state = worker.FreshSessionCredits()
	if options.record != nil {
		if err := options.record(s.sessionID); err != nil {
			return fmt.Errorf("record the Copilot CLI session: %w", err)
		}
	}
	for _, model := range created.Models.AvailableModels {
		s.catalog = append(s.catalog, model.ModelID)
	}

	return s.finishSessionOpen(startup, options, inputs, created.sessionConfig)
}

func (s *Session) finishSessionOpen(startup context.Context, options openOptions, inputs policyInputs, config sessionConfig) error {
	if err := s.awaitGitTool(startup); err != nil {
		return err
	}
	s.awaitImportedMCP(startup)
	if err := startup.Err(); err != nil {
		return err
	}
	if s.projectOnly {
		// Verify the final settings, including a restored session's agent mode.
		if err := s.applySettings(startup, config, options.model, options.effort); err != nil {
			return err
		}
		if err := s.verifySandbox(startup, inputs); err != nil {
			return fmt.Errorf("project_only: %w; use a separate account with only the required files", err)
		}
		return nil
	}
	if err := s.verifySandbox(startup, inputs); err != nil {
		return err
	}
	return s.applySettings(startup, config, options.model, options.effort)
}

// opening takes messages that can arrive before session/new names the session.
func (s *Session) opening(event message) { s.ignore(event) }

// awaitGitTool waits until Copilot connected to a writer's Git tool. Copilot
// opens the session and runs prompts also without it (measured), and the
// worker could then not commit.
func (s *Session) awaitGitTool(startup context.Context) error {
	// Copilot can announce connections before session/new or session/load
	// answers. Only now can we verify which session they belong to.
	if s.projectOnly {
		for id := range s.gitToolStatus {
			if id != s.sessionID {
				return errors.New("project_only: Copilot reported an unlisted MCP server for another session; start a new isolated worker")
			}
		}
	}
	for s.gitTool != nil {
		switch reported := s.gitToolStatus[s.sessionID]; reported.status {
		case "connected":
			return nil
		case "", "pending":
		default:
			detail := reported.status
			if reported.failure != "" {
				detail += ": " + reported.failure
			}
			return fmt.Errorf("the Copilot CLI did not connect to Better Orchestrator's Git tool (%s), so the worker could not commit", detail)
		}
		select {
		case <-startup.Done():
			return fmt.Errorf("the Copilot CLI did not connect to Better Orchestrator's Git tool in time, so the worker could not commit: %w", startup.Err())
		case event, ok := <-s.conn.messages:
			if !ok {
				return s.startupError("the connection to the Git tool", startup, errDisconnected)
			}
			s.opening(event)
		}
	}
	return nil
}

// load restores the worker's stored session with session/load. What Copilot
// replays before its answer is the earlier conversation and enters no
// request. A session Copilot reports as not found is gone; after any other
// refusal it may still exist and stays the worker's (keptSessionID). Either
// way the open continues with a new session; only a startup that ended or
// a process that exited fails it.
func (s *Session) load(startup context.Context, id string) (newSession, bool, error) {
	var loaded newSession
	err := s.conn.call(startup, "session/load", object{"sessionId": id, "cwd": s.checkout, "mcpServers": s.gitTool.mcpServers()}, &loaded, s.opening)
	var refused *rpcError
	switch {
	case errors.As(err, &refused):
		log.Printf("Copilot CLI could not load session %s: %v", id, s.imported.redactError(err))
		s.note = "Copilot CLI could not restore its earlier session (" + s.imported.diagnostic(refused.Message) + "); " +
			"continuing in a new session with excerpts of the earlier requests."
		if !storedSessionMissing(refused) {
			s.keptSessionID = id
		}
		return newSession{}, false, nil
	case err != nil:
		return newSession{}, false, s.startupError("session/load", startup, err)
	}

	s.sessionID, s.resumed = id, true
	for _, model := range loaded.Models.AvailableModels {
		s.catalog = append(s.catalog, model.ModelID)
	}
	return loaded, true, nil
}

// storedSessionMissing tells a session Copilot no longer has from any other
// load failure. Assumed until ticket 09 measures it: ACP reserves -32002
// for a missing resource, and the message names the session as not found.
func storedSessionMissing(failure *rpcError) bool {
	return failure.Code == -32002 || strings.Contains(strings.ToLower(failure.Message), "not found")
}

// startupError names the step that failed or did not answer in time.
func (s *Session) startupError(step string, startup context.Context, err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || startup.Err() != nil && errors.Is(err, startup.Err()):
		return fmt.Errorf("the Copilot CLI did not answer %s in time; check that it is installed, signed in, reaches GitHub and needs no keychain dialog", step)
	case errors.Is(err, errDisconnected):
		return fmt.Errorf("the Copilot CLI ended before it answered %s (%s); check that it is installed and signed in", step, s.conn.exitReasonAfterExit())
	case isSignedOut(err):
		return fmt.Errorf("the Copilot CLI is not signed in, or its login has expired: run copilot login, then send the task again to this worker (%w)", err)
	default:
		return fmt.Errorf("the Copilot CLI refused %s: %w", step, err)
	}
}

// isSignedOut reports Copilot's refusal of a session without a usable login
// (measured with 1.0.129: "Authentication required", ACP code -32000).
func isSignedOut(err error) bool {
	var refused *rpcError
	return errors.As(err, &refused) && strings.HasPrefix(refused.Message, "Authentication required")
}

// exitReasonAfterExit waits briefly for the process to be reaped and says how
// it ended.
func (c *connection) exitReasonAfterExit() string {
	<-c.exited
	return c.exitReason()
}

// applySettings sets model, effort, allow_all off and the agent mode, and
// checks them in the configuration Copilot returns. A model outside the
// session's catalog is refused with the catalog. Without a requested model
// the session's own model is set explicitly, so a saved default never
// decides silently.
func (s *Session) applySettings(ctx context.Context, config sessionConfig, model, effort string) error {
	if model == "" {
		model = config.current(modelOption)
	}
	if model == "" {
		model = AutoModel
	}
	if len(s.catalog) != 0 && !slices.Contains(s.catalog, model) {
		return s.unknownModel(model)
	}

	confirmed, err := s.setOption(ctx, modelOption, model)
	if err != nil {
		var refused *rpcError
		if errors.As(err, &refused) {
			return fmt.Errorf("the Copilot CLI refused model %q: %s; its catalog: %s", model, refused.Message, strings.Join(s.catalog, ", "))
		}
		return err
	}
	if effort != "" {
		offered := confirmed.values(effortOption)
		if !slices.Contains(offered, effort) {
			return fmt.Errorf("unsupported reasoning effort %q for Copilot model %s; choose one of: %s", effort, model, strings.Join(offered, ", "))
		}
		if confirmed, err = s.setOption(ctx, effortOption, effort); err != nil {
			return err
		}
	}
	if confirmed, err = s.setOption(ctx, allowAllOption, allowAllOff); err != nil {
		return err
	}
	mode := ""
	for _, value := range confirmed.values(modeOption) {
		if strings.HasSuffix(value, agentModeSuffix) {
			mode = value
		}
	}
	if mode == "" {
		return errors.New("the Copilot CLI offers no agent mode for the session")
	}
	if confirmed, err = s.setOption(ctx, modeOption, mode); err != nil {
		return err
	}

	switch {
	case confirmed.current(modelOption) != model:
		return fmt.Errorf("the Copilot CLI reports model %q instead of %q", confirmed.current(modelOption), model)
	case effort != "" && confirmed.current(effortOption) != effort:
		return fmt.Errorf("the Copilot CLI reports reasoning effort %q instead of %q", confirmed.current(effortOption), effort)
	case confirmed.current(allowAllOption) != allowAllOff:
		return fmt.Errorf("the Copilot CLI reports allow_all %q; a worker runs only with allow_all off", confirmed.current(allowAllOption))
	case !strings.HasSuffix(confirmed.current(modeOption), agentModeSuffix):
		return fmt.Errorf("the Copilot CLI reports mode %q; a worker runs only in the agent mode", confirmed.current(modeOption))
	}
	s.model, s.effort = model, confirmed.current(effortOption)
	return nil
}

// unknownModel refuses a model the session's catalog does not have.
func (s *Session) unknownModel(model string) error {
	hint := ""
	if matches := worker.FamilyModels(model, s.catalog); len(matches) > 0 {
		hint = fmt.Sprintf("; %q is a model family, and only Codex resolves a family: use a full ID such as %s", model, strings.Join(matches, ", "))
	}
	return fmt.Errorf("the Copilot CLI has no model %q%s; its catalog: %s", model, hint, strings.Join(s.catalog, ", "))
}

// setOption sets one config option and returns the configuration Copilot
// reports afterwards.
func (s *Session) setOption(ctx context.Context, id, value string) (sessionConfig, error) {
	var confirmed sessionConfig
	params := object{"sessionId": s.sessionID, "configId": id, "value": value}
	if err := s.conn.call(ctx, "session/set_config_option", params, &confirmed, s.ignore); err != nil {
		var refused *rpcError
		if errors.As(err, &refused) {
			return sessionConfig{}, err
		}
		return sessionConfig{}, s.startupError("set_config_option "+id, ctx, err)
	}
	return confirmed, nil
}

// ignore handles a message outside a turn: notifications such as the slash
// commands or a skill warning before the first prompt are dropped, and a
// request is refused.
func (s *Session) ignore(event message) {
	s.captureMCPStatus(event)
	if event.Method != "" && len(event.ID) != 0 {
		if event.Method == "elicitation/create" {
			_ = s.conn.answer(event.ID, object{"action": "decline"})
			return
		}
		_ = s.conn.refuse(event.ID, -32601, "unsupported client operation")
	}
}

// ID is the Copilot session ID, the stored session the worker owns.
func (s *Session) ID() string { return s.sessionID }

// Model is the model the session confirmed.
func (s *Session) Model() string { return s.model }

// Reusable reports whether the process still runs.
func (s *Session) Reusable() bool { return s.conn.running() }

// RetainSpentSession lets Run report why it replaced the previous process.
func (*Session) RetainSpentSession() bool { return true }

// WaitForWork handles late checkpoints and drops other idle traffic. A
// model call there belongs to no request: it costs credits and can run
// commands nobody asked for, so it ends the process, and the next request
// restores the session.
func (s *Session) WaitForWork(wake <-chan struct{}) bool {
	s.receiveMu.Lock()
	defer s.receiveMu.Unlock()
	for {
		select {
		case <-wake:
			return s.Reusable()
		case event, ok := <-s.conn.messages:
			if !ok {
				return false
			}
			if s.handleIdle(event) {
				s.stopWorking()
			}
		}
	}
}

// stopWorking ends a Copilot that works although no request runs. The session
// itself is fine, so the next request restores it. Whoever reads the messages
// goes on until they end.
func (s *Session) stopWorking() {
	if !s.conn.running() {
		return
	}
	log.Printf("Copilot CLI session %s works without a request; ending its process", s.sessionID)
	s.restores = true
	s.conn.endProcessGroup()
}

// endProcess ends the process and takes what it still sent, such as the last
// credits. The caller holds receiveMu.
func (s *Session) endProcess() {
	s.conn.endProcessGroup()
	for event := range s.conn.messages {
		s.handleIdle(event)
	}
	_ = s.retryExhaustionWrite()
	<-s.conn.exited
}

// EndWorkerProcesses ends every command of a writer that still runs, and
// reports what may still change the worktree: a command it could not end or a
// command of the Git tool that outlived its request. Copilot stays.
func (s *Session) EndWorkerProcesses() error {
	if s.role != worker.Writing {
		return nil
	}
	err := s.endCommands()
	if s.gitTool.stillRuns() && !errors.Is(err, errGitRuns) {
		err = errors.Join(err, errGitRuns)
	}
	return err
}

// endCommands ends every command Copilot started. When Copilot is gone too, it
// waits for the cleanup of the process and repeats one that failed.
func (s *Session) endCommands() error {
	if s.conn.running() {
		err := endCommands(s.conn.commands)
		if err == nil || s.conn.running() {
			return err
		}
		// Copilot exited meanwhile, and its directory may be gone.
	}
	s.Close()
	return s.conn.finish()
}

// HoldsWorktree makes the service wait for EndWorkerProcesses before anything
// else happens in the worktree.
func (*Session) HoldsWorktree() {}

// RestoresAfterStop reports that the service ended a process whose session is
// fine, so the next request loads it. Without a prompt Copilot took, there is
// nothing to load.
func (s *Session) RestoresAfterStop() bool { return s.restores && s.prefix == "" }

// StopBackgroundTerminals ends a process that a stopped turn left spent. One
// that still runs was canceled before its first prompt, so it has no background
// command.
func (s *Session) StopBackgroundTerminals() error {
	if !s.Reusable() {
		s.Close()
	}
	return nil
}

// Close ends the process group. The home stays for the worker's next
// session and its records; DeleteStoredSessions removes it.
func (s *Session) Close() {
	running := s.conn.running()
	s.conn.endProcessGroup()
	s.receiveMu.Lock()
	defer s.receiveMu.Unlock()
	s.restores = s.restores || running
	s.endProcess()
}

// DeleteStoredSessions removes the worker's home, which holds every session
// the worker owns; nothing remains when it is gone.
func (s *Session) DeleteStoredSessions(ctx context.Context, ids []string) []string {
	s.Close()
	return removeHome(ctx, s.home, ids)
}

// removeHome deletes a worker's Copilot home once no Copilot of it runs, and
// returns the IDs that stay owned: all of them when the home could not be
// removed, so a later start tries again.
func removeHome(ctx context.Context, home string, ids []string) []string {
	if home == "" {
		return ids
	}
	// With a link in place of the directory of the homes, home is not the
	// worker's.
	var err error
	if info, missing := os.Lstat(filepath.Dir(home)); missing == nil && !info.IsDir() {
		err = fmt.Errorf("%s is not a directory", filepath.Dir(home))
	}
	if err == nil {
		err = endPreviousProcess(ctx, home)
	}
	if err == nil {
		err = removeCopilotHome(home)
	}
	if err != nil {
		log.Printf("Copilot CLI home %s stays: %v", home, err)
		return ids
	}
	return nil
}

// binary is the Copilot CLI every part of the runtime runs.
func binary() (string, error) {
	path, err := copilotquota.Binary()
	if err != nil {
		return "", fmt.Errorf("the Copilot CLI is not installed or not found (set %s if it lives elsewhere): %w", copilotquota.BinaryEnv, err)
	}
	return path, nil
}

// decode reads params into value and reports whether it worked.
func decode(raw json.RawMessage, value any) bool {
	return json.Unmarshal(raw, value) == nil
}
