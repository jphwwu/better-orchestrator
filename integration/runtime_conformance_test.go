package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type runtimeConformance struct {
	runtime    worker.Runtime
	backend    func(*testing.T, string) worker.Backend
	model      string
	task       string
	firstReply string
	nextReply  string
	heldTask   string
	partial    string
}

// TestWorkerRuntimeConformance exercises the worker seam with the real adapters
// and fake executables. Core's optional interfaces have these defaults:
//
//   - ProcessEnder: no adapter process sweep. Cancel cleanup still depends on
//     StopBackgroundTerminals (TestCancelWithUnconfirmedBackgroundTerminalsLeavesTheChangesUncommitted).
//   - StopObserver: no runtime-reported stop reason. Use the normal cancel
//     resume rules (TestRuntimeOptionalBackendAndSessionDefaults and
//     TestFollowUpAfterAnEndedProcessResumesOnlyAReadOnlySession).
//   - SessionDeleter: try SessionStore without a live connection
//     (TestClosingARestoredWorkerRemovesItsStoredSessionsWithoutALiveSession).
//   - SessionStore: leave owned IDs recorded if no live deleter can remove them
//     (TestRuntimeWithoutSessionStoreKeepsOwnedSessions).
//   - AccessSession: no startup access metadata from the session
//     (TestRuntimeOptionalBackendAndSessionDefaults).
//   - SendNowSupport: no advance refusal from the adapter. Run or steering
//     determines support (TestSendNowRefusesWhatCannotGoIntoTheRunningTurn).
//   - SessionAfterStop: conservatively refuse interrupt and send
//     (TestRuntimeOptionalBackendAndSessionDefaults).
//   - ModelValidator: refuse an explicit reviewer lookup when the adapter
//     requires one, and skip the restart catalog preflight
//     (TestRuntimeOptionalBackendAndSessionDefaults).
//   - Describer: report that the runtime does not describe its capabilities
//     (TestRuntimeOptionalBackendAndSessionDefaults).
//   - RecordKeeper: finish the request without a runtime record
//     (TestRuntimeOptionalBackendAndSessionDefaults).
//   - SpentSessionRetainer: use the base-only wait and close rules tested here.
func TestWorkerRuntimeConformance(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []runtimeConformance{
		{
			runtime: worker.Codex,
			backend: func(t *testing.T, executable string) worker.Backend {
				t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
				return &codex.Backend{Binary: scriptedAppServerLauncher(t, t.TempDir(), executable)}
			},
			task: independent, firstReply: "Independent session ready.", nextReply: "Independent session still available.",
			heldTask: sendNowUnconfirmedTask, partial: partialReply,
		},
		{
			runtime: worker.ClaudeCode,
			backend: func(t *testing.T, _ string) worker.Backend {
				fakeClaudeWithSessionTotals(t)
				// The read-only launcher requires a runtime temp root outside the checkout.
				t.Setenv("TMPDIR", t.TempDir())
				return claudecode.Backend{}
			},
			task: "Review the checkout.", firstReply: "Reviewed with --session-id.", nextReply: "Reviewed with --resume.",
			heldTask: "Hold the conformance turn.", partial: "Conformance partial.",
		},
		{
			runtime: worker.OpenCode,
			backend: func(t *testing.T, executable string) worker.Backend {
				t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", executable)
				t.Setenv("XDG_DATA_HOME", t.TempDir())
				t.Setenv("OPENCODE_DB", ":memory:")
				return opencode.Backend{}
			},
			model: "opencode/default-reviewer", task: recallTask, firstReply: "earlier prompts: []",
			// A reused session recalls the earlier prompt, which differs by scenario.
			nextReply: "earlier prompts: [\"",
			heldTask:  "Wait for cancel.", partial: "Working on the first request.",
		},
		{
			runtime: "copilot",
			backend: func(t *testing.T, executable string) worker.Backend {
				copilot.EnableForTest(t)
				copilottest.Install(t, executable)
				return copilot.Backend{}
			},
			model: "gpt-6.2-sol", task: "Review the checkout.", firstReply: "Answer: Review the checkout.", nextReply: "Answer: Review the checkout.",
			heldTask: copilottest.WaitTask, partial: "Waiting.",
		},
	} {
		t.Run(string(fixture.runtime), func(t *testing.T) {
			if goruntime.GOOS != "darwin" && (fixture.runtime == worker.ClaudeCode || fixture.runtime == worker.OpenCode) {
				t.Skip("requires the macOS sandbox")
			}
			for _, scenario := range []struct {
				name string
				run  func(*conformanceWorker)
			}{
				{"reuse", func(f *conformanceWorker) {
					f.complete(f.firstReply)
					first := f.session
					f.idleWake()
					f.complete(f.nextReply)
					if f.session != first {
						f.t.Error("the second request replaced a usable session")
					}
				}},
				{"forced reopen", func(f *conformanceWorker) {
					f.complete(f.firstReply)
					first := f.session
					f.session = worker.PrepareSessionForRequest(f.session, true)
					if f.session != nil {
						f.t.Fatal("forced reopen kept a session handle")
					}
					f.complete(f.firstReply)
					if f.session == first {
						f.t.Error("the replacement reused the original handle")
					}
				}},
				{"sender cancel", func(f *conformanceWorker) {
					f.heldTurn(false)
					// The follow-up can reuse a surviving session or open a replacement.
					f.complete(f.firstReply, f.nextReply)
				}},
				{"service shutdown", func(f *conformanceWorker) { f.heldTurn(true) }},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					f := newConformanceWorker(t, fixture, executable)
					scenario.run(f)
				})
			}
		})
	}
	t.Run("base-only session", testBaseSessionLifecycle)
}

type conformanceWorker struct {
	runtimeConformance
	t          *testing.T
	backend    worker.Backend
	descriptor worker.Descriptor
	service    context.Context
	stop       context.CancelFunc
	session    worker.Session
	turns      int
}

func newConformanceWorker(t *testing.T, fixture runtimeConformance, executable string) *conformanceWorker {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service, stop := context.WithTimeout(t.Context(), 15*time.Second)
	state := t.TempDir()
	f := &conformanceWorker{
		runtimeConformance: fixture, t: t, backend: fixture.backend(t, executable), service: service, stop: stop,
		descriptor: worker.Descriptor{Runtime: fixture.runtime, Role: worker.ReadOnly, Repository: checkout, ModelSettings: worker.ModelSettings{Model: fixture.model}, RuntimeHome: filepath.Join(state, "home", "worker"), StateDirectories: []string{state}},
	}
	t.Cleanup(func() {
		stop()
		if f.session != nil {
			f.session.Close()
		}
	})
	if f.backend.PreparesAtStart() {
		startup, cancel := context.WithTimeout(service, 10*time.Second)
		defer cancel()
		f.session, _, err = f.backend.Open(service, startup, f.descriptor, checkout, "")
		if err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *conformanceWorker) idleWake() {
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	f.session = worker.WaitForSessionWork(f.service, f.session, wake)
}

func (f *conformanceWorker) run(task string, cancel context.Context, observeReply func(string)) (string, error) {
	f.turns++
	req := worker.Request{
		RequestID: fmt.Sprintf("turn-%d", f.turns), Task: task, Service: f.service, Cancel: cancel,
		Descriptor: f.descriptor, Checkout: f.descriptor.Repository, Approvals: &runtime.ApprovalObserver{},
		ObserveReply: observeReply, ObserveTool: func(runtime.ToolUpdate) {},
	}
	f.session = worker.PrepareSessionForRequest(f.session, false)
	session, reply, err := f.backend.Run(f.session, req)
	f.session = session
	return reply, err
}

func (f *conformanceWorker) complete(want ...string) {
	f.t.Helper()
	reply, err := f.run(f.task, f.t.Context(), func(string) {})
	matches := slices.ContainsFunc(want, func(text string) bool { return strings.Contains(reply, text) })
	if err != nil || f.session == nil || !matches || strings.Contains(reply, f.partial) {
		f.t.Fatalf("completed turn = %q, %v, session %T, want a reply containing one of %q and excluding %q", reply, err, f.session, want, f.partial)
	}
}

func (f *conformanceWorker) heldTurn(shutdown bool) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(f.t.Context())
	defer cancel()
	seen := false
	reply, err := f.run(f.heldTask, ctx, func(reply string) {
		if strings.Contains(reply, f.partial) {
			seen = true
			if shutdown {
				f.stop()
			} else {
				cancel()
			}
		}
	})
	if !seen || !strings.Contains(reply, f.partial) {
		f.t.Errorf("held turn did not keep partial output %q: reply %q, error %v", f.partial, reply, err)
	}
	if shutdown {
		if !errors.Is(err, worker.ErrInterrupted) {
			f.t.Errorf("shutdown error = %v, want ErrInterrupted", err)
		}
	} else if err != nil {
		f.t.Errorf("sender cancel error = %v, want no runtime error", err)
	}
}

type baseConformanceSession struct {
	reusable   bool
	waitResult bool
	waits      int
	closes     int
}

func (s *baseConformanceSession) Close()                         { s.closes++ }
func (s *baseConformanceSession) Reusable() bool                 { return s.reusable }
func (s *baseConformanceSession) StopBackgroundTerminals() error { return nil }
func (s *baseConformanceSession) WaitForWork(<-chan struct{}) bool {
	s.waits++
	return s.waitResult
}

func testBaseSessionLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wake := make(chan struct{})
	ready := &baseConformanceSession{reusable: true, waitResult: true}
	if got := worker.WaitForSessionWork(ctx, ready, wake); got != ready || ready.waits != 1 || ready.closes != 0 {
		t.Fatalf("ordinary ready wait returned %v with %d waits and %d closes", got, ready.waits, ready.closes)
	}
	spent := &baseConformanceSession{}
	if got := worker.WaitForSessionWork(ctx, spent, wake); got != nil || spent.waits != 1 || spent.closes != 1 {
		t.Fatalf("ordinary spent wait returned %v with %d waits and %d closes", got, spent.waits, spent.closes)
	}
	spent = &baseConformanceSession{}
	if got := worker.PrepareSessionForRequest(spent, false); got != nil || spent.closes != 1 {
		t.Fatalf("ordinary spent dispatch returned %v with %d closes", got, spent.closes)
	}
	if got := worker.WaitForSessionWork(ctx, nil, wake); got != nil {
		t.Fatalf("shutdown without a session returned %v", got)
	}
}

// TestWorkerRuntimePolicyConformance checks what the four adapters report
// before the service starts a runtime process.
func TestWorkerRuntimePolicyConformance(t *testing.T) {
	const copilotRuntime worker.Runtime = "copilot"
	registry := worker.NewRegistry()
	for _, fixture := range []struct {
		runtime       worker.Runtime
		backend       worker.Backend
		model         string
		badEffort     string
		effortRefusal string
		change        worker.ModelChange
		checksCatalog bool
		checks        worker.ModelChecks
		hasPicker     bool
		countsOnly    bool
	}{
		{worker.Codex, &codex.Backend{}, "astra", "unsupported", "unsupported reasoning effort", worker.ModelChange{InSession: true}, false, worker.ModelChecks{}, true, true},
		{worker.OpenCode, opencode.Backend{}, "opencode/default-reviewer", " ", "reasoning effort must not be empty",
			worker.ModelChange{ReopenMissingModel: "specify an OpenCode model as provider/model"}, true, worker.ModelChecks{AtStart: true}, false, false},
		{worker.ClaudeCode, claudecode.Backend{}, "", "high", "Claude Code uses its configured model and reasoning settings", worker.ModelChange{}, false, worker.ModelChecks{}, false, false},
		{copilotRuntime, copilot.Backend{}, "gpt-6.2-sol", " ", "reasoning effort must not be empty",
			worker.ModelChange{ReopenMissingModel: "specify a Copilot model ID such as gpt-6.2-sol"}, true, worker.ModelChecks{AtStart: true, BeforeRestart: true}, false, false},
	} {
		registry.Register(fixture.runtime, fixture.backend)
		t.Run(string(fixture.runtime), func(t *testing.T) {
			validator, ok := fixture.backend.(worker.StartModelValidator)
			if !ok {
				t.Fatal("adapter does not validate start model settings")
			}
			if err := validator.ValidateStartModel(fixture.model, nil); err != nil {
				t.Fatalf("valid start model was refused: %v", err)
			}
			if err := validator.ValidateStartModel("", &fixture.badEffort); err == nil || !strings.HasPrefix(err.Error(), fixture.effortRefusal) {
				t.Errorf("effort refusal = %v, want %q", err, fixture.effortRefusal)
			}

			var change worker.ModelChange
			if changer, ok := fixture.backend.(worker.ModelChangeSupport); ok {
				change = changer.ModelChange()
			}
			if change != fixture.change {
				t.Errorf("model change = %+v, want %+v", change, fixture.change)
			}
			var checks worker.ModelChecks
			if policy, ok := fixture.backend.(worker.ModelCheckSupport); ok {
				checks = policy.ModelChecks()
			}
			if checks != fixture.checks {
				t.Errorf("model checks = %+v, want %+v", checks, fixture.checks)
			}
			if _, ok := fixture.backend.(worker.ModelValidator); ok != fixture.checksCatalog {
				t.Errorf("live catalog validation available = %t, want %t", ok, fixture.checksCatalog)
			}
			if _, ok := fixture.backend.(worker.ModelPicker); ok != fixture.hasPicker {
				t.Errorf("model picker available = %t, want %t", ok, fixture.hasPicker)
			}
			counter, ok := fixture.backend.(worker.UnthrottledCommands)
			if countsOnly := ok && counter.CountCommandsWithoutWaiting(); countsOnly != fixture.countsOnly {
				t.Errorf("heavy command counting without waiting = %t, want %t", countsOnly, fixture.countsOnly)
			}
		})
	}

	codexBackend, err := registry.Lookup(worker.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if refresher, ok := codexBackend.(worker.PlanLimitsRefresher); !ok || refresher.RefreshPlanLimits() {
		t.Fatal("Codex should refresh plan limits only when it already has a session")
	}
	opencodeBackend, err := registry.Lookup(worker.OpenCode)
	if err != nil {
		t.Fatal(err)
	}
	if provider, note := opencodeBackend.(worker.ProviderSignIn).SignInProvider("opencode/default-reviewer"); provider != "opencode" || note == "" {
		t.Errorf("OpenCode sign-in provider = %q, note = %q", provider, note)
	}
	if _, err := registry.Lookup(copilotRuntime); err == nil {
		t.Fatal("registry offered Copilot CLI with the switch closed")
	}
	copilot.EnableForTest(t)
	copilotBackend, err := registry.Lookup(copilotRuntime)
	if err != nil {
		t.Fatal(err)
	}
	restrictor := copilotBackend.(worker.StartRestrictor)
	if restrictions := restrictor.StartRestrictions(worker.ReadOnly); restrictions.Role != nil || restrictions.GitHubRead == nil {
		t.Errorf("Copilot CLI read-only restrictions = %+v", restrictions)
	}
	if restrictions := restrictor.StartRestrictions(worker.Writing); !errors.Is(restrictions.Role, copilot.ErrWriters) {
		t.Errorf("Copilot CLI writer refusal = %v", restrictions.Role)
	}
	if home := copilotBackend.(worker.SessionHome).SessionHome("state", "worker-a"); home != filepath.Join("state", "copilot-home", "worker-a") {
		t.Errorf("Copilot CLI session home = %q", home)
	}
}
