package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type Runtime string

const (
	RuntimeCodex      Runtime = "codex"
	RuntimeOpenCode   Runtime = "opencode"
	RuntimeClaudeCode Runtime = "claude-code"
	// RuntimeCopilot is GitHub's Copilot CLI over ACP.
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

// backendFor resolves the backend for a runtime, treating an omitted value
// as Codex like the rest of the service.
func (s *Service) backendFor(runtime Runtime) (worker.Backend, error) {
	return s.backends.Lookup(worker.Runtime(runtime.orDefault()))
}

func (s *Service) runtimeModelChange(runtime Runtime) worker.ModelChange {
	// A restored worker can still have a policy when its runtime is unavailable.
	backend := s.backends.Registered(worker.Runtime(runtime.orDefault()))
	if support, ok := backend.(worker.ModelChangeSupport); ok {
		return support.ModelChange()
	}
	return worker.ModelChange{}
}

func (s *Service) runtimeModelChecks(runtime Runtime) worker.ModelChecks {
	backend := s.backends.Registered(worker.Runtime(runtime.orDefault()))
	if support, ok := backend.(worker.ModelCheckSupport); ok {
		return support.ModelChecks()
	}
	return worker.ModelChecks{}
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
	descriptor := w.startSettings().descriptor()
	descriptor.Repository = w.Repository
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
	if home, ok := s.backends.Registered(worker.Runtime(w.Runtime.orDefault())).(worker.SessionHome); ok {
		descriptor.RuntimeHome = home.SessionHome(s.stateDir, w.ID)
	}
	if w.Role == writing || w.Runtime.orDefault() == RuntimeCopilot {
		descriptor.OwnerDirectory = runtimeowner.Directory(s.stateDir, w.ID)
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
	var reply string
	if req.Descriptor.ProjectOnly && selected != RuntimeCopilot {
		err = errors.New("project_only requires an isolated Copilot CLI worker; start a new worker")
	} else if err = s.reserveRunStart(run, request); err == nil {
		session, reply, err = backend.Run(session, req)
	}
	reply, err = s.finishRuntimeOutput(request, reply, err)
	if err == nil && !request.budgetReserved && session != nil && session.Reusable() && s.asksForVerdictAgain(run, request, reply) {
		session, reply, err = backend.Run(session, s.verdictAgainRequest(request, req))
		reply, err = s.finishRuntimeOutput(request, reply, err)
	}
	if session == nil && err != nil {
		// Before anything reads the worktree: the half-started runtime may
		// still write to it.
		if holdErr := s.settleFailedOpen(run, request); holdErr != nil {
			s.blockWIP(request, heldWorktreeReason)
			err = errors.Join(err, holdErr)
		}
	}
	s.releaseRequestHolds(request)
	// What the worker's processes can still write is not read before they ended.
	_, recordLast := session.(worker.WorktreeHolder)
	if !recordLast {
		s.keepRuntimeRecord(run, request, session, err, nil)
	}
	s.awaitSendNow(request)
	if session != nil {
		// Only the first session after a restart resumes the stored one.
		s.mu.Lock()
		run.resumeStoredSession = false
		s.mu.Unlock()
	}
	// A process the worker left running could change the worktree
	// after the last check, so it ends first.
	s.holdWorktree(run, session, false)
	var unconfirmed error
	if ender, ok := session.(worker.ProcessEnder); ok && session != nil {
		if endErr := ender.EndWorkerProcesses(); endErr != nil {
			unconfirmed = endErr
			s.holdWorktree(run, session, true)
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
	if recordLast {
		s.keepRuntimeRecord(run, request, session, err, unconfirmed)
	}
	err = errors.Join(err, s.quarantineNestedRepositories(run, request))
	err = s.discardRejectedModelChange(run, change.pending, err)
	session, err = s.endRejectedStart(run, request, session, err, unconfirmed == nil)
	s.finishBudgetStart(request, err == nil && !request.isCanceled())

	s.expireApprovals(request)
	s.mu.Lock()
	request.output = runtimeOutput{}
	s.mu.Unlock()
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
			s.persistProgress(request)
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

// asksForVerdictAgain reports whether a reviewer or verifier ended its turn
// without a readable verdict, and keeps what it wrote. The request goes on
// with one more turn in the same session, so its links, its cancel and its
// cost stay those of one request.
func (s *Service) asksForVerdictAgain(run *workerRun, request *requestRun, reply string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.worker.ReviewOf == "" || strings.HasPrefix(run.worker.ReviewOf, jointScopePrefix) || request.isCanceled() || s.context.Err() != nil || !request.request.lacksVerdict(reply) {
		return false
	}
	request.malformedVerdict = malformedReplyExcerpt(reply)
	return true
}

// verdictAgainRequest is the turn that asks for the verdict again. Copilot's
// credits come per turn and replace the request's, so the first turn's count
// is added to them.
func (s *Service) verdictAgainRequest(request *requestRun, first worker.Request) worker.Request {
	s.mu.Lock()
	var before *worker.Credits
	if request.request.Cost != nil {
		before = request.request.Cost.Credits.Clone()
	}
	s.mu.Unlock()

	again := first
	// A process that ended meanwhile can be replaced by one with a fresh
	// session (Copilot CLI), which must not judge a change it never saw. So
	// the turn carries the whole task.
	again.Task = verdictAgainTask + first.Task
	if before != nil {
		again.RecordCopilotCredits = func(sessionID string, state worker.SessionCredits, usage worker.RequestUsage) error {
			if usage.Credits != nil {
				usage.Credits = sumCredits(before, usage.Credits)
			}
			return first.RecordCopilotCredits(sessionID, state, usage)
		}
	}
	return again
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

// readPathsLimit tells a worker that its read paths are the only directories
// outside the repository it can read.
const readPathsLimit = "Other paths, including the parent directories of these, are not readable: do not list or probe them."

// workerReadPathsNotice names the directories outside the repository a worker
// may read, so it does not look for them by trial. A review panel's members
// get the list from reviewReadPathsPrompt instead. A Codex worker gets none:
// its sandbox reads every file, so the note would be false.
func workerReadPathsNotice(w Worker) string {
	if len(w.ReadPaths) == 0 || w.ReviewOf != "" || w.Runtime.orDefault() == RuntimeCodex {
		return ""
	}

	return "You can read these directories outside the repository (read-only):\n\n- " + strings.Join(w.ReadPaths, "\n- ") + "\n\n" + readPathsLimit + "\n\n"
}

func (s *Service) backendRequest(run *workerRun, request *requestRun, checkout string) (worker.Request, workerModelChange) {
	current, change := s.workerModelChange(run, request)
	s.mu.Lock()
	snapshot := run.worker
	retire := run.worker.ownedSessions()
	resumeStored := run.resumeStoredSession
	copilotCredits := run.copilotCreditsForRequest()
	s.mu.Unlock()

	// The read directories are checked before the request's worker processes start.
	descriptor := s.workerDescriptor(snapshot)
	descriptor.CopilotSessionCredits = copilotCredits
	if resumeStored && !snapshot.startsFreshSession {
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

	countCommands := s.countCommandsWithoutWaiting(snapshot.Runtime)
	tests := testObservations{}
	reviewInstructions := snapshot.DiffBase.preamble()
	if snapshot.Runtime == RuntimeClaudeCode && (snapshot.DiffBase != nil || snapshot.ReviewOf != "") {
		if snapshot.ReviewOf != "" {
			reviewInstructions += "The review snapshot is in " + checkout + ".\n"
		}
		reviewInstructions += "Use Claude Code's Glob to locate files, Grep with output_mode set to content to find paths in the snapshot index, " +
			"and Read with file_path, offset and limit to inspect the ranges. Use absolute snapshot paths. " +
			"Complete the review and reply directly in your current permission mode, including plan mode. " +
			"Do not invoke Bash or Git, write a plan or other files, or request a permission mode change.\n\n"
	}
	if warning := request.request.Revision.submoduleWarning(snapshot.Role); warning != "" {
		reviewInstructions += warning + "\n\n"
	}
	task := workerReadPathsNotice(snapshot) + reviewInstructions + request.request.Task + runSentNowNotes(request.request)
	req := worker.Request{
		WorkerID:       snapshot.ID,
		RequestID:      request.request.RequestID,
		Task:           request.request.Revision.task(task, request.startDirty),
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

		ProtectOutput: func(values []string) {
			filter := redact.New(values)
			s.mu.Lock()
			defer s.mu.Unlock()
			request.output.Filter = filter
		},
		ObserveModelCall:  func(open bool) { s.noteModelCall(run, request, open) },
		ObservePermission: request.permissions.observe,
		ObserveTool: func(update runtime.ToolUpdate) {
			if countCommands {
				s.countRuntimeCommand(run, request, update)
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
			reply := request.output.Partial(text)
			if reply != request.request.Reply && request.request.hasForegroundTool() {
				s.advanceToolProgressLocked(request)
			}
			request.request.Reply = reply
			s.scheduleProgressSave(run, request)
		},
		ObserveModel: func(model string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			run.worker.EffectiveModel = model
			s.scheduleWorkerProgressSave(run, request)
		},
		ObserveProvider: func(provider, model string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			run.worker.Provider = provider
			if model != "" {
				run.worker.EffectiveModel = model
			}
			s.scheduleWorkerProgressSave(run, request)
		},
		ObserveAccess: func(provider, model string, access worker.Access) {
			s.mu.Lock()
			defer s.mu.Unlock()
			run.setOpenCodeAccess(provider, model, access, s.providerQuotaPath)
			s.refreshCopilotQuota(run)
			s.scheduleWorkerProgressSave(run, request)
		},
		ObserveMCPServers: func(source worker.MCPServerStatusSource) {
			s.mu.Lock()
			defer s.mu.Unlock()
			run.mcpStatusSource = source
		},
		ObserveMCPTitleCoverage: func(servers []string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			request.request.MCPTitleCoverage = slices.Clone(servers)
			s.scheduleProgressSave(run, request)
		},
		ObserveUsage:        func(update worker.UsageUpdate) { s.recordWorkerUsage(run, update) },
		ObserveRequestUsage: func(usage worker.RequestUsage) { s.recordRequestUsage(run, request, usage) },
		RetireSessions:      retire,
		RecordSession: func(opened string, abandoned []string) error {
			if err := s.recordSessionOwnership(run, opened, abandoned); err != nil {
				// Keep the established refusal text for a failed ownership write.
				return fmt.Errorf("record OpenCode session ownership: %w", err)
			}
			return nil
		},
		RecordCopilotCredits: func(sessionID string, state worker.SessionCredits, usage worker.RequestUsage) error {
			return s.recordCopilotCredits(run, request, sessionID, state, usage)
		},
	}
	req.Descriptor.RecordSession = req.RecordOpeningSession
	return req, change
}
