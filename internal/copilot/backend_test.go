package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func processExists(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestCopilotSessionCanBeClosedTwiceAndCheckedForReuse(t *testing.T) {
	f := newFixture(t)
	session, _ := f.openWorker(t)
	session.Close()
	session.Close()
	if session.Reusable() {
		t.Fatal("the closed Copilot session is reusable")
	}
}

// The key and its place at the top of settings.json are assumed: the
// source names the setting and the file, not its shape. Ticket 09 checks
// them against the real CLI.
func TestWorkerStartsWithContinueOnAutoModeOffAndKeepsTheOtherSettings(t *testing.T) {
	f := newFixture(t)
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.home, "settings.json"), []byte(`{"continueOnAutoMode":true,"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	session, _, err := f.open(f.descriptor(AutoModel), "")
	if err != nil {
		t.Fatal(err)
	}
	session.Close()

	starts := f.starts()
	var settings map[string]any
	if len(starts) != 1 || json.Unmarshal([]byte(starts[0].Settings), &settings) != nil {
		t.Fatalf("starts = %+v, want one with a settings.json", starts)
	}
	if off, ok := settings["continueOnAutoMode"].(bool); !ok || off || settings["theme"] != "dark" {
		t.Fatalf("settings at start = %v, want continueOnAutoMode false and the theme kept", settings)
	}
}

func TestReadOnlyWorkerStartsAnswersTakesAFollowUpAndClosesItsHome(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, info, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	if info.Model != "gpt-6.2-sol" || info.SessionID == "" {
		t.Fatalf("open info = %+v", info)
	}

	var seen observed
	_, reply, err := Backend{}.Run(session, seen.request(f, d, "Read the code.", t.Context()))
	if err != nil || !strings.Contains(reply, "Answer: Read the code.") || strings.Contains(reply, "/login") {
		t.Fatalf("first request = %q, %v", reply, err)
	}
	session, reply, err = Backend{}.Run(session, seen.request(f, d, "Explain more.", t.Context()))
	if err != nil || !strings.Contains(reply, "Answer: Explain more.") {
		t.Fatalf("follow-up = %q, %v", reply, err)
	}

	starts := f.starts()
	if len(starts) != 1 || starts[0].Home != canonical(t, f.home) {
		t.Fatalf("Copilot starts = %+v, want one process with COPILOT_HOME %s", starts, f.home)
	}
	if !slices.Equal(starts[0].Args, []string{"--acp", "--no-auto-update", "--disable-builtin-mcps", "--sandbox"}) {
		t.Errorf("arguments = %v", starts[0].Args)
	}

	if remaining := session.(worker.SessionDeleter).DeleteStoredSessions(t.Context(), []string{info.SessionID}); len(remaining) != 0 {
		t.Fatalf("remaining sessions = %v", remaining)
	}
	session.Close()
	if _, err := os.Stat(f.home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the Copilot home is still there: %v", err)
	}
}

func TestUnknownModelIsRefusedWithTheCatalog(t *testing.T) {
	f := newFixture(t)
	_, _, err := f.open(f.descriptor("gpt-9-imaginary"), "")
	if err == nil || !strings.Contains(err.Error(), "gpt-9-imaginary") || !strings.Contains(err.Error(), "gpt-6.2-sol, gpt-6.1-terra") {
		t.Fatalf("open with an unknown model = %v, want a refusal listing the catalog", err)
	}
}

func TestBareFamilyIsRefusedWithTheMatchingFullID(t *testing.T) {
	f := newFixture(t)
	_, _, err := f.open(f.descriptor("sol"), "")
	if err == nil || !strings.Contains(err.Error(), "only Codex resolves a family") || !strings.Contains(err.Error(), "use a full ID such as gpt-6.2-sol;") {
		t.Fatalf("open with a bare family = %v, want a refusal naming gpt-6.2-sol", err)
	}
}

// Assumed fixture: Copilot refuses every model, as on the owner's Mac.
func TestCopilotThatRefusesEveryModelFailsTheStartWithItsMessage(t *testing.T) {
	f := newFixture(t, copilottest.RefuseEveryModel)
	_, _, err := f.open(f.descriptor("gpt-6.2-sol"), "")
	if err == nil || !strings.Contains(err.Error(), "not one of this session's models") || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("open = %v", err)
	}
}

func TestSettingsAreSetAndCheckedBeforeTheFirstPrompt(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("claude-opus-5.5")
	d.Effort = "high"
	session, info, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	if _, _, err := (Backend{}).Run(session, seen.request(f, d, "Read.", t.Context())); err != nil {
		t.Fatal(err)
	}
	if info.EffectiveEffort != "high" {
		t.Errorf("effort = %q", info.EffectiveEffort)
	}

	var set []string
	for _, entry := range f.entries() {
		switch entry.Method {
		case "session/set_config_option":
			var params struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(entry.Params, &params)
			set = append(set, params.ConfigID+"="+params.Value[strings.LastIndex(params.Value, "#")+1:])
		case "session/prompt":
			if strings.Contains(string(entry.Params), copilottest.PolicyCommand) {
				set = append(set, "sandbox policy")
			} else {
				set = append(set, "prompt")
			}
		}
	}
	want := []string{"sandbox policy", "model=claude-opus-5.5", "reasoning_effort=high", "allow_all=off", "mode=agent", "prompt"}
	if !slices.Equal(set, want) {
		t.Fatalf("calls = %v, want %v", set, want)
	}
}

func TestCopilotThatReportsAllowAllOnFailsTheStart(t *testing.T) {
	f := newFixture(t, copilottest.AllowAllOn)
	_, _, err := f.open(f.descriptor("gpt-6.2-sol"), "")
	if err == nil || !strings.Contains(err.Error(), "allow_all") {
		t.Fatalf("open = %v, want a refusal of allow_all on", err)
	}
}

func TestFirstPromptOfASessionCarriesTheCharterAndTheExcerpts(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	history := "Earlier requests:\nRequest 1: find the bug\nReply: it is in main.go"
	session, _, err := f.open(d, history)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	for _, task := range []string{"Continue.", "And then?"} {
		if _, _, err := (Backend{}).Run(session, seen.request(f, d, task, t.Context())); err != nil {
			t.Fatal(err)
		}
	}

	prompts := f.prompts()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %q", prompts)
	}
	first := prompts[0]
	for _, part := range []string{
		"You are a read-only Better Orchestrator worker.",
		readOnlyRule,
		"Read and search with the file tools (view, grep, glob), then report.",
		"Do not edit files or run shell commands.",
		"Copilot CLI reports refusals as permission denials.",
		"A refused command does not mean the file is unreadable.",
		history,
		"New request:\nContinue.",
	} {
		if count := strings.Count(first, part); count != 1 {
			t.Errorf("the first prompt contains %q %d times, want once:\n%s", part, count, first)
		}
	}
	if count := strings.Count(first, "(view, grep, glob)"); count != 1 {
		t.Errorf("the first prompt lists the file tools %d times, want once:\n%s", count, first)
	}
	if prompts[1] != "And then?" {
		t.Errorf("the follow-up repeats the charter or the excerpts: %q", prompts[1])
	}
}

// Assumed fixture: auto names the model Copilot took in model.call_start.
func TestAutoShowsTheModelCopilotTookForTheRequest(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor(AutoModel)
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	if _, _, err := (Backend{}).Run(session, seen.request(f, d, "Read.", t.Context())); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen.models, []string{copilottest.ReportedAutoModel}) {
		t.Fatalf("observed models = %v", seen.models)
	}
}

// A Copilot that never answers a step of the start fails it with a message,
// and its whole process group ends.
func TestCopilotThatDoesNotAnswerAStartStepFailsTheStart(t *testing.T) {
	for step, flag := range map[string]string{
		"initialize": copilottest.SilentInitialize, "session/new": copilottest.SilentSessionNew, "set_config_option": copilottest.SilentConfig,
	} {
		t.Run(step, func(t *testing.T) {
			f := newFixture(t, flag)
			child := filepath.Join(t.TempDir(), "child")
			copilottest.Set(t, copilottest.ChildVariable, child)

			startup, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			began := time.Now()
			_, _, err := Backend{}.Open(t.Context(), startup, f.descriptor("gpt-6.2-sol"), f.checkout, "")
			if err == nil || !strings.Contains(err.Error(), step) || !strings.Contains(err.Error(), "in time") {
				t.Fatalf("open = %v, want a message naming %s", err, step)
			}
			if elapsed := time.Since(began); elapsed > 5*time.Second {
				t.Fatalf("the failed start took %s", elapsed)
			}
			data, err := os.ReadFile(child)
			if err != nil {
				t.Fatal(err)
			}
			pid, _ := strconv.Atoi(string(data))
			waitGone(t, pid, 3*time.Second)
		})
	}
}

func TestProcessThatExitsMidRequestFailsItAndTheNextRequestRunsInANewProcess(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	var seen observed
	session, _, err = Backend{}.Run(session, seen.request(f, d, copilottest.ExitTask, t.Context()))
	if err == nil || !strings.Contains(err.Error(), "ended during the request") {
		t.Fatalf("request = %v, want a failure saying the process ended", err)
	}
	if session == nil || session.Reusable() {
		t.Fatalf("the session after the exit = %v, want the spent session for its record", session)
	}

	if starts, prompts := f.starts(), f.prompts(); len(starts) != 1 || len(prompts) != 1 || !strings.HasSuffix(prompts[0], copilottest.ExitTask) {
		t.Fatalf("after the failed request: %d processes and prompts %q, want one attempt", len(starts), prompts)
	}

	request := seen.request(f, d, "Read again.", t.Context())
	request.History = "Earlier requests: the process ended."
	next, reply, err := Backend{}.Run(session, request)
	if err != nil || !strings.Contains(reply, "Answer: Read again.") {
		t.Fatalf("next request = %q, %v", reply, err)
	}
	defer next.Close()
	if starts := f.starts(); len(starts) != 2 {
		t.Fatalf("starts = %d, want a new process", len(starts))
	}
	if prompts := f.prompts(); !strings.Contains(prompts[len(prompts)-1], "the process ended") {
		t.Errorf("the new process got no excerpts: %q", prompts[len(prompts)-1])
	}
}

func TestSessionErrorFailsARequestThatEndsWithEndTurn(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	_, _, err = Backend{}.Run(session, seen.request(f, d, copilottest.SessionErrorTask, t.Context()))
	if err == nil || !strings.Contains(err.Error(), `Model "gpt-5.6-sol" is not available`) {
		t.Fatalf("request = %v, want the session error", err)
	}
	if len(seen.usage) != 1 || seen.usage[0].Final || seen.usage[0].Tokens.InputTokens == 0 {
		t.Errorf("usage of the failed request = %+v, want partial tokens", seen.usage)
	}
}

func TestReadOnlyWorkerThatAsksToRunGoTestGoesOnAndTheReplyNamesIt(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.RunTestsTask, t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "refused the command `go test ./...`") || !strings.Contains(reply, "I could not run the tests.") || strings.Contains(reply, "ended the turn") {
		t.Errorf("the reply does not name the refused command or stops there: %q", reply)
	}
	refused := slices.ContainsFunc(seen.tools, func(update runtime.ToolUpdate) bool {
		return update.Call == "go test ./..." && update.Refusal != "" && update.Kind == "exec"
	})
	if !refused {
		t.Errorf("no step names go test as refused: %+v", seen.tools)
	}

	// An error, not reject_once, which would end the turn.
	var answers []string
	for _, entry := range f.entries() {
		if entry.Method == "" && entry.Error != nil {
			answers = append(answers, string(entry.Error))
		}
		if strings.Contains(string(entry.Result), "optionId") {
			t.Errorf("the permission was answered with an option: %s", entry.Result)
		}
	}
	if len(answers) != 1 || !strings.Contains(answers[0], readOnlyRefusal) || !strings.Contains(answers[0], "view, grep, glob") {
		t.Errorf("errors = %v, want the one answer to the request", answers)
	}
}

// A read-only worker's turn that ends with the refusal all the same still
// completes, and the reply says so.
func TestReadOnlyTurnThatARefusalEndedCompletesAndSaysSo(t *testing.T) {
	f := newFixture(t, copilottest.RefusalEndsTurn)
	session, d := f.openWorker(t)
	defer session.Close()
	var seen observed
	_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.RunTestsTask, t.Context()))
	if err != nil || !strings.Contains(reply, "refused the command `go test ./...`") || !strings.Contains(reply, "ended the turn after the last refusal") {
		t.Fatalf("reply = %q, %v", reply, err)
	}
}

func TestCompletedRequestReportsTheTokensAsFinal(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	if _, _, err := (Backend{}).Run(session, seen.request(f, d, "Read.", t.Context())); err != nil {
		t.Fatal(err)
	}
	want := worker.TokenCounts{TotalTokens: 29700, InputTokens: 29200, CachedInputTokens: 28000, OutputTokens: 500, ReasoningOutputTokens: 200}
	if len(seen.usage) != 1 || !seen.usage[0].Final || seen.usage[0].Tokens != want {
		t.Fatalf("usage = %+v, want %+v as final", seen.usage, want)
	}
}

// Copilot counts from the start of its process, so the second request of a
// session gets the increase only.
func TestEachRequestReportsItsOwnTokensAndKeepsTheContext(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	defer session.Close()
	want := worker.TokenCounts{TotalTokens: 29700, InputTokens: 29200, CachedInputTokens: 28000, OutputTokens: 500, ReasoningOutputTokens: 200}
	for _, task := range []string{"Read.", "Read again."} {
		var seen observed
		request := seen.request(f, d, task, t.Context())
		var increase worker.TokenCounts
		var latest *worker.TokenCounts
		request.ObserveUsage = func(update worker.UsageUpdate) {
			increase = increase.Add(update.Increase)
			if update.Latest != nil {
				latest = update.Latest
			}
		}
		if _, _, err := (Backend{}).Run(session, request); err != nil {
			t.Fatal(err)
		}
		if len(seen.usage) != 1 || seen.usage[0].Tokens != want || increase != want {
			t.Errorf("%s: usage = %+v, increase %+v; want %+v", task, seen.usage, increase, want)
		}
		if latest == nil || latest.TotalTokens != 31000 {
			t.Errorf("%s: context = %+v, want what usage_update said", task, latest)
		}
	}
}

// chunk streams one agent_message_chunk of the message messageID to turn.
func chunk(t *testing.T, turn *turn, messageID, text string) {
	t.Helper()
	raw, err := json.Marshal(object{"sessionId": "s", "update": object{
		"sessionUpdate": "agent_message_chunk", "messageId": messageID, "content": object{"type": "text", "text": text},
	}})
	if err != nil {
		t.Fatal(err)
	}
	turn.update(raw)
}

func TestReplyIsTheLastMessageNotTheOnesBetweenTheSteps(t *testing.T) {
	var live []string
	turn := &turn{session: &Session{sessionID: "s"}, req: worker.Request{ObserveReply: func(text string) { live = append(live, text) }}}
	for _, part := range [][2]string{{"1", "I'll look"}, {"1", " first."}, {"2", "Tests pass."}, {"3", "DO"}, {"3", "NE"}} {
		chunk(t, turn, part[0], part[1])
	}
	if got, want := turn.reply(), "DONE"; got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
	turn.observeReply(turn.reply())
	if len(live) == 0 || live[len(live)-1] != turn.reply() {
		t.Errorf("live replies = %q, want the last to be the stored reply %q", live, turn.reply())
	}
	if got := turn.text.String(); got != "I'll look first.\n\nTests pass.\n\nDONE" {
		t.Errorf("text = %q, want every message kept for the notices", got)
	}
}

func TestLastMessageWithoutTextLeavesTheOneBeforeAsTheReply(t *testing.T) {
	turn := &turn{session: &Session{sessionID: "s"}}
	chunk(t, turn, "1", "I'll look.")
	chunk(t, turn, "2", "The result is DONE.")
	chunk(t, turn, "3", " \n")
	if got, want := turn.reply(), "The result is DONE."; got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
}

func TestRefusalNotesStillFollowTheLastMessage(t *testing.T) {
	var live string
	turn := &turn{session: &Session{sessionID: "s"}, req: worker.Request{ObserveReply: func(text string) { live = text }}}
	chunk(t, turn, "1", "I'll run the tests.")
	turn.refused = []refusal{{"the command `go test`", "this worker is read-only"}}
	chunk(t, turn, "2", "I could not run them.")
	want := "I could not run them.\n\nBetter Orchestrator refused the command `go test`: this worker is read-only."
	if got := turn.reply(); got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
	if live != want {
		t.Errorf("live reply = %q, want the stored reply %q", live, want)
	}
}

func TestMessageAfterAPromptEndedIsTheReplyEvenWithTheSameMessageID(t *testing.T) {
	turn := &turn{session: &Session{sessionID: "s"}}
	chunk(t, turn, "1", "First turn done.")
	turn.separate = true
	chunk(t, turn, "1", "Answer: Second question.")
	if got, want := turn.reply(), "Answer: Second question."; got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
}

func TestUnsupportedReleaseIsRefusedAtOpenNamingBoth(t *testing.T) {
	for _, release := range []string{"1.0.122-1", "1.0.125-0", "1.0.124", "1.1.0", "2.0.125"} {
		f := newFixture(t)
		copilottest.Set(t, copilottest.VersionVariable, release)
		copilottest.Set(t, copilottest.AgentVersionVariable, release)
		_, _, err := f.open(f.descriptor("gpt-6.2-sol"), "")
		if err == nil || !strings.Contains(err.Error(), release) || !strings.Contains(err.Error(), Pin) {
			t.Errorf("open with %s = %v", release, err)
		}
	}
	for _, output := range []string{"GitHub Copilot CLI 1.0.122-1.", "1.0.125-0", "GitHub Copilot CLI 1.0.124.", "GitHub Copilot CLI 1.1.0.", "GitHub Copilot CLI 1.0.0125."} {
		if err := CheckVersion(output); err == nil || !strings.Contains(err.Error(), Pin) {
			t.Errorf("CheckVersion(%q) = %v", output, err)
		}
	}
}

// Homebrew updates Copilot CLI by itself, so a later patch of the pinned
// minor line must start: 1.0.128 was refused by the exact pin.
func TestPinAndLaterPatchReleasesAreAccepted(t *testing.T) {
	for _, output := range []string{"GitHub Copilot CLI 1.0.125.", "GitHub Copilot CLI 1.0.128.\nRun 'copilot update' to check for updates.", "1.0.300"} {
		if err := CheckVersion(output); err != nil {
			t.Errorf("CheckVersion(%q) = %v", output, err)
		}
	}
	f := newFixture(t)
	copilottest.Set(t, copilottest.VersionVariable, "1.0.128")
	copilottest.Set(t, copilottest.AgentVersionVariable, "1.0.128")
	session, _, err := f.open(f.descriptor("gpt-6.2-sol"), "")
	if err != nil {
		t.Fatalf("open with 1.0.128 = %v", err)
	}
	session.Close()
}

// The policy is written before Copilot starts, for the release --version
// names; a process that reports another one did not get its skills opened.
func TestOpenRefusesAProcessWhoseReleaseDiffersFromVersionOutput(t *testing.T) {
	f := newFixture(t)
	copilottest.Set(t, copilottest.VersionVariable, "1.0.128")
	copilottest.Set(t, copilottest.AgentVersionVariable, "1.0.126")
	_, _, err := f.open(f.descriptor("gpt-6.2-sol"), "")
	if err == nil || !strings.Contains(err.Error(), "1.0.126") || !strings.Contains(err.Error(), "1.0.128") {
		t.Errorf("open = %v, want a refusal that names both releases", err)
	}
}

func TestKeptRecordHoldsTheSessionStateAndNoConfiguration(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	var seen observed
	session, _, _ = Backend{}.Run(session, seen.request(f, d, copilottest.ExitTask, t.Context()))

	records := t.TempDir()
	record, err := session.(worker.RecordKeeper).KeepRecord(t.Context(), records, "request.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record.Path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "events.jsonl") || !strings.Contains(text, "prompt: "+copilottest.ExitTask) {
		t.Errorf("the record lacks the session state: %s", text)
	}
	if strings.Contains(text, "config.json") || strings.Contains(text, "fake-token-never-copied") || strings.Contains(text, "auth-token") {
		t.Errorf("the record copied configuration or a token: %s", text)
	}
}

func TestDescribeGivesEveryCapabilityAnAnswerForBothRoles(t *testing.T) {
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		capabilities := Backend{}.Describe(Pin, role, worker.Host{})
		data, _ := json.Marshal(capabilities)
		var fields map[string]worker.Capability
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		for name, capability := range fields {
			if capability.Support == "" || capability.Support == worker.Unsupported && capability.Reason == "" {
				t.Errorf("%s %s = %+v", role, name, capability)
			}
		}
		for name, capability := range map[string]worker.Capability{
			"send now": capabilities.SendNow, "interrupt and send": capabilities.InterruptAndSend, "cancel keeps session": capabilities.CancelKeepsSession,
		} {
			if capability.Support != worker.Supported {
				t.Errorf("%s %s = %+v, want it supported", role, name, capability)
			}
		}
	}
}

func TestRefusalStopReasonNamesTheModelAndKeepsTheTextWrittenSoFar(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.RefuseTask, t.Context()))
	var refused *worker.ModelRefusedError
	if !errors.As(err, &refused) || refused.Model == "" || !strings.Contains(err.Error(), "the model "+refused.Model+" refused the request (ACP stop reason refusal)") {
		t.Fatalf("request error = %v, want a ModelRefusedError naming the model", err)
	}
	if !strings.Contains(reply, "I started, but") {
		t.Errorf("reply = %q, want the text written before the refusal", reply)
	}
}
