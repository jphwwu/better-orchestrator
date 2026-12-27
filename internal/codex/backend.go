package codex

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ErrProjectOnly is also the admission refusal. A read-only native thread
// constrains writes. It provides no evidence about the files it can read.
var ErrProjectOnly = errors.New("project_only cannot verify a filesystem read boundary for Codex, even for read-only workers. Use a separate account with only the required files")

// resolveTimeout bounds a per-request model change resolution.
const resolveTimeout = 10 * time.Second

// Backend implements the Codex runtime behind the worker boundary.
type Backend struct {
	// Binary is the Codex CLI the backend launches.
	Binary string
	// ObservePlanLimits receives the account plan limits of opened sessions.
	ObservePlanLimits func(PlanLimits, bool)

	readPlanLimits sync.Once

	limitsMu      sync.Mutex
	limitSessions []planLimitSession
}

// planLimitSession is an App Server session that can be asked for the
// account's plan limits.
type planLimitSession interface {
	Reusable() bool
	RefreshPlanLimits() error
}

func (b *Backend) track(session planLimitSession) {
	b.limitsMu.Lock()
	defer b.limitsMu.Unlock()
	b.dropClosedSessions()
	b.limitSessions = append(b.limitSessions, session)
}

func (b *Backend) dropClosedSessions() {
	b.limitSessions = slices.DeleteFunc(b.limitSessions, func(s planLimitSession) bool { return !s.Reusable() })
}

// RefreshPlanLimits asks one open session for the account's plan limits again
// and reports whether there was one. It starts no App Server: with no session
// open the last values stay.
func (b *Backend) RefreshPlanLimits() bool {
	b.limitsMu.Lock()
	b.dropClosedSessions()
	var open planLimitSession
	if len(b.limitSessions) > 0 {
		open = b.limitSessions[0]
	}
	b.limitsMu.Unlock()
	if open == nil {
		return false
	}

	return open.RefreshPlanLimits() == nil
}

// StopEndsSession reports that stopping a turn keeps the Codex session: the
// turn is interrupted over the App Server and the thread, with everything the
// worker said and did, stays open for the next request. A stop the App Server
// does not answer in time retires the session and the worker opens a new one.
func (b *Backend) StopEndsSession(d worker.Descriptor) string {
	return b.Describe("", d.Role, worker.Host{}).CancelKeepsSession.Refusal()
}

// SendNowUnavailable says why a message cannot reach a running turn of the
// described worker before the turn runs, which the description holds.
func (b *Backend) SendNowUnavailable(_ worker.Session, d worker.Descriptor) string {
	return b.Describe("", d.Role, worker.Host{}).SendNow.Refusal()
}

// SteeringStaysInTurn is worker.TurnBoundSteering: turn/steer names the
// running turn (expectedTurnId), so Codex takes the message into a model call
// of that turn or refuses it once the turn ended.
func (b *Backend) SteeringStaysInTurn() bool { return true }

// PreparesAtStart reports that Codex opens its session with the first
// request, where per-request model changes can shape the thread.
func (b *Backend) PreparesAtStart() bool { return false }

// Open starts a session for the worker.Backend contract. The service never
// calls it for Codex, because PreparesAtStart is false and Run opens the
// session itself; it shares openSession with Run so both open sessions
// identically.
func (b *Backend) Open(ctx, startup context.Context, d worker.Descriptor, checkout, history string) (worker.Session, worker.OpenInfo, error) {
	req := worker.Request{Service: ctx, Cancel: startup, Descriptor: d, Checkout: checkout, History: history}
	session, err := b.openSession(req, ModelSettings{Model: d.Model, Effort: d.Effort}, ModelSettings{})
	if err != nil {
		return nil, worker.OpenInfo{}, err
	}

	return session, worker.OpenInfo{}, nil
}

// Run executes one Codex request, resolving and verifying requested model
// changes against the App Server before the prompt.
func (b *Backend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	native, owns := session.(*Session)
	if session != nil && !owns {
		return nil, "", worker.ForeignSessionError("Codex")
	}
	// Reuse skips Open, including on a retry.
	if req.Descriptor.ProjectOnly {
		return session, "", ErrProjectOnly
	}
	settings := req.Requested
	var replacement ModelSettings
	if native == nil && settings.Model != "" && settings.Model != req.Current.Model {
		replacement = settings
	}

	var err error
	if native == nil {
		native, err = b.openSession(req, req.Current, replacement)
	}
	if err == nil && req.Verify != nil {
		if replacement.Model != "" {
			settings = native.VerifiedModelSettings()
		} else {
			settings, err = b.resolveChange(req, native, settings)
		}
	}
	if err != nil {
		if req.Cancel.Err() != nil {
			err = nil
		}
		err = worker.MarkInterrupted(req, err)
		if native == nil {
			return nil, "", err
		}

		return native, "", err
	}

	if req.ProtectOutput != nil {
		req.ProtectOutput(native.credentials)
	}
	native.Approvals = &ApprovalObserver{ApprovalObserver: *req.Approvals, Writable: req.Descriptor.Role == worker.Writing}
	native.Questions = req.Questions
	native.ObserveEvent = req.ObserveEvent
	native.ObserveThinking = req.ObserveThinking
	native.Steering = req.Steering
	native.ObserveRequestUsage = req.ObserveRequestUsage
	native.SimulatorTests, native.HeavySlotGate = req.SimulatorTests, req.HeavySlotGate
	req.PromptSent()
	reply, err := native.Run(req.Cancel, req.Task, settings, req.Verify, req.ObserveTool, req.ObserveReply)
	// A turn that completed stays completed even if the service stopped just after.
	return native, reply, worker.MarkInterrupted(req, err)
}

func (b *Backend) resolveChange(req worker.Request, native *Session, settings ModelSettings) (ModelSettings, error) {
	ctx, cancel := context.WithTimeout(req.Cancel, resolveTimeout)
	defer cancel()

	resolved, err := native.ResolveModelChange(ctx, settings)
	if err != nil {
		return settings, err
	}

	return resolved, nil
}

func (b *Backend) openSession(req worker.Request, settings, replacement ModelSettings) (*Session, error) {
	ctx, cancel := context.WithTimeout(req.Service, worker.StartupTimeout)
	defer cancel()
	stop := context.AfterFunc(req.Cancel, cancel)
	defer stop()

	d := req.Descriptor
	git := sandbox.GitMetadata{Branch: d.Branch}
	if d.Role == worker.Writing {
		// The Git broker requires verified metadata to stage or commit.
		if verified, err := sandbox.WorktreeMetadata(req.Checkout, d.CommonGitDir, d.GitDir, d.Branch); err == nil {
			git = verified
		}
		git.MergeBase = d.MergeBase
		git.NoCommit = d.Commit.NoCommit()
	}

	session, err := Open(req.Service, ctx, b.Binary, d, req.Checkout, git, settings, replacement, req.History, b.ObservePlanLimits)
	if err != nil {
		return nil, err
	}

	if req.ObserveUsage != nil {
		session.SetUsageObserver(req.ObserveUsage)
	}
	b.readPlanLimits.Do(session.RequestPlanLimits)
	b.track(session)
	return session, nil
}

func policyFor(role worker.Role) WorkerPolicy {
	if role == worker.Writing {
		return WorkspaceWrite
	}

	return ReadOnly
}
