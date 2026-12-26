package core

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os/exec"
	"slices"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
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
// serves them all, and account_quotas reads the same answer. A query runs in
// the background, so a snapshot never waits for the CLI.
type copilotQuotaCache struct {
	mu        sync.Mutex
	source    CopilotQuotaSource
	quota     *AccountQuota
	fetchedAt time.Time
	fetching  bool
	// done closes when the query that started last has finished.
	done chan struct{}
	// detail is the last successful answer with everything account_quotas
	// shows; failure says why the last query gave none.
	detail  *storedCopilot
	failure string
	now     func() time.Time
	// saved shares a successful answer with the other services.
	saved func(*storedCopilot)
}

// SetCopilotQuotaSource turns the Copilot AI credits quota on. Without a
// source no Copilot worker shows a quota.
func (s *Service) SetCopilotQuotaSource(source CopilotQuotaSource) {
	s.copilotQuota.mu.Lock()
	defer s.copilotQuota.mu.Unlock()
	s.copilotQuota.source = source
}

func (c *copilotQuotaCache) hasSource() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.source != nil
}

// refresh starts a query unless one runs or the last answer, successful or
// not, is younger than five minutes. It returns at once.
func (c *copilotQuotaCache) refresh(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.source == nil || c.fetching || !c.fetchedAt.IsZero() && c.now().Sub(c.fetchedAt) < copilotQuotaMaxAge {
		return
	}

	c.fetching = true
	c.done = make(chan struct{})
	go c.fetch(ctx, c.source, c.done)
}

// refreshAndWait is refresh, then waits for the query that runs, at most
// until wait ends.
func (c *copilotQuotaCache) refreshAndWait(parent, wait context.Context) {
	c.refresh(parent)

	c.mu.Lock()
	done, fetching := c.done, c.fetching
	c.mu.Unlock()
	if !fetching {
		return
	}

	select {
	case <-done:
	case <-wait.Done():
	}
}

func (c *copilotQuotaCache) fetch(parent context.Context, source CopilotQuotaSource, done chan struct{}) {
	defer close(done)
	ctx, cancel := context.WithTimeout(parent, copilotQuotaTimeout)
	defer cancel()
	answer, err := source(ctx)

	c.mu.Lock()
	c.fetching, c.fetchedAt, c.quota, c.failure = false, c.now(), nil, ""
	var shared *storedCopilot
	switch {
	case err == nil:
		c.quota = answerQuota(answer, c.fetchedAt)
		c.detail = storedCopilotAnswer(answer, c.fetchedAt)
		shared = c.detail
	case errors.Is(err, copilotquota.ErrNone):
		// The plan reports no credits: nothing to show, nothing to log.
		c.detail, c.failure = nil, "the Copilot plan reports no AI credits"
	case parent.Err() == nil:
		// A canceled parent is the service shutting down, not a failed query.
		log.Printf("Copilot AI credits quota unavailable: %v", err)
		c.failure = copilotFailureReason(err)
	}
	saved := c.saved
	c.mu.Unlock()

	if shared != nil && saved != nil {
		saved(shared)
	}
}

// copilotFailureReason says in general words why a read failed. The CLI's own
// message stays in service.log: it can name the account.
func copilotFailureReason(err error) string {
	switch {
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return "the Copilot CLI was not found on PATH"
	case errors.Is(err, context.DeadlineExceeded):
		return "the Copilot CLI did not answer in time"
	default:
		return "the Copilot CLI did not answer; service.log has the details"
	}
}

func storedCopilotAnswer(answer copilotquota.Quota, at time.Time) *storedCopilot {
	return &storedCopilot{
		ReadAt: at.UTC(), SnapshotKey: answer.SnapshotKey, Unit: answer.Unit, Unlimited: answer.Unlimited,
		Entitled: answer.Entitled, Used: answer.Used, Remaining: answer.Remaining, RemainingPercent: answer.RemainingPercent,
		ResetsAt: answer.ResetsAt.UTC(), TokenBasedBilling: answer.TokenBasedBilling,
	}
}

// stored returns the last successful answer.
func (c *copilotQuotaCache) stored() *storedCopilot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.detail == nil {
		return nil
	}

	detail := *c.detail

	return &detail
}

func (c *copilotQuotaCache) failureReason() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.failure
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
// cached quota, or none: a worker on another path never shows it. Nor does a
// Copilot CLI worker while a token variable is set: the quota is then the
// token's, and the worker uses the stored login.
func (s *Service) applyCopilotQuota(run *workerRun) {
	if run.worker.BillingMode != worker.BillingCopilot {
		return
	}
	if run.worker.Runtime == RuntimeCopilot && copilot.TokenVariable() != "" {
		run.worker.AccountQuota = nil
		return
	}

	run.worker.AccountQuota = s.copilotQuota.current()
}

// refreshCopilotQuota queries at the start of a Copilot worker and after each
// finished request; the cache keeps that to one query in five minutes.
// Budgeted work relies on its own request counters and skips this probe.
func (s *Service) refreshCopilotQuota(run *workerRun) {
	if run.worker.RunBudget == nil && run.worker.BillingMode == worker.BillingCopilot {
		s.copilotQuota.refresh(s.context)
	}
}
