package claudecode

import (
	"context"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Backend implements the Claude Code runtime behind the worker boundary.
type Backend struct {
	ObservePlanLimits func(PlanLimits)
}

// PreparesAtStart reports that Claude Code verifies its installation and
// account when the worker starts, before the request loop runs.
func (b Backend) PreparesAtStart() bool { return true }

func (b Backend) Open(ctx, startup context.Context, d worker.Descriptor, checkout, history string) (worker.Session, worker.OpenInfo, error) {
	session, err := Open(ctx, startup, d, checkout, history)
	if err != nil {
		return nil, worker.OpenInfo{}, err
	}

	return session, worker.OpenInfo{Provider: session.Provider()}, nil
}

// Run executes one Claude Code request over its restricted CLI.
func (b Backend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if session == nil {
		opened, info, err := worker.OpenDuringRequest(b, req)
		if err != nil {
			return nil, "", err
		}
		if req.ObserveProvider != nil {
			req.ObserveProvider(info.Provider, info.Model)
		}

		session = opened
	}

	source, ok := session.(*Session)
	if !ok {
		return nil, "", worker.ForeignSessionError("Claude Code")
	}
	source.ObserveModel = req.ObserveModel
	if source.subscription {
		source.observePlanLimits = b.ObservePlanLimits
	}

	req.PromptSent()
	reply, err := source.Run(req)
	return source, reply, err
}
