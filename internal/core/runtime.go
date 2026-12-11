package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type Runtime string

const (
	RuntimeCodex      Runtime = "codex"
	RuntimeOpenCode   Runtime = "opencode"
	RuntimeClaudeCode Runtime = "claude-code"
	// RuntimeCopilot is GitHub's Copilot CLI over ACP. It is offered only
	// while copilot.Enabled, which no build of main is (internal/copilot).
	RuntimeCopilot Runtime = "copilot"
)

func (r Runtime) orDefault() Runtime {
	if r == "" {
		return RuntimeCodex
	}

	return r
}

func (r Runtime) Label() string {
	switch r.orDefault() {
	case RuntimeCodex:
		return "Codex"
	case RuntimeOpenCode:
		return "OpenCode"
	case RuntimeClaudeCode:
		return "Claude Code"
	case RuntimeCopilot:
		return "Copilot CLI"
	default:
		return string(r)
	}
}

func (r Runtime) validateStart(input StartInput) error {
	switch r {
	case RuntimeCodex:
		return nil
	case RuntimeClaudeCode:
		if input.Model != "" || input.Effort != nil {
			return errors.New("Claude Code uses its configured model and reasoning settings")
		}

		return nil
	case RuntimeOpenCode:
		if input.Effort != nil && strings.TrimSpace(*input.Effort) == "" {
			return errors.New("reasoning effort must not be empty")
		}
		if input.Model != "" {
			if err := opencode.ValidateModelName(input.Model); err != nil {
				return err
			}
		}

		return nil
	case RuntimeCopilot:
		if !copilot.Enabled() {
			return unsupportedRuntime(r)
		}
		if input.Effort != nil && strings.TrimSpace(*input.Effort) == "" {
			return errors.New("reasoning effort must not be empty")
		}
		if input.Model != "" {
			return copilot.ValidateModelName(input.Model)
		}

		return nil
	default:
		return unsupportedRuntime(r)
	}
}

// unsupportedRuntime refuses a runtime this build does not offer.
func unsupportedRuntime(r Runtime) error {
	return fmt.Errorf("unsupported worker runtime %q", r)
}

// errCopilotWriter refuses a Copilot writer: it would run without the Git
// broker and Copilot's sandbox, which tickets 03 and 04 of the Copilot
// runtime build.
var errCopilotWriter = errors.New("Copilot CLI workers are read-only for now: writing workers come with ticket 04 of the Copilot runtime " +
	"(Git rules and sandbox); start a read-only worker or use another runtime")

// copilotHomes is the directory below the state directory that holds the
// COPILOT_HOME of every Copilot CLI worker.
const copilotHomes = "copilot-home"

// copilotScratch is the directory below the state directory that holds
// the throwaway sessions of Copilot's model list and model check. A start
// of the service removes what a crash left there.
const copilotScratch = "copilot-scratch"

// copilotBackend is the Copilot CLI backend of the service.
func (s *Service) copilotBackend() copilot.Backend {
	return copilot.Backend{Scratch: filepath.Join(s.stateDir, copilotScratch)}
}

// removeCopilotScratch removes the throwaway Copilot sessions a crashed
// service left behind.
func (s *Service) removeCopilotScratch() {
	if err := os.RemoveAll(filepath.Join(s.stateDir, copilotScratch)); err != nil {
		log.Printf("remove leftover throwaway Copilot CLI sessions: %v", err)
	}
}

// copilotHome is the COPILOT_HOME of a Copilot CLI worker, which the service
// owns: it goes with the worker's stored sessions.
func (s *Service) copilotHome(workerID string) string {
	return filepath.Join(s.stateDir, copilotHomes, workerID)
}

// backendFor resolves the backend for a runtime, treating an omitted value
// as Codex like the rest of the service.
func (s *Service) backendFor(runtime Runtime) (worker.Backend, error) {
	return s.backends.Lookup(worker.Runtime(runtime.orDefault()))
}

// requestFailed reports whether a runtime's run of a request failed. A run
// the service's shutdown interrupted did not: recovery continues it.
func requestFailed(runErr error) bool {
	return runErr != nil && !errors.Is(runErr, worker.ErrInterrupted)
}

// workerDescriptor describes a worker to its backend, with the directories
// outside its checkout it may read. It checks the read paths on disk, so
// call it without holding s.mu.
func (s *Service) workerDescriptor(w Worker) worker.Descriptor {
	return s.describeWorker(w, s.readDirectories(w))
}

func (s *Service) describeWorker(w Worker, readDirectories []string) worker.Descriptor {
	descriptor := worker.Descriptor{
		Runtime:      worker.Runtime(w.Runtime.orDefault()),
		Role:         worker.Role(w.Role),
		AskApprovals: w.AskApprovals,
		NoQuestions:  w.NoQuestions,
		Repository:   w.Repository,
		Model:        w.ModelSettings.Model,
		Effort:       w.ModelSettings.Effort,
	}
	if w.Role == writing {
		descriptor.Commit, descriptor.CommitConvention = w.Commit, w.CommitConvention
		descriptor.EnvFile, descriptor.LocalhostPorts = w.EnvFile, slices.Clone(w.AllowLocalhost)
		descriptor.SimulatorTests = w.SimulatorTests
	}
	if w.Worktree != nil {
		descriptor.BaseCommit = w.Worktree.BaseCommit
		if !w.Worktree.Restored {
			descriptor.MergeBase = w.Worktree.MergeBaseRef
			if descriptor.MergeBase == "" && strings.HasPrefix(w.Worktree.BaseRef, "refs/") {
				descriptor.MergeBase = w.Worktree.BaseRef
			}
			if descriptor.MergeBase == "" {
				descriptor.MergeBase = w.Worktree.BaseCommit
			}
		}
		descriptor.CommonGitDir = w.Worktree.CommonDir
		descriptor.GitDir = w.Worktree.GitDir
		descriptor.Branch = w.Worktree.Branch
	}
	if descriptor.Runtime == worker.Runtime(RuntimeCopilot) {
		descriptor.RuntimeHome = s.copilotHome(w.ID)
	}
	descriptor.ReadDirectories = readDirectories
	descriptor.StateDirectories = s.stateDirectories()

	return descriptor
}

func (s *Service) runWorkerRequest(run *workerRun, request *requestRun, selected Runtime, session worker.Session, checkout string) worker.Session {
	backend, err := s.backendFor(selected)
	if err != nil {
		// Admission validation rejects unknown runtimes before execution.
		s.complete(run, request, "", err)
		return nil
	}

	if err := s.recordRequestRevision(run, request, checkout); err != nil {
		s.complete(run, request, "", fmt.Errorf("record request revision: %w", err))
		return session
	}

	req, change := s.backendRequest(run, request, checkout)
	session, reply, err := backend.Run(session, req)
	s.releaseRequestHolds(request)
	s.keepRuntimeRecord(run, request, session, err)
	s.awaitSendNow(request)
	if session != nil {
		// Only the first session after a restart resumes the stored one.
		s.mu.Lock()
		run.resumeStoredSession = false
		s.mu.Unlock()
	}
	// A process the worker left running could change the worktree
	// after the last check, so it ends first.
	processesEnded := true
	if ender, ok := session.(worker.ProcessEnder); ok && session != nil {
		if endErr := ender.EndWorkerProcesses(); endErr != nil {
			processesEnded = false
			s.blockWIP(request, "Better Orchestrator could not confirm that every process of the worker ended")
			err = errors.Join(err, endErr)
			log.Printf("end the processes of worker %s: %v", run.worker.ID, endErr)
			s.approvalObserver(run, request).Denied("", runtime.Operation{
				ItemID: "worker-processes", Kind: "worker processes", Command: endErr.Error(),
				Purpose: "End every process the worker started", Rights: "None",
			}, "Better Orchestrator could not confirm that every process of the worker ended. A process left running "+
				"can still change the worktree; check it before you merge, "+
				"and close the worker.")
		}
	}
	err = errors.Join(err, s.quarantineNestedRepositories(run, request))
	err = s.discardRejectedModelChange(run, change.pending, err)
	session, err = s.endRejectedStart(run, request, session, err, processesEnded)

	s.expireApprovals(request)
	if errors.Is(err, worker.ErrInterrupted) {
		if request.isCanceled() {
			// The sender's cancellation wins over the shutdown.
			err = nil
		} else {
			// Keep the request in progress. Recovery marks it interrupted
			// after the restart, and the saved reply and excerpts continue it.
			s.mu.Lock()
			if request.progressTimer != nil {
				request.progressTimer.Stop()
			}
			stopSilenceWatchLocked(run, request)
			s.persistProgress(run, request)
			s.mu.Unlock()
			return session
		}
	}
	if session == nil {
		if request.isCanceled() {
			err = nil
		}
		s.saveCanceledWIP(run, request)
		s.saveFailedWIP(run, request, err)
		s.complete(run, request, reply, err)
		return nil
	}
	if s.finishTurn(run, request, session, reply, err) {
		return session
	}

	return nil
}

// backendRequest assembles one turn's execution inputs for a backend. The
// closures keep the backend away from orchestrator state.
// committedTrustedCommands reads a writing worker's list of trusted commands
// from the commit its worktree was created from. A worktree rebuilt after a
// crash has no recorded base commit: its base is the branch tip, which the
// worker can have written, so it gets no list.
func committedTrustedCommands(ctx context.Context, w Worker, checkout string) (worker.TrustedCommands, error) {
	if w.Role != writing || w.Worktree == nil || w.Worktree.Restored || w.Worktree.BaseCommit == "" {
		return worker.TrustedCommands{}, nil
	}
	return worker.CommittedTrustedCommands(ctx, checkout, w.Worktree.BaseCommit)
}

// trustedCommandsTimeout bounds reading a repository's trusted commands.
const trustedCommandsTimeout = 10 * time.Second

func (s *Service) backendRequest(run *workerRun, request *requestRun, checkout string) (worker.Request, workerModelChange) {
	current, change := s.workerModelChange(run, request)
	s.mu.Lock()
	snapshot := run.worker
	retire := run.worker.ownedSessions()
	resumeStored := run.resumeStoredSession
	s.mu.Unlock()

	// The read directories are checked before the request's worker processes start.
	descriptor := s.workerDescriptor(snapshot)
	if resumeStored {
		descriptor.ResumeSessionID = snapshot.NativeSessionID
		descriptor.ResumeMissesRequests = len(snapshot.AbandonedSessionIDs) != 0
	}
	ctx, cancel := context.WithTimeout(s.context, trustedCommandsTimeout)
	trusted, err := committedTrustedCommands(ctx, snapshot, checkout)
	cancel()
	if err != nil {
		log.Printf("read the trusted commands of worker %s: %v", snapshot.ID, err)
	}
	s.mu.Lock()
	request.trusted = trusted
	s.mu.Unlock()
	simulatorTests := committedSimulatorTests(s.context, snapshot, checkout)

	recordSession := func(opened string, abandoned []string) error {
		s.mu.Lock()
		defer s.mu.Unlock()

		updated := run.worker
		updated.NativeSessionID = opened
		updated.AbandonedSessionIDs = slices.Clone(abandoned)
		updated.NativeSessionRevision++
		if err := s.persist(updated, request.request); err != nil {
			return fmt.Errorf("record OpenCode session ownership: %w", err)
		}

		run.worker = updated
		return nil
	}
	// A session reopened during the request is recorded as soon as the
	// backend creates it, with every session owned so far kept for removal,
	// so a shutdown before the superseded sessions are retired leaks none.
	// While a resume is pending, the session to resume stays the worker's
	// and a fresh one is only owned: the backend decides after the open
	// whether the old session is gone (RecordSession on the request).
	resume := descriptor.ResumeSessionID
	descriptor.RecordSession = func(id string) error {
		if resume != "" && id != resume {
			owned := slices.DeleteFunc(slices.Clone(retire), func(owned string) bool { return owned == resume })
			if id != "" {
				owned = append(owned, id)
			}
			return recordSession(resume, owned)
		}
		return recordSession(id, slices.DeleteFunc(slices.Clone(retire), func(owned string) bool { return owned == id }))
	}

	tests := testObservations{}
	return worker.Request{
		WorkerID:       snapshot.ID,
		RequestID:      request.request.RequestID,
		Task:           request.request.Revision.task(snapshot.DiffBase.preamble() + request.request.Task + runSentNowNotes(request.request)),
		Service:        s.context,
		Cancel:         request.cancelContext,
		Descriptor:     descriptor,
		Checkout:       checkout,
		History:        s.conversationBefore(run, request.request.Sequence),
		Current:        current,
		Requested:      change.settings,
		Verify:         change.verify,
		Approvals:      s.approvalObserver(run, request),
		Questions:      s.questionObserver(run, request),
		Steering:       request.steering,
		ObservePrompt:  func() { s.watchModelSilence(run, request) },
		ObserveEvent:   func() { s.noteModelEvent(run, request) },
		HeavySlotGate:  s.heavySlotGate(run, request),
		SimulatorTests: simulatorTests,
		ObserveTool: func(update runtime.ToolUpdate) {
			if snapshot.Runtime.orDefault() == RuntimeCodex {
				s.countCodexCommand(run, request, update)
			}
			var tested RequestRevision
			if snapshot.Worktree != nil {
				tested = tests.observe(request.cancelContext, snapshot, update)
			}
			s.recordToolUpdate(run, request, update, tested)
			s.checkNestedRepositoriesAfter(run, request, update)
		},
		ObserveThinking: func(update runtime.ThinkingUpdate) {
			s.recordThinking(run, request, update)
		},
		ObserveReply: func(text string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			request.request.Reply = text
			s.scheduleProgressSave(run, request)
		},
		ObserveModel: func(model string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			run.worker.EffectiveModel = model
			s.scheduleProgressSave(run, request)
		},
		ObserveProvider: func(provider, model string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			run.worker.Provider = provider
			if model != "" {
				run.worker.EffectiveModel = model
			}
			s.scheduleProgressSave(run, request)
		},
		ObserveAccess: func(provider, model string, access worker.Access) {
			s.mu.Lock()
			defer s.mu.Unlock()
			run.setOpenCodeAccess(provider, model, access, s.providerQuotaPath)
			s.refreshCopilotQuota(run)
		},
		ObserveUsage:        func(update worker.UsageUpdate) { s.recordWorkerUsage(run, update) },
		ObserveRequestUsage: func(usage worker.RequestUsage) { s.recordRequestUsage(run, request, usage) },
		RetireSessions:      retire,
		RecordSession:       recordSession,
	}, change
}
