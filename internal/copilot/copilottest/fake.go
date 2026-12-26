// Package copilottest is a fake Copilot CLI for tests: an ACP server that
// replays the messages measured with Copilot CLI 1.0.124-3 on December 10
// and 1.0.125 on December 14, 2026, and the
// headless sign-in question of internal/copilotquota. A test binary becomes
// the fake when its TestMain calls RunIfRequested and the test points
// BETTER_ORCHESTRATOR_COPILOT at it with Install. It never runs, reads or writes a real Copilot CLI or
// ~/.copilot: everything it writes goes into the COPILOT_HOME it was given.
//
// Fixtures marked "assumed" below have no measured transcript; ticket 09
// checks them against the real CLI.
package copilottest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Variables of the fake. A test sets them with Set: the backend passes only
// the variables on it knows, so Install's wrapper script brings these.
const (
	// EnableVariable makes a test binary act as the fake (RunIfRequested).
	EnableVariable = "BO_FAKE_COPILOT"
	// LogVariable names a file the fake appends one JSON line to per
	// message it receives, and one line with its arguments, home and the
	// home's settings.json and the names of its variables per start
	// ({"args":[...],"home":"...","settings":"...","variables":[...]}).
	LogVariable = "BO_FAKE_COPILOT_LOG"
	// ScenarioVariable holds comma-separated scenario flags (the
	// constants below).
	ScenarioVariable = "BO_FAKE_COPILOT_SCENARIO"
	// VersionVariable replaces the release copilot --version prints, and
	// AgentVersionVariable the one initialize reports.
	VersionVariable      = "BO_FAKE_COPILOT_VERSION"
	AgentVersionVariable = "BO_FAKE_COPILOT_AGENT_VERSION"
	// ChildVariable names a file the fake writes the PID of a child process
	// into, which it starts in its own process group and leaves running.
	ChildVariable = "BO_FAKE_COPILOT_CHILD"
)

// Scenario flags.
const (
	// SilentInitialize, SilentSessionNew and SilentConfig never answer
	// that step.
	SilentInitialize = "silent-initialize"
	SilentSessionNew = "silent-session-new"
	SilentConfig     = "silent-config"
	// AllowAllOn answers set_config_option allow_all with allow_all on.
	AllowAllOn = "allow-all-on"
	// SignedInByToken answers the sign-in question with an account only if a
	// token variable reaches the process.
	SignedInByToken = "signed-in-by-token"
	// NotSignedIn answers the headless sign-in question with no account
	// (assumed shape: authInfo null).
	NotSignedIn = "not-signed-in"
	// RefuseEveryModel refuses every model in set_config_option, as Copilot
	// does on the owner's Mac (assumed: the same error as for an unknown
	// model).
	RefuseEveryModel = "refuse-every-model"

	// The scenarios below shape WaitTask's turn and session/load. Measured
	// are only the folding of a second session/prompt into the running
	// turn and the answer to session/cancel; the rest, timings included,
	// is assumed.

	// EndTurnFirst ends a turn that took messages sent now with the last
	// prompt's end_turn first and the earlier prompts' cancelled after it
	// (the order is assumed either way; ticket 09 measures it).
	EndTurnFirst = "end-turn-first"
	// TakeLate answers the running prompt with end_turn before it takes a
	// message sent now, which then runs as a turn of its own (the race the
	// review of December 11, 2026 describes).
	TakeLate = "take-late"
	// LateUserMessage reports a message sent now as user.message only
	// after LateUserMessageDelay.
	LateUserMessage = "late-user-message"
	// ExitOnMessage exits when a message sent now arrives, before its
	// user.message; ExitAfterMessage exits right after its user.message.
	ExitOnMessage    = "exit-on-message"
	ExitAfterMessage = "exit-after-message"
	// SlowCancel answers session/cancel only after CancelDelay and sends a
	// late tool update of the canceled turn first.
	SlowCancel = "slow-cancel"
	// PermissionAfterCancel asks for a permission after session/cancel and
	// waits for its answer before it answers the canceled prompt.
	PermissionAfterCancel = "permission-after-cancel"
	// ElicitationAfterCancel sends an elicitation/create after
	// session/cancel and waits for its answer before it answers the
	// canceled prompt (the shape of the form is assumed).
	ElicitationAfterCancel = "elicitation-after-cancel"
	// SaveAfterCancel saves the end of the canceled turn SaveDelay after the
	// answer to session/cancel, as a "saved" line in the log (measured with a
	// background command). Then it ends the step late-tool, and one of a turn
	// of its own, own-tool (assumed).
	SaveAfterCancel = "save-after-cancel"
	// OwnTurnGoesOn makes a turn of Copilot's own run a command, OwnTurnDelay
	// after its model call started, as an "own_command" line in the log.
	OwnTurnGoesOn = "own-turn-goes-on"
	// IgnoreCancel never answers session/cancel.
	IgnoreCancel = "ignore-cancel"
	// CloseOutputAfterCancel answers session/cancel, then closes its
	// standard output and keeps running.
	CloseOutputAfterCancel = "close-output-after-cancel"
	// StopReading stops reading standard input once the agent mode is set,
	// so the next large message fills the pipe.
	StopReading = "stop-reading"
	// IgnoreEOF keeps the process running when its standard input ends.
	IgnoreEOF = "ignore-eof"
	// LoadNotFound answers session/load as for a session Copilot does not
	// have, and LoadFails with another error (both shapes assumed: ticket
	// 09 checks them).
	LoadNotFound = "load-not-found"
	LoadFails    = "load-fails"

	// IgnoreSettings drops settings.json as Copilot does with one it cannot
	// use: the sandbox runs under its defaults and no message says so
	// (measured).
	IgnoreSettings = "ignore-settings"
	// WidenedPolicy reports WidenedPath as readable next to the policy.
	WidenedPolicy = "widened-policy"
	// The Policy scenarios answer PolicyCommand with the right report, but
	// as only a model call could (see answerPolicy).
	PolicyFromModel      = "policy-from-model"
	PolicyWithTool       = "policy-with-tool"
	PolicyWithPermission = "policy-with-permission"
	PolicyWithUsage      = "policy-with-usage"
	PolicyWithError      = "policy-with-error"
	PolicyCutShort       = "policy-cut-short"
	PolicyWithTokens     = "policy-with-tokens"
	PolicyWithImage      = "policy-with-image"
	// PolicyInChunks is harmless: a message before the report, whose first
	// line arrives in two parts (assumed).
	PolicyInChunks = "policy-in-chunks"
)

// WidenedPath is the path WidenedPolicy adds.
const WidenedPath = "/Users/Shared"

// Timings of the assumed scenarios.
const (
	LateUserMessageDelay = time.Second
	CancelDelay          = 300 * time.Millisecond
	SaveDelay            = 100 * time.Millisecond
	OwnTurnDelay         = 200 * time.Millisecond
)

// Tasks the fake reacts to; a prompt ends with the task.
const (
	// RunTestsTask asks for permission to run `go test ./...` (measured
	// shape of session/request_permission).
	RunTestsTask = "Run the tests."
	// AskTwiceTask asks for permission to run the same command twice with
	// one tool call ID, as Copilot does when the sandbox could not run it
	// (measured with a policy it cannot apply).
	AskTwiceTask = "Ask twice."
	// ReadTask starts a task that reads the path behind it (readFile).
	ReadTask = "Read the file "
	// SessionErrorTask ends the turn with end_turn after a session.error
	// event (measured, "configOptions" trap).
	SessionErrorTask = "Fail with a session error."
	// RefuseTask writes a message and ends the turn with stop reason refusal.
	RefuseTask = "Refuse this."
	// ExitTask makes the process exit in the middle of the turn.
	ExitTask         = "Exit in the middle."
	QuestionTask     = "Ask which branch to use."
	EnumQuestionTask = "Ask which branch to use with enum."
	// WaitTask streams a chunk and then holds the turn: it takes messages
	// sent now (a second session/prompt, folded into the turn as measured)
	// until one ends with FinishMessage, and answers session/cancel as
	// measured: the open prompts end with stopReason cancelled and the
	// process stays.
	WaitTask = "Wait for the cancel."
	// FinishMessage ends a message sent now that finishes WaitTask's turn:
	// the earlier prompts answer cancelled, the last end_turn, all with the
	// same usage (measured for one message sent now). That the cancelled
	// answers come first is assumed: the source does not record the order,
	// and EndTurnFirst reverses it.
	FinishMessage = "Finish."
)

// ReplayedText is what the fake replays before it answers session/load
// (assumed: Copilot replays the loaded conversation as notifications).
const ReplayedText = "Replayed: the earlier answer."

// PIDsFile is the file in COPILOT_HOME where every fake process appends its
// PID, so session/load can report which earlier ones still run.
const PIDsFile = "fake-pids"

// ReportedAutoModel is the model the fake names in model.call_start when the
// session runs on auto (assumed: auto reports the model it took in
// model.call_start data.model).
const ReportedAutoModel = "claude-sonnet-5.5"

// Models is the catalog session/new listed on December 10, 2026.
var Models = []string{
	"claude-sonnet-5.5", "claude-opus-5.5", "claude-haiku-5.5", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6-luna",
	"gpt-5.3-codex", "mai-code-2", "mai-code-2-flash", "gemini-4-neon", "gemini-4-hydrogen", "gemini-4-carbon", "auto",
}

// Usage is what every turn of the fake uses. Its prompt answers report the sum
// of the process's turns, as Copilot's do.
var Usage = map[string]int64{
	"inputTokens": 29200, "outputTokens": 500, "totalTokens": 29700, "thoughtTokens": 200, "cachedReadTokens": 28000, "cachedWriteTokens": 0,
}

// Install makes the service start binary (normally os.Executable()) as the
// fake Copilot CLI until the test ends. It starts through a script that sets
// the fake's variables.
func Install(t testing.TB, binary string) {
	t.Helper()
	directory := t.TempDir()
	script := `#!/bin/sh
for file in "${0%/*}"/variables/*; do
	IFS= read -r value <"$file"
	export "${file##*/}=$value"
done
exec '` + binary + `' "$@"
`
	if err := os.Mkdir(filepath.Join(directory, "variables"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "copilot"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_COPILOT", filepath.Join(directory, "copilot"))
	Set(t, EnableVariable, "1")
	homes := filepath.Join(directory, "homes")
	Set(t, homesVariable, homes)
	t.Cleanup(func() {
		data, _ := os.ReadFile(homes)
		for home := range strings.Lines(string(data)) {
			Unlock(strings.TrimSuffix(home, "\n"))
		}
	})
}

// Set sets a variable of the installed fake for the processes that start from
// now on.
func Set(t testing.TB, name, value string) {
	t.Helper()
	file := filepath.Join(filepath.Dir(os.Getenv("BETTER_ORCHESTRATOR_COPILOT")), "variables", name)
	if err := os.WriteFile(file, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// homesVariable names a file that collects the homes of the fake processes.
const homesVariable = "BO_FAKE_COPILOT_HOMES"

// Unlock makes a Copilot home removable: the service keeps the directory of
// the worker's private files closed for writing.
func Unlock(home string) {
	_ = os.Chmod(filepath.Join(home, "commands"), 0o700)
}

// Pin is the release the fake reports unless a test changes it.
const Pin = "1.0.125"

// agentMode is the measured mode value's form: …/session-modes#agent.
const modePrefix = "https://agentclientprotocol.com/protocol/session-modes"

// RunIfRequested makes the process the fake and exits when EnableVariable is
// set and the arguments are Copilot's; otherwise it returns.
func RunIfRequested() {
	if os.Getenv(EnableVariable) != "1" || len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "--version":
		fmt.Println("GitHub Copilot CLI " + release(VersionVariable) + ".")
	case "--acp":
		logStart()
		noteHome()
		notePID()
		err := serveACP(os.Stdin, os.Stdout)
		if err == io.EOF && scenario(IgnoreEOF) {
			for {
				time.Sleep(time.Hour)
			}
		}
		if err != nil && err != io.EOF {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "--headless":
		logStart()
		if err := serveHeadless(os.Stdin, os.Stdout); err != nil && err != io.EOF {
			os.Exit(1)
		}
	default:
		return
	}
	os.Exit(0)
}

func release(variable string) string {
	if value := os.Getenv(variable); value != "" {
		return value
	}
	return Pin
}

func scenario(flag string) bool {
	for _, value := range strings.Split(os.Getenv(ScenarioVariable), ",") {
		if strings.TrimSpace(value) == flag {
			return true
		}
	}
	return false
}

func appendLog(entry any) {
	path := os.Getenv(LogVariable)
	if path == "" {
		return
	}
	data, _ := json.Marshal(entry)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
}

// logStart logs the arguments, the home and the settings.json the home
// holds when the process starts.
func logStart() {
	home := os.Getenv("COPILOT_HOME")
	settings, _ := os.ReadFile(filepath.Join(home, "settings.json"))
	variables := []string{}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, EnableVariable) {
			variables = append(variables, name)
		}
	}
	appendLog(map[string]any{"args": os.Args[1:], "home": home, "pid": os.Getpid(), "settings": string(settings), "variables": variables})
}

// noteHome records the home of a worker's process for Install's cleanup. The
// headless question does not come here: it can run with the user's own home.
func noteHome() {
	home := os.Getenv("COPILOT_HOME")
	if !filepath.IsAbs(home) {
		return
	}
	if file, err := os.OpenFile(os.Getenv(homesVariable), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		defer file.Close()
		_, _ = fmt.Fprintln(file, home)
	}
}

// notePID appends this process's PID to PIDsFile in its home.
func notePID() {
	home := os.Getenv("COPILOT_HOME")
	if home == "" {
		return
	}
	_ = os.MkdirAll(home, 0o700)
	file, err := os.OpenFile(filepath.Join(home, PIDsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = fmt.Fprintln(file, os.Getpid())
}

// earlierRunning returns the PIDs of earlier fake processes of the home that
// still run.
func earlierRunning() []int {
	data, _ := os.ReadFile(filepath.Join(os.Getenv("COPILOT_HOME"), PIDsFile))
	running := []int{}
	for _, line := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(line)
		if err == nil && pid != os.Getpid() && syscall.Kill(pid, 0) == nil {
			running = append(running, pid)
		}
	}
	return running
}

type packet = map[string]any

type incoming struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error,omitempty"`
}

// server is one fake ACP process.
type server struct {
	out       *json.Encoder
	sessionID string
	config    map[string]string
	nextID    int
	// pending holds requests that arrived while the fake waited for an
	// answer of its own.
	pending []incoming
	// inbox carries what the reader took from standard input; readErr is
	// why it closed. The reader logs every message as it arrives, so the
	// log shows when the client wrote it.
	inbox   chan incoming
	readErr error
	sandbox sandboxSettings
	// directory is the cwd of session/new or session/load.
	directory string
	// loaded marks a session restored with session/load.
	loaded bool
	// servers are the MCP servers the client named.
	servers []mcpServer
	// stepTurns counts the turns that took steps.
	stepTurns    int
	totalNanoAIU int64
	exhausted    bool
	// turns counts the turns of this process, and messages what say wrote.
	turns    int64
	messages int
	// background closes for each background command once it ended, and
	// backgroundEnds gets a value for each.
	background     []chan struct{}
	backgroundEnds chan struct{}
}

func serveACP(input io.Reader, output io.Writer) error {
	s := &server{
		out:    json.NewEncoder(output),
		config: map[string]string{"model": "gpt-6.2-sol", "reasoning_effort": "xhigh", "allow_all": "off", "mode": modePrefix + "#agent", "contextTier": "default"},
		inbox:  make(chan incoming, 64), sandbox: readSandbox(), backgroundEnds: make(chan struct{}, 64),
	}
	go s.read(json.NewDecoder(bufio.NewReader(input)))
	if path := os.Getenv(ChildVariable); path != "" {
		child := exec.Command("sleep", "120")
		if child.Start() == nil {
			_ = os.WriteFile(path, []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		}
	}
	for {
		request, err := s.receive()
		if err != nil {
			return err
		}
		if err := s.handle(request); err != nil {
			return err
		}
	}
}

// read takes messages from standard input until it ends.
func (s *server) read(in *json.Decoder) {
	for {
		var request incoming
		if err := in.Decode(&request); err != nil {
			s.readErr = err
			close(s.inbox)
			return
		}
		appendLog(request)
		s.inbox <- request
		if scenario(StopReading) && request.Method == "session/set_config_option" && strings.Contains(string(request.Params), `"mode"`) {
			select {}
		}
	}
}

// receive returns the next message: one set aside first, then the next
// from standard input.
func (s *server) receive() (incoming, error) {
	if len(s.pending) != 0 {
		request := s.pending[0]
		s.pending = s.pending[1:]
		return request, nil
	}
	return s.next()
}

// next returns the next message from standard input.
func (s *server) next() (incoming, error) {
	for {
		select {
		case request, ok := <-s.inbox:
			if !ok {
				return incoming{}, s.readErr
			}
			return request, nil
		case <-s.backgroundEnds:
			if len(s.background) == 0 {
				// Its turn waited for it.
				continue
			}
			if err := s.ownTurn(); err != nil {
				return incoming{}, err
			}
		}
	}
}

func (s *server) send(value packet) error {
	value["jsonrpc"] = "2.0"
	return s.out.Encode(value)
}

func (s *server) result(id json.RawMessage, result any) error {
	return s.send(packet{"id": id, "result": result})
}

func (s *server) update(update packet) error {
	return s.send(packet{"method": "session/update", "params": packet{"sessionId": s.sessionID, "update": update}})
}

func (s *server) event(kind string, data packet) error {
	return s.send(packet{"method": "github.com/copilot/sessionEvent", "params": packet{
		"sessionId": s.sessionID, "type": kind, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "data": data,
	}})
}

func (s *server) configOptions() []packet {
	efforts := []packet{}
	for _, value := range []string{"low", "medium", "high", "xhigh", "max"} {
		efforts = append(efforts, packet{"value": value, "name": value})
	}
	models := []packet{}
	for _, model := range Models {
		models = append(models, packet{"value": model, "name": model})
	}
	modes := []packet{}
	for _, mode := range []string{"agent", "plan", "autopilot"} {
		modes = append(modes, packet{"value": modePrefix + "#" + mode, "name": mode})
	}
	return []packet{
		{"id": "model", "category": "model", "currentValue": s.config["model"], "options": models},
		{"id": "reasoning_effort", "category": "thought_level", "currentValue": s.config["reasoning_effort"], "options": efforts},
		{"id": "contextTier", "currentValue": s.config["contextTier"], "options": []packet{{"value": "default"}, {"value": "long_context"}}},
		{"id": "allow_all", "category": "permissions", "currentValue": s.config["allow_all"], "options": []packet{{"value": "off"}, {"value": "auto"}, {"value": "on"}}},
		{"id": "mode", "category": "mode", "currentValue": s.config["mode"], "options": modes},
	}
}

func (s *server) handle(request incoming) error {
	switch request.Method {
	case "initialize":
		if scenario(SilentInitialize) {
			return nil
		}
		return s.result(request.ID, packet{
			"protocolVersion": 1,
			"agentCapabilities": packet{"loadSession": true, "mcpCapabilities": packet{"http": true, "sse": true},
				"promptCapabilities": packet{"image": true, "audio": false, "embeddedContext": true}, "sessionCapabilities": packet{"close": packet{}, "list": packet{}}},
			"agentInfo":   packet{"name": "Copilot", "version": release(AgentVersionVariable)},
			"authMethods": []packet{{"id": "copilot-login", "name": "Log in with Copilot CLI", "description": "Run `copilot login` in the terminal"}},
		})
	case "session/new":
		if scenario(SilentSessionNew) {
			return nil
		}
		s.sessionID, s.directory = fmt.Sprintf("fake-session-%d", os.Getpid()), workingDirectory(request)
		s.writeHome("created")
		connected, err := s.connectServers(request)
		if err != nil {
			return err
		}
		available := []packet{}
		for _, model := range Models {
			available = append(available, packet{"modelId": model, "name": model, "_meta": packet{"copilotUsage": "1x"}})
		}
		if err := s.result(request.ID, packet{"sessionId": s.sessionID, "models": packet{"availableModels": available}, "configOptions": s.configOptions()}); err != nil {
			return err
		}
		if err := connected(); err != nil {
			return err
		}
		// Measured: a warning chunk and the slash commands arrive before the
		// first prompt.
		if err := s.update(packet{"sessionUpdate": "available_commands_update", "availableCommands": []packet{}}); err != nil {
			return err
		}
		return s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Run /login again to use Connectors"}})
	case "session/load":
		return s.load(request)
	case "session/set_config_option":
		return s.setOption(request)
	case "session/prompt":
		return s.prompt(request)
	default:
		if len(request.ID) != 0 && request.Method != "" {
			return s.send(packet{"id": request.ID, "error": packet{"code": -32601, "message": "Method not found"}})
		}
		return nil
	}
}

// workingDirectory is the cwd of a session/new or session/load.
func workingDirectory(request incoming) string {
	var params struct {
		Directory string `json:"cwd"`
	}
	_ = json.Unmarshal(request.Params, &params)
	return params.Directory
}

func (s *server) setOption(request incoming) error {
	if scenario(SilentConfig) {
		return nil
	}
	var params struct {
		ConfigID string `json:"configId"`
		Value    string `json:"value"`
	}
	_ = json.Unmarshal(request.Params, &params)
	if params.ConfigID == "model" {
		known := false
		for _, model := range Models {
			known = known || model == params.Value
		}
		if !known || scenario(RefuseEveryModel) {
			return s.send(packet{"id": request.ID, "error": packet{
				"code": -32602, "message": fmt.Sprintf("Invalid modelId '%s': not one of this session's models.", params.Value),
			}})
		}
	}
	s.config[params.ConfigID] = params.Value
	if params.ConfigID == "allow_all" && scenario(AllowAllOn) {
		s.config["allow_all"] = "on"
	}
	if err := s.result(request.ID, packet{"configOptions": s.configOptions()}); err != nil {
		return err
	}
	return s.update(packet{"sessionUpdate": "config_option_update", "configOptions": s.configOptions()})
}

// writeHome writes the session state Copilot keeps in its home (assumed
// layout: session-state/<session>/events.jsonl), next to a configuration
// and a token-like file that a record must never copy.
func (s *server) writeHome(event string) {
	home := os.Getenv("COPILOT_HOME")
	if home == "" {
		return
	}
	state := filepath.Join(home, "session-state", s.sessionID)
	_ = os.MkdirAll(state, 0o700)
	file, err := os.OpenFile(filepath.Join(state, "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		data, _ := json.Marshal(packet{"type": event, "model": s.config["model"]})
		_, _ = file.Write(append(data, '\n'))
		_ = file.Close()
	}
	_ = os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"model":"gpt-6.2-sol"}`), 0o600)
	_ = os.WriteFile(filepath.Join(state, "auth-token.json"), []byte(`{"token":"fake-token-never-copied"}`), 0o600)
}

func (s *server) prompt(request incoming) error {
	if s.exhausted {
		return s.refuseExhaustedPrompt(request.ID)
	}
	var params struct {
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(request.Params, &params)
	text := ""
	if len(params.Prompt) != 0 {
		text = params.Prompt[0].Text
	}
	task := strings.TrimSpace(text[strings.LastIndex(text, "\n")+1:])
	if task == PolicyCommand {
		return s.answerPolicy(request.ID)
	}
	switch task {
	case DispatchTask:
		return HoldDispatch(nil)
	case DispatchTask + " Commit the change.":
		return HoldDispatch(func() error {
			return s.runStep("dispatch-commit", Step{Git: "git commit -am 'Save the fixture change'"})
		})
	case CreditWaitBeforeModelTask:
		if err := s.say("Waiting before the first call."); err != nil {
			return err
		}
		return s.hold(request.ID)
	case CreditCapNoticeTask:
		return s.refuseExhaustedPrompt(request.ID)
	}
	s.writeHome("prompt: " + task)

	model := s.config["model"]
	if model == "auto" {
		model = ReportedAutoModel
	}
	s.turns++
	steps := []func() error{
		func() error { return s.event("user.message", packet{"content": text}) },
		func() error { return s.event("assistant.turn_start", packet{"turnId": "0"}) },
		func() error { return s.event("model.call_start", packet{"model": model}) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}

	if fact, found := strings.CutPrefix(task, RememberSessionFactTask); found {
		return s.rememberSessionFact(request.ID, fact)
	}
	if task == RecallSessionFactTask {
		return s.recallSessionFact(request.ID)
	}
	if path, found := strings.CutPrefix(task, ReadTask); found {
		return s.readFile(request.ID, path)
	}
	if credits, found := strings.CutPrefix(task, SpendTask); found {
		return s.spend(request.ID, credits)
	}
	if name, found := strings.CutPrefix(task, ImportedMCPToolTask); found {
		return s.importedMCPTool(request.ID, name)
	}
	if steps, found := strings.CutPrefix(task, StepsTask); found {
		return s.runSteps(request.ID, steps)
	}
	switch task {
	case DuplicateDuringCallTask, LateDuringCallTask, CheckpointDuringSubagentTask:
		return s.interleaveCredits(request.ID, task)
	case CreditFollowUpWaitTask:
		if err := s.say("Waiting on the next call."); err != nil {
			return err
		}
		return s.hold(request.ID)
	case ExhaustCreditsTask:
		return s.exhaustCredits(request.ID)
	case CreditLimitAfterReportTask:
		return s.limitAfterReport(request.ID)
	case SpendingNoticeTask:
		return s.spendingNotices(request.ID)
	case RunTestsTask:
		return s.runTests(request.ID)
	case AskTwiceTask:
		for range 2 {
			if err := s.askPermission("tool-twice", "rm -rf build", "rm"); err != nil {
				return err
			}
		}
		return s.finish(request.ID, "end_turn")
	case DiagnosticErrorTask:
		return s.diagnosticError(request.ID)
	case SessionErrorTask:
		if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Error: Execution failed: Model \"gpt-5.6-sol\" is not available."}}); err != nil {
			return err
		}
		if err := s.event("session.error", packet{"errorType": "query", "message": "Execution failed: Model \"gpt-5.6-sol\" is not available."}); err != nil {
			return err
		}
		return s.finish(request.ID, "end_turn")
	case RefuseTask:
		if err := s.say("I started, but"); err != nil {
			return err
		}
		return s.finish(request.ID, "refusal")
	case ExitTask:
		_ = s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Starting."}})
		os.Exit(3)
	case QuestionTask, EnumQuestionTask:
		action, err := s.askForm(task)
		if err != nil {
			return err
		}
		if action == "cancel" {
			// This fixture holds the prompt for session/cancel to check
			// the ordering of the two messages.
			return s.hold(request.ID)
		}
		if err := s.say("Continuing after the form."); err != nil {
			return err
		}
		return s.finish(request.ID, "end_turn")
	case WaitTask:
		if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Waiting."}}); err != nil {
			return err
		}
		return s.hold(request.ID)
	}

	if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": "tool-1", "title": "git status", "kind": "execute", "status": "pending",
		"rawInput": packet{"command": "git status", "commands": []string{"git"}}}); err != nil {
		return err
	}
	if err := s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": "tool-1", "status": "completed",
		"content":   []packet{{"type": "content", "content": packet{"type": "text", "text": "nothing to commit"}}},
		"rawOutput": packet{"contents": []packet{{"type": "shell_exit", "exitCode": 0, "outputPreview": "nothing to commit"}}}}); err != nil {
		return err
	}
	if err := s.update(packet{"sessionUpdate": "usage_update", "used": 31000, "size": 200000}); err != nil {
		return err
	}
	if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Answer: " + task}}); err != nil {
		return err
	}
	return s.finish(request.ID, "end_turn")
}

// promptText is the text of a session/prompt.
func promptText(request incoming) string {
	var params struct {
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(request.Params, &params)
	if len(params.Prompt) == 0 {
		return ""
	}
	return params.Prompt[0].Text
}

// hold keeps WaitTask's turn open: it takes messages sent now until one
// finishes the turn, and answers session/cancel.
func (s *server) hold(first json.RawMessage) error {
	open := []json.RawMessage{first}
	for {
		request, err := s.receive()
		if err != nil {
			return err
		}
		switch request.Method {
		case "session/cancel":
			return s.cancelTurn(open)
		case "session/prompt":
			if err := s.takeMessage(request, &open); err != nil || len(open) == 0 {
				return err
			}
		default:
			if len(request.ID) != 0 && request.Method != "" {
				if err := s.send(packet{"id": request.ID, "error": packet{"code": -32601, "message": "Method not found"}}); err != nil {
					return err
				}
			}
		}
	}
}

// takeMessage takes a message sent now into the held turn. It empties open
// when the turn ended.
func (s *server) takeMessage(request incoming, open *[]json.RawMessage) error {
	text := promptText(request)
	if scenario(ExitOnMessage) {
		os.Exit(4)
	}
	if scenario(TakeLate) {
		// The running turn ends before Copilot reads the message, which
		// starts a turn of its own.
		if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": " First turn done."}}); err != nil {
			return err
		}
		for _, id := range *open {
			if err := s.finish(id, "end_turn"); err != nil {
				return err
			}
		}
		*open = nil
		return s.prompt(request)
	}
	if scenario(LateUserMessage) {
		time.Sleep(LateUserMessageDelay)
	}
	// Measured: the message shows as a second user.message (its text in
	// data.content is assumed).
	if err := s.event("user.message", packet{"content": text}); err != nil {
		return err
	}
	if scenario(ExitAfterMessage) {
		os.Exit(4)
	}
	if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": " Also: " + text}}); err != nil {
		return err
	}
	*open = append(*open, request.ID)
	if !strings.HasSuffix(text, FinishMessage) {
		return nil
	}
	ended := *open
	*open = nil
	return s.foldIn(ended)
}

// foldIn ends a turn that took messages sent now: every prompt but the
// last answers cancelled, the last end_turn, all with the same usage
// (measured). The order of the answers is assumed: the cancelled ones come
// first, or last with EndTurnFirst.
func (s *server) foldIn(open []json.RawMessage) error {
	earlier, last := open[:len(open)-1], open[len(open)-1]
	if scenario(EndTurnFirst) {
		if err := s.finish(last, "end_turn"); err != nil {
			return err
		}
	}
	for _, id := range earlier {
		if err := s.answer(id, "cancelled"); err != nil {
			return err
		}
	}
	if scenario(EndTurnFirst) {
		return nil
	}
	return s.finish(last, "end_turn")
}

// cancelTurn answers session/cancel: assistant.idle with aborted, session.idle,
// then every open prompt with stopReason cancelled (measured).
func (s *server) cancelTurn(open []json.RawMessage) error {
	if scenario(IgnoreCancel) {
		for {
			if _, err := s.receive(); err != nil {
				return err
			}
		}
	}
	if scenario(SlowCancel) {
		time.Sleep(CancelDelay)
		if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": "late-tool", "title": "late step", "kind": "read", "status": "pending"}); err != nil {
			return err
		}
		if err := s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": "late-tool", "status": "completed"}); err != nil {
			return err
		}
	}
	if scenario(SaveAfterCancel) {
		if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": "late-tool", "title": "late step", "kind": "read", "status": "pending"}); err != nil {
			return err
		}
	}
	if scenario(PermissionAfterCancel) {
		if err := s.askPermission("tool-after-cancel", "rm -rf build", "rm"); err != nil {
			return err
		}
	}
	if scenario(ElicitationAfterCancel) {
		if _, err := s.askForm(QuestionTask); err != nil {
			return err
		}
	}
	if err := s.event("assistant.idle", packet{"aborted": true}); err != nil {
		return err
	}
	// Measured: while a background command still runs, this does not come.
	if len(s.background) == 0 {
		if err := s.event("session.idle", packet{"mode": "interactive"}); err != nil {
			return err
		}
	}
	for _, id := range open {
		if err := s.answer(id, "cancelled"); err != nil {
			return err
		}
	}
	if scenario(SaveAfterCancel) {
		time.Sleep(SaveDelay)
		for _, tool := range []string{"late-tool", "own-tool"} {
			if err := s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": tool, "status": "completed"}); err != nil {
				return err
			}
		}
		appendLog(packet{"saved": true})
	}
	if scenario(CloseOutputAfterCancel) {
		time.Sleep(100 * time.Millisecond)
		_ = os.Stdout.Close()
		for {
			time.Sleep(time.Hour)
		}
	}
	return nil
}

// askPermission sends session/request_permission for a command and waits
// for the answer, setting aside what else arrives meanwhile. The answer is
// in the log. An answer that allows the command fails the fake.
func (s *server) askPermission(toolCallID, command, executable string) error {
	allowed, err := s.requestPermission(packet{"toolCallId": toolCallID, "title": command, "kind": "execute", "status": "pending",
		"rawInput": packet{"command": command, "commands": []string{executable}}})
	if err != nil {
		return err
	}
	if allowed {
		return fmt.Errorf("the fake was allowed to run %s", command)
	}
	return nil
}

// requestPermission asks for a permission and reports whether it was given.
func (s *server) requestPermission(toolCall packet) (bool, error) {
	s.nextID++
	if err := s.send(packet{"id": s.nextID, "method": "session/request_permission", "params": packet{
		"sessionId": s.sessionID, "toolCall": toolCall, "options": permissionOptions(),
	}}); err != nil {
		return false, err
	}
	return s.awaitPermission()
}

func permissionOptions() []packet {
	return []packet{{"optionId": "allow_once", "kind": "allow_once", "name": "Allow once"},
		{"optionId": "allow_always", "kind": "allow_always", "name": "Always allow"}, {"optionId": "reject_once", "kind": "reject_once", "name": "Deny"}}
}

// awaitPermission waits for the answer to a permission request and reports
// whether it allows the operation.
func (s *server) awaitPermission() (bool, error) {
	answer, err := s.awaitAnswer()
	if err != nil {
		return false, err
	}
	var outcome struct {
		Outcome struct {
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	_ = json.Unmarshal(answer.Result, &outcome)
	return outcome.Outcome.OptionID == "allow_once", nil
}

// askForm uses the measured form, enum and oneOf shapes, where the message
// asks and the field has a description of its own, with assumed branch choices. It sends a form even without the capability
// so tests can check that fallback.
func (s *server) askForm(task string) (string, error) {
	field := packet{"type": "string", "description": "Choose one branch.", "oneOf": []packet{{"const": "main", "title": "Main branch"}, {"const": "dev", "title": "Development branch"}}}
	if task == EnumQuestionTask {
		field = packet{"type": "string", "enum": []string{"main", "dev"}}
	}
	s.nextID++
	if err := s.send(packet{"id": s.nextID, "method": "elicitation/create", "params": packet{
		"sessionId": s.sessionID, "mode": "form", "message": "Which branch should I use?", "toolCallId": "ask-branch",
		"requestedSchema": packet{"type": "object", "properties": packet{"branch": field}, "required": []string{"branch"}},
	}}); err != nil {
		return "", err
	}
	answer, err := s.awaitAnswer()
	if err != nil {
		return "", err
	}
	var result struct{ Action string }
	_ = json.Unmarshal(answer.Result, &result)
	return result.Action, nil
}

// awaitAnswer returns the next answer to a request of the fake, setting
// aside the requests that arrive before it.
func (s *server) awaitAnswer() (incoming, error) {
	for {
		answer, err := s.next()
		if err != nil {
			return incoming{}, err
		}
		if answer.Method != "" {
			s.pending = append(s.pending, answer)
			continue
		}
		return answer, nil
	}
}

// load answers session/load: it replays a reply and a step of the loaded
// conversation before the answer (assumed shape), and logs which earlier
// fake processes of the home still run ({"load":<id>,"running":[...]}).
func (s *server) load(request incoming) error {
	var params struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(request.Params, &params)
	appendLog(packet{"load": params.SessionID, "running": earlierRunning()})
	switch {
	case scenario(LoadNotFound):
		return s.send(packet{"id": request.ID, "error": packet{"code": -32002, "message": "Session not found: " + params.SessionID}})
	case scenario(LoadFails):
		return s.send(packet{"id": request.ID, "error": packet{"code": -32603, "message": "Internal error: the session store is busy"}})
	}

	s.sessionID, s.directory, s.loaded = params.SessionID, workingDirectory(request), true
	s.writeHome("loaded")
	if err := s.loadCredits(); err != nil {
		return err
	}
	for _, update := range []packet{
		{"sessionUpdate": "user_message_chunk", "content": packet{"type": "text", "text": "Earlier task"}},
		{"sessionUpdate": "tool_call", "toolCallId": "replayed-tool", "title": "replayed step", "kind": "read", "status": "completed"},
		{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": ReplayedText}},
	} {
		if err := s.update(update); err != nil {
			return err
		}
	}
	if err := s.event("user.message", packet{"content": "Earlier task"}); err != nil {
		return err
	}
	connected, err := s.connectServers(request)
	if err != nil {
		return err
	}
	available := []packet{}
	for _, model := range Models {
		available = append(available, packet{"modelId": model, "name": model, "_meta": packet{"copilotUsage": "1x"}})
	}
	if err := s.result(request.ID, packet{"models": packet{"availableModels": available}, "configOptions": s.configOptions()}); err != nil {
		return err
	}
	return connected()
}

// runTests asks to run go test and goes on after a refusal as Copilot does
// after a JSON-RPC error (measured).
func (s *server) runTests(promptID json.RawMessage) error {
	if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": "tool-test", "title": "go test ./...", "kind": "execute", "status": "pending",
		"rawInput": packet{"command": "go test ./...", "commands": []string{"go"}}}); err != nil {
		return err
	}
	if err := s.askPermission("tool-test", "go test ./...", "go"); err != nil {
		return err
	}
	if err := s.deniedCall("tool-test", unansweredPermission); errors.Is(err, errTurnEnded) {
		if err := s.cancelNotice(); err != nil {
			return err
		}
		return s.finish(promptID, "end_turn")
	} else if err != nil {
		return err
	}
	if err := s.modelFinished(""); err != nil {
		return err
	}
	if err := s.event("model.call_start", packet{"model": s.config["model"]}); err != nil {
		return err
	}
	if err := s.say("I could not run the tests."); err != nil {
		return err
	}
	return s.finish(promptID, "end_turn")
}

func (s *server) finish(id json.RawMessage, stopReason string) error {
	// Measured for one through five calls: the last call closes, one
	// checkpoint follows, then assistant.idle, session.idle and the answer.
	if err := s.modelFinished(""); err != nil {
		return err
	}
	if !scenario(CreditsAfterAnswer) {
		if err := s.event("session.usage_checkpoint", s.nextCheckpoint()); err != nil {
			return err
		}
	}
	if err := s.idle(); err != nil {
		return err
	}
	if err := s.answer(id, stopReason); err != nil {
		return err
	}
	if scenario(CreditsAfterAnswer) {
		// Assumed: a final checkpoint arrives after the prompt answer.
		time.Sleep(100 * time.Millisecond)
		return s.event("session.usage_checkpoint", s.nextCheckpoint())
	}
	return nil
}

// answer answers a prompt with its stop reason and the usage, and logs the
// answer ({"answered":<id>,"stop_reason":...}).
func (s *server) answer(id json.RawMessage, stopReason string) error {
	appendLog(packet{"answered": id, "stop_reason": stopReason})
	usage := map[string]int64{}
	for name, tokens := range Usage {
		usage[name] = tokens * s.turns
	}
	return s.result(id, packet{"stopReason": stopReason, "usage": usage})
}

// serveHeadless answers the sign-in question of internal/copilotquota over
// LSP framing: connect, then account.getCurrentAuth (assumed shapes, as in
// copilotquota's own tests).
func serveHeadless(input io.Reader, output io.Writer) error {
	reader := bufio.NewReader(input)
	for {
		length := -1
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return err
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, "Content-Length") {
				length, _ = strconv.Atoi(strings.TrimSpace(value))
			}
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(reader, body); err != nil {
			return err
		}
		var request incoming
		_ = json.Unmarshal(body, &request)
		appendLog(request)
		result := packet{}
		switch request.Method {
		case "connect":
			result = packet{"protocolVersion": 1}
		case "account.getCurrentAuth":
			token := os.Getenv("COPILOT_GITHUB_TOKEN") + os.Getenv("GH_TOKEN") + os.Getenv("GITHUB_TOKEN")
			if scenario(NotSignedIn) || scenario(SignedInByToken) && token == "" {
				result = packet{"authInfo": nil}
			} else {
				result = packet{"authInfo": packet{"login": "fixture-user"}}
			}
		}
		data, _ := json.Marshal(packet{"jsonrpc": "2.0", "id": request.ID, "result": result})
		if _, err := fmt.Fprintf(output, "Content-Length: %d\r\n\r\n%s", len(data), data); err != nil {
			return err
		}
	}
}
