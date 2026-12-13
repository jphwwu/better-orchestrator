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

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// subscribedEvents are the Copilot session events initialize asks for: the
// ones measured on December 10, 2026, plus user.message, which ticket 05
// counts as the receipt of a message sent now.
var subscribedEvents = []string{
	"assistant.turn_start", "assistant.idle", "session.idle",
	"model.call_start", "model.call_finished", "session.error",
	"session.usage_checkpoint", "tool.execution_start", "tool.execution_complete",
	"session.warning", "user.message",
}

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
	conn      *connection
	sessionID string
	home      string
	checkout  string
	role      worker.Role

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
}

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
	// record persists the ownership of the session before anything else can
	// fail; nil records nothing.
	record func(string) error
	// resume is the worker's stored session, which the open restores with
	// session/load instead of creating one.
	resume string
}

// open starts Copilot, creates the session and applies its settings. ctx
// bounds the process's life and startup the handshake.
func open(ctx, startup context.Context, options openOptions) (*Session, error) {
	if options.home == "" {
		return nil, errors.New("the Copilot CLI worker has no home directory of its own")
	}
	if err := os.MkdirAll(options.home, 0o700); err != nil {
		return nil, fmt.Errorf("create the Copilot CLI home: %w", err)
	}
	if err := keepModelOnRateLimits(options.home); err != nil {
		return nil, err
	}
	session := &Session{home: options.home, checkout: options.checkout, role: options.role}
	// Two processes must not write one session: the load waits until the
	// worker's previous process, which may have outlived a service, is gone.
	if options.resume != "" && !previousProcessGone(startup, options.home) {
		log.Printf("Copilot CLI home %s: the worker's previous process still runs; session %s is not loaded", options.home, options.resume)
		session.keptSessionID, options.resume = options.resume, ""
		session.note = "Copilot CLI could not restore its earlier session, because the worker's previous Copilot CLI process still ran; " +
			"continuing in a new session with excerpts of the earlier requests."
	}
	conn, err := start(ctx, options.binary, options.checkout, options.home)
	if err != nil {
		return nil, err
	}
	session.conn = conn
	if err := session.initialize(startup, options); err != nil {
		conn.kill()
		return nil, err
	}
	return session, nil
}

// settingsFile holds Copilot's settings in its home (the name is measured,
// with the sandbox policy).
const settingsFile = "settings.json"

// continueOnAutoMode lets Copilot switch to the auto model when it hits a
// rate limit. A worker keeps the model it was started with, so it is always
// off. That it is a boolean at the top of settingsFile is assumed; ticket 09
// checks it against the real CLI.
const continueOnAutoMode = "continueOnAutoMode"

// keepModelOnRateLimits turns continueOnAutoMode off in the settings of
// home before Copilot starts, keeping the other settings. A settings file
// that cannot be read as an object is replaced.
func keepModelOnRateLimits(home string) error {
	path := filepath.Join(home, settingsFile)
	settings := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if json.Unmarshal(data, &settings) != nil || settings == nil {
			log.Printf("Copilot CLI home %s: replacing the unreadable %s", home, settingsFile)
			settings = map[string]any{}
		}
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("read the Copilot CLI settings: %w", err)
	}

	settings[continueOnAutoMode] = false
	data, err = json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the Copilot CLI settings: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write the Copilot CLI settings: %w", err)
	}
	return nil
}

// initialize runs the handshake: initialize, session/new and the config
// options. Each step fails the open with a message when Copilot does not
// answer before startup ends.
func (s *Session) initialize(startup context.Context, options openOptions) error {
	var initialized struct {
		ProtocolVersion int `json:"protocolVersion"`
		AgentInfo       struct {
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	params := object{
		"protocolVersion": 1,
		"clientInfo":      object{"name": "better-orchestrator", "version": buildinfo.Current().Version},
		"clientCapabilities": object{
			"fs": object{"readTextFile": false, "writeTextFile": false}, "terminal": false,
			"_meta": object{"github.com/copilot": object{"interactive": false, "events": subscribedEvents}},
		},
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

	if options.resume != "" {
		loaded, ok, err := s.load(startup, options.resume)
		if err != nil {
			return err
		}
		if ok {
			return s.applySettings(startup, loaded.sessionConfig, options.model, options.effort)
		}
	}

	var created newSession
	if err := s.conn.call(startup, "session/new", object{"cwd": s.checkout, "mcpServers": []any{}}, &created, s.ignore); err != nil {
		return s.startupError("session/new", startup, err)
	}
	if created.SessionID == "" {
		return errors.New("the Copilot CLI created no ACP session")
	}
	s.sessionID = created.SessionID
	if options.record != nil {
		if err := options.record(s.sessionID); err != nil {
			return fmt.Errorf("record the Copilot CLI session: %w", err)
		}
	}
	for _, model := range created.Models.AvailableModels {
		s.catalog = append(s.catalog, model.ModelID)
	}

	return s.applySettings(startup, created.sessionConfig, options.model, options.effort)
}

// load restores the worker's stored session with session/load. What Copilot
// replays before its answer is the earlier conversation and enters no
// request. A session Copilot reports as not found is gone; after any other
// refusal it may still exist and stays the worker's (keptSessionID). Either
// way the open continues with a new session; only a startup that ended or
// a process that exited fails it.
func (s *Session) load(startup context.Context, id string) (newSession, bool, error) {
	var loaded newSession
	err := s.conn.call(startup, "session/load", object{"sessionId": id, "cwd": s.checkout, "mcpServers": []any{}}, &loaded, s.ignore)
	var refused *rpcError
	switch {
	case errors.As(err, &refused):
		log.Printf("Copilot CLI could not load session %s: %v", id, err)
		s.note = "Copilot CLI could not restore its earlier session (" + refused.Message + "); " +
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
		return fmt.Errorf("the Copilot CLI did not answer %s in time; check that it is installed, signed in and needs no keychain dialog", step)
	case errors.Is(err, errDisconnected):
		return fmt.Errorf("the Copilot CLI ended before it answered %s (%s); check that it is installed and signed in", step, s.conn.exitReasonAfterExit())
	default:
		return fmt.Errorf("the Copilot CLI refused %s: %w", step, err)
	}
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
	return fmt.Errorf("the Copilot CLI has no model %q; its catalog: %s", model, strings.Join(s.catalog, ", "))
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
	if event.Method != "" && len(event.ID) != 0 {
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

// WaitForWork drops what Copilot sends between requests until work comes.
func (s *Session) WaitForWork(wake <-chan struct{}) bool {
	for {
		select {
		case <-wake:
			return s.Reusable()
		case event, ok := <-s.conn.messages:
			if !ok {
				return false
			}
			s.ignore(event)
		}
	}
}

// StopBackgroundTerminals ends a process that a stopped turn left spent.
// Copilot waits for its background shells before it answers a prompt, so a
// running process has none left.
func (s *Session) StopBackgroundTerminals() error {
	if !s.Reusable() {
		s.conn.kill()
	}
	return nil
}

// Close ends the process group. The home stays for the worker's next
// session and its records; DeleteStoredSessions removes it.
func (s *Session) Close() { s.conn.kill() }

// DeleteStoredSessions removes the worker's home, which holds every session
// the worker owns; nothing remains when it is gone.
func (s *Session) DeleteStoredSessions(_ context.Context, ids []string) []string {
	s.conn.kill()
	return removeHome(s.home, ids)
}

// removeHome deletes a worker's Copilot home and returns the IDs that stay
// owned: all of them when the home could not be removed.
func removeHome(home string, ids []string) []string {
	if home == "" {
		return ids
	}
	if err := os.RemoveAll(home); err != nil {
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
