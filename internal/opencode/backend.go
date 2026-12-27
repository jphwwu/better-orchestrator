package opencode

import (
	"context"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// sessionDeleteCallTimeout bounds the session/delete calls over a running
// OpenCode connection, unlike worker.StoredSessionDeletionTimeout, which also
// covers starting OpenCode.
const sessionDeleteCallTimeout = 10 * time.Second

// Backend implements the OpenCode runtime behind the worker boundary.
type Backend struct{}

// StopEndsSession reports that a stopped turn keeps the OpenCode session:
// OpenCode answers session/cancel with stopReason cancelled and takes the
// next prompt in the same session (cancel.go). Only a cancel OpenCode does
// not answer in time, a blocked input or a stalled request end the process;
// an OpenCode that ends the session itself is noticed at the first cancel
// (worker.StopObserver).
func (b Backend) StopEndsSession(d worker.Descriptor) string {
	return b.Describe("", d.Role, worker.Host{}).CancelKeepsSession.Refusal()
}

// ResumesStoredSession is worker.StoredSessionResumer: Open loads the stored
// session that Descriptor.ResumeSessionID names.
func (Backend) ResumesStoredSession() bool { return true }

// PreparesAtStart reports that OpenCode opens its sandboxed session when the
// worker starts, before the request loop runs.
func (b Backend) PreparesAtStart() bool { return true }

func (b Backend) Open(ctx, startup context.Context, d worker.Descriptor, checkout, history string) (worker.Session, worker.OpenInfo, error) {
	session, err := Open(ctx, startup, workerPolicy(d, checkout), d.Model, d.Effort, OpenOptions{
		History: history, Resume: d.ResumeSessionID, ResumeMissesRequests: d.ResumeMissesRequests, Record: d.RecordSession,
	})
	if err != nil {
		return nil, worker.OpenInfo{}, err
	}

	provider, model := session.Model()
	return session, worker.OpenInfo{
		Provider: provider, Model: model, SessionID: session.ID(),
		VerifiedModel: session.modelID, EffectiveEffort: session.effort,
	}, nil
}

// workerPolicy is the sandbox policy of a worker on checkout. Every worker
// may read the dependency caches (sandbox.DependencyCaches).
func workerPolicy(d worker.Descriptor, checkout string) WorkerPolicy {
	policy := WorkerPolicy{
		Checkout: checkout, ReadDirectories: d.ReadDirectories, StateDirectories: d.StateDirectories,
		GitHubRead: d.GitHubRead, EnvFile: d.EnvFile, LocalhostPorts: d.AllowLocalhost,
		DependencyCaches: sandbox.DependencyCaches(d.StateDirectories), OwnerDirectory: d.OwnerDirectory,
	}
	if d.Role == worker.Writing {
		policy.SourceCheckout, policy.InstructionsCommit, policy.Branch = d.Repository, d.BaseCommit, d.Branch
		policy.CommonGitDir = d.CommonGitDir
		policy.AskApprovals = d.AskApprovals
		policy.Commit, policy.CommitConvention = d.Commit, d.CommitConvention
		// The Git broker requires verified worktree metadata.
		if git, err := sandbox.WorktreeMetadata(checkout, d.CommonGitDir, d.GitDir, d.Branch); err == nil {
			policy.Git = git
		}
		// The one place of the no-commit flag: the scope of shell commands
		// reads it from the metadata, and it holds without verified metadata.
		policy.Git.MergeBase = d.MergeBase
		policy.Git.NoCommit = d.Commit.NoCommit()
	}

	return policy
}

// Run executes one OpenCode request over ACP. It reports the session's
// provider access before the prompt, retires the superseded stored session,
// and routes one-time approvals for writing workers.
func (b Backend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	reopened := session == nil
	if reopened {
		opened, _, err := worker.OpenDuringRequest(b, req)
		if err != nil {
			return nil, "", err
		}
		session = opened
	}

	source, ok := session.(*Session)
	if !ok {
		return nil, "", worker.ForeignSessionError("OpenCode")
	}
	if reopened {
		if err := retireSessions(req, source); err != nil {
			source.Close()
			return nil, "", worker.MarkInterrupted(req, err)
		}
	}

	// Report the settings the session holds on every Run, so status shows what
	// the session that serves this request confirmed, also after a restart or
	// a resumed session that Open did not report.
	if req.ObserveUsage != nil && source.modelID != "" {
		req.ObserveUsage(worker.UsageUpdate{
			RequestedModel: req.Descriptor.Model, EffectiveModel: source.modelID,
			EffectiveEffort: source.effort, VerifiedModel: source.modelID,
		})
	}
	if req.ObserveAccess != nil {
		access := source.AccessForPrompt(req.Cancel)
		provider, model := source.Model()
		req.ObserveAccess(provider, model, access)
	}
	if req.ProtectOutput != nil {
		req.ProtectOutput(source.credentials)
	}
	source.Approvals = nil
	if req.Descriptor.Role == worker.Writing && req.Descriptor.AskApprovals {
		source.Approvals = req.Approvals
	}
	source.Questions = req.Questions
	source.ObserveEvent = req.ObserveEvent
	source.ObservePermission = req.ObservePermission
	source.ObserveThinking = req.ObserveThinking
	source.Steering = req.Steering
	source.HeavySlotGate = req.HeavySlotGate
	source.ObserveUsage = req.ObserveUsage
	source.ObserveRequestUsage = req.ObserveRequestUsage
	if req.WorkerID != "" {
		source.logLabel = "worker " + req.WorkerID + ", request " + req.RequestID
	}

	req.PromptSent()
	reply, err := source.Run(req.Cancel, req.Task, req.ObserveTool, req.ObserveReply)
	// A service shutdown interrupts the request instead of failing it.
	// Recovery continues it from the saved reply and excerpts.
	return source, reply, worker.MarkInterrupted(req, err)
}

// retireSessions persists ownership before deleting superseded sessions.
func retireSessions(req worker.Request, opened *Session) error {
	return req.ReplaceStoredSession(opened.ID(), opened.keptSessionID, func(ids []string) []string {
		ctx, cancel := context.WithTimeout(req.Service, sessionDeleteCallTimeout)
		defer cancel()

		stop := context.AfterFunc(req.Cancel, cancel)
		defer stop()

		return opened.deleteSessions(ctx, ids)
	}, func() { opened.deleteOwnSession(nil) })
}
