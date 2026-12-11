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
	if len(starts) != 1 || starts[0].Home != f.home {
		t.Fatalf("Copilot starts = %+v, want one process with COPILOT_HOME %s", starts, f.home)
	}
	if !slices.Equal(starts[0].Args, []string{"--acp", "--no-auto-update", "--disable-builtin-mcps"}) {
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
			set = append(set, "prompt")
		}
	}
	want := []string{"model=claude-opus-5.5", "reasoning_effort=high", "allow_all=off", "mode=agent", "prompt"}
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
	for _, part := range []string{"You are a read-only Better Orchestrator worker.", readOnlyRule, history, "New request:\nContinue."} {
		if !strings.Contains(first, part) {
			t.Errorf("the first prompt lacks %q:\n%s", part, first)
		}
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
			t.Setenv(copilottest.ChildVariable, child)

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

func TestReadOnlyWorkerThatAsksToRunGoTestEndsTheRequestNamingIt(t *testing.T) {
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
	if !strings.Contains(reply, "refused the command `go test ./...`") {
		t.Errorf("the reply does not name the refused command: %q", reply)
	}
	refused := slices.ContainsFunc(seen.tools, func(update runtime.ToolUpdate) bool {
		return update.Call == "go test ./..." && update.Refusal != "" && update.Kind == "exec"
	})
	if !refused {
		t.Errorf("no step names go test as refused: %+v", seen.tools)
	}

	var answer string
	for _, entry := range f.entries() {
		if entry.Method == "" && entry.Result != nil && strings.Contains(string(entry.Result), "optionId") {
			answer = string(entry.Result)
		}
	}
	if !strings.Contains(answer, `"reject_once"`) {
		t.Errorf("permission answer = %s", answer)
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

// A cancel ends the process at once; the request reports no final tokens,
// and the next request runs in a new process with excerpts.
func TestCancelEndsTheProcessWithinASecondAndTheNextRequestStartsANewOne(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	pid := f.starts()[0].PID

	cancelRequest, cancel := context.WithCancel(t.Context())
	var seen observed
	request := seen.request(f, d, copilottest.WaitTask, cancelRequest)
	replied := make(chan struct{})
	request.ObserveReply = func(string) {
		select {
		case <-replied:
		default:
			close(replied)
		}
	}
	done := make(chan error, 1)
	var spent worker.Session
	go func() {
		var err error
		spent, _, err = Backend{}.Run(session, request)
		done <- err
	}()
	<-replied
	canceledAt := time.Now()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("canceled request = %v", err)
	}
	waitGone(t, pid, time.Second)
	if elapsed := time.Since(canceledAt); elapsed > time.Second {
		t.Fatalf("the cancel took %s", elapsed)
	}
	if spent.Reusable() || slices.ContainsFunc(seen.usage, func(usage worker.RequestUsage) bool { return usage.Final }) {
		t.Fatalf("after the cancel: reusable %v, usage %+v", spent.Reusable(), seen.usage)
	}

	next := seen.request(f, d, "Continue.", t.Context())
	next.History = "Earlier requests: one was canceled."
	reopened, reply, err := Backend{}.Run(spent, next)
	if err != nil || !strings.Contains(reply, "Answer: Continue.") {
		t.Fatalf("next request = %q, %v", reply, err)
	}
	defer reopened.Close()
	if starts := f.starts(); len(starts) != 2 {
		t.Fatalf("starts = %d", len(starts))
	}
	if prompts := f.prompts(); !strings.Contains(prompts[len(prompts)-1], "one was canceled") {
		t.Errorf("no excerpts after the cancel: %q", prompts[len(prompts)-1])
	}
}

func TestReleaseOtherThanThePinIsRefusedAtOpenNamingBoth(t *testing.T) {
	for _, release := range []string{"1.0.122-1", "1.0.125-0"} {
		f := newFixture(t)
		t.Setenv(copilottest.AgentVersionVariable, release)
		_, _, err := f.open(f.descriptor("gpt-6.2-sol"), "")
		if err == nil || !strings.Contains(err.Error(), release) || !strings.Contains(err.Error(), Pin) {
			t.Errorf("open with %s = %v", release, err)
		}
	}
	for _, output := range []string{"GitHub Copilot CLI 1.0.122-1.", "1.0.125-0"} {
		if err := CheckVersion(output); err == nil || !strings.Contains(err.Error(), Pin) {
			t.Errorf("CheckVersion(%q) = %v", output, err)
		}
	}
	if err := CheckVersion("GitHub Copilot CLI 1.0.124-3."); err != nil {
		t.Errorf("the pin was refused: %v", err)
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
		if capabilities.SendNow.Support != worker.Unsupported || capabilities.InterruptAndSend.Support != worker.Unsupported {
			t.Errorf("%s: Send now and interrupt & send must be refused until ticket 05: %+v", role, capabilities)
		}
	}
}
