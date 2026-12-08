package core

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	copilotQuotaMaxAge = 5 * time.Minute
	// copilotQuotaTimeout bounds one query so a stuck CLI cannot keep the
	// cache from asking again.
	copilotQuotaTimeout = 30 * time.Second
)

// CopilotQuotaSource reads the remaining Copilot AI credits of the signed-in
// user, for example with the Copilot CLI (internal/copilotquota).
type CopilotQuotaSource func(ctx context.Context) (copilotquota.Quota, error)

// copilotQuotaCache holds the latest answer of the source for every worker
// billed through Copilot AI credits: they share one account, so one query
// serves them all. A query runs in the background, so a snapshot never waits
// for the CLI.
type copilotQuotaCache struct {
	mu        sync.Mutex
	source    CopilotQuotaSource
	quota     *AccountQuota
	fetchedAt time.Time
	fetching  bool
}

// SetCopilotQuotaSource turns the Copilot AI credits quota on. Without a
// source no Copilot worker shows a quota.
func (s *Service) SetCopilotQuotaSource(source CopilotQuotaSource) {
	s.copilotQuota.mu.Lock()
	defer s.copilotQuota.mu.Unlock()
	s.copilotQuota.source = source
}

// refresh starts a query unless one runs or the last answer, successful or
// not, is younger than five minutes. It returns at once.
func (c *copilotQuotaCache) refresh(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.source == nil || c.fetching || !c.fetchedAt.IsZero() && time.Since(c.fetchedAt) < copilotQuotaMaxAge {
		return
	}

	c.fetching = true
	go c.fetch(ctx, c.source)
}

func (c *copilotQuotaCache) fetch(parent context.Context, source CopilotQuotaSource) {
	ctx, cancel := context.WithTimeout(parent, copilotQuotaTimeout)
	defer cancel()
	answer, err := source(ctx)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.fetching, c.fetchedAt, c.quota = false, time.Now(), nil
	switch {
	case err == nil:
		c.quota = answerQuota(answer, c.fetchedAt)
	case errors.Is(err, copilotquota.ErrNone):
		// The plan reports no credits: nothing to show, nothing to log.
	case parent.Err() == nil:
		// A canceled parent is the service shutting down, not a failed query.
		log.Printf("Copilot AI credits quota unavailable: %v", err)
	}
}

func (c *copilotQuotaCache) current() *AccountQuota {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.quota == nil {
		return nil
	}

	quota := *c.quota
	quota.Windows = slices.Clone(quota.Windows)

	return &quota
}

// answerQuota converts the answer to the shape every OpenCode worker reports.
func answerQuota(answer copilotquota.Quota, at time.Time) *AccountQuota {
	if answer.Unlimited {
		return &AccountQuota{Status: "available", ReportedAt: at, Unlimited: true}
	}

	return &AccountQuota{Status: "available", ReportedAt: at, Windows: []QuotaWindow{{
		Remaining: answer.RemainingPercent, ResetsAt: answer.ResetsAt,
	}}}
}

// applyCopilotQuota gives a worker billed through Copilot AI credits the
// cached quota, or none: a worker on another path never shows it.
func (s *Service) applyCopilotQuota(run *workerRun) {
	if run.worker.BillingMode != worker.BillingCopilot {
		return
	}

	run.worker.AccountQuota = s.copilotQuota.current()
}

// refreshCopilotQuota queries at the start of a Copilot worker and after each
// finished request; the cache keeps that to one query in five minutes.
func (s *Service) refreshCopilotQuota(run *workerRun) {
	if run.worker.BillingMode == worker.BillingCopilot {
		s.copilotQuota.refresh(s.context)
	}
}
