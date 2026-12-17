package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os/exec"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codexquota"
	"github.com/jphwwu/better-orchestrator/internal/keychain"
	"github.com/jphwwu/better-orchestrator/internal/providerquota"
)

// quotaReadInterval is the least time between two reads of one source that
// start a process or ask a provider, over every service of a state root.
const quotaReadInterval = 5 * time.Minute

// quotaReadTimeout bounds one such read.
const quotaReadTimeout = 30 * time.Second

// Names of the reads in plan-limits.json and of their lock files.
const (
	quotaReadCodex      = "codex"
	quotaReadOpenCodeGo = "opencode-go"
	quotaReadOpenRouter = "openrouter"
)

// QuotaKeyStore reads the API key of a provider from where the user keeps it,
// the macOS Keychain (internal/keychain). Key returns keychain.ErrNotFound
// when there is none.
type QuotaKeyStore interface {
	Key(ctx context.Context, service string) (string, error)
	// SetupCommand is the command that adds the entry service.
	SetupCommand(service string) string
}

// ProviderQuotaClient asks OpenCode Go and OpenRouter (internal/providerquota).
type ProviderQuotaClient interface {
	OpenCodeGo(ctx context.Context, key string) ([]providerquota.Meter, error)
	OpenRouter(ctx context.Context, key string) (providerquota.OpenRouter, error)
}

// CodexAccountReader reads the Codex account's limits without an open
// session, with a short App Server (internal/codexquota).
type CodexAccountReader func(ctx context.Context) (codexquota.Limits, error)

// SetQuotaKeyStore turns the OpenCode Go and OpenRouter quotas on: without a
// store and a client they are not read.
func (s *Service) SetQuotaKeyStore(store QuotaKeyStore, client ProviderQuotaClient) {
	s.quotaReads.mu.Lock()
	defer s.quotaReads.mu.Unlock()
	s.quotaReads.keys, s.quotaReads.providers = store, client
}

// SetCodexAccountReader turns on the short read of the Codex limits when no
// Codex session read them in the last five minutes.
func (s *Service) SetCodexAccountReader(reader CodexAccountReader) {
	s.quotaReads.mu.Lock()
	defer s.quotaReads.mu.Unlock()
	s.quotaReads.codex = reader
}

// quotaReads runs the reads of a service and keeps one of a source at a time.
type quotaReads struct {
	mu        sync.Mutex
	keys      QuotaKeyStore
	providers ProviderQuotaClient
	codex     CodexAccountReader
	// running closes, by read, when the read that runs has finished.
	running map[string]chan struct{}
	// timeout bounds one read; zero is quotaReadTimeout. A test shortens it.
	timeout time.Duration
}

func (q *quotaReads) setup() (QuotaKeyStore, ProviderQuotaClient, CodexAccountReader) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.keys, q.providers, q.codex
}

// storedRead is the last attempt of a read. Failure is a sentence in general
// words, never what a provider or a process answered: that could carry an
// account name or, from a broken client, a key.
type storedRead struct {
	AttemptedAt time.Time `json:"attempted_at"`
	Failure     string    `json:"failure,omitempty"`
	// NoKey says the Keychain held no key; no provider was asked.
	NoKey bool `json:"no_key,omitempty"`
	// Rejected says the provider refused the key.
	Rejected bool `json:"rejected,omitempty"`
}

// storedCodexAccount is what the short App Server read answered besides the
// two windows of the codex limit.
type storedCodexAccount struct {
	ReadAt     time.Time           `json:"read_at"`
	Buckets    []storedCodexBucket `json:"buckets,omitempty"`
	Credits    *storedCodexCredits `json:"credits,omitempty"`
	Individual *storedIndividual   `json:"individual_limit,omitempty"`
}

type storedCodexBucket struct {
	LimitID   string        `json:"limit_id"`
	LimitName string        `json:"limit_name,omitempty"`
	Primary   *storedWindow `json:"primary,omitempty"`
	Secondary *storedWindow `json:"secondary,omitempty"`
}

type storedCodexCredits struct {
	HasCredits bool   `json:"has_credits"`
	Unlimited  bool   `json:"unlimited,omitempty"`
	Balance    string `json:"balance,omitempty"`
}

type storedIndividual struct {
	Used      *float64  `json:"used,omitempty"`
	Limit     *float64  `json:"limit,omitempty"`
	Remaining *float64  `json:"remaining,omitempty"`
	Unit      string    `json:"unit,omitempty"`
	ResetsAt  time.Time `json:"resets_at,omitzero"`
}

type storedOpenCodeGo struct {
	ReadAt time.Time     `json:"read_at"`
	Meters []storedMeter `json:"meters"`
}

type storedMeter struct {
	Name             string    `json:"name"`
	DurationMinutes  int64     `json:"duration_minutes,omitempty"`
	UsedPercent      *float64  `json:"used_percent,omitempty"`
	RemainingPercent *float64  `json:"remaining_percent,omitempty"`
	Status           string    `json:"status,omitempty"`
	ResetsAt         time.Time `json:"resets_at,omitzero"`
}

type storedOpenRouter struct {
	ReadAt         time.Time                `json:"read_at"`
	Credits        *storedOpenRouterCredits `json:"credits,omitempty"`
	CreditsFailure string                   `json:"credits_failure,omitempty"`
	Key            *storedOpenRouterKey     `json:"key,omitempty"`
	KeyFailure     string                   `json:"key_failure,omitempty"`
}

type storedOpenRouterCredits struct {
	Total float64 `json:"total_credits"`
	Used  float64 `json:"total_usage"`
}

// storedOpenRouterKey holds the limit of the key, never its label.
type storedOpenRouterKey struct {
	Limit          *float64  `json:"limit,omitempty"`
	LimitRemaining *float64  `json:"limit_remaining,omitempty"`
	LimitReset     string    `json:"limit_reset,omitempty"`
	ResetsAt       time.Time `json:"resets_at,omitzero"`
	Usage          *float64  `json:"usage,omitempty"`
	UsageDaily     *float64  `json:"usage_daily,omitempty"`
	UsageWeekly    *float64  `json:"usage_weekly,omitempty"`
	UsageMonthly   *float64  `json:"usage_monthly,omitempty"`
}

func (s *storedCodexAccount) readAt() time.Time { return s.ReadAt }
func (s *storedOpenCodeGo) readAt() time.Time   { return s.ReadAt }
func (s *storedOpenRouter) readAt() time.Time   { return s.ReadAt }

// recentlyAttempted reports whether a read of name ran in the last five
// minutes. A missing key does not count: no provider was asked, and a key the
// user just added is read at once. A Keychain that refused, timed out or
// failed otherwise counts, so it opens at most one prompt in five minutes.
func recentlyAttempted(doc planLimitsDocument, name string, now time.Time) bool {
	read, found := doc.Reads[name]
	return found && !read.NoKey && now.Sub(read.AttemptedAt) < quotaReadInterval
}

// runQuotaRead runs fetch for the read name unless due says no, and waits for
// it at most until wait ends. Within the service one read of a name runs at a
// time; over the services of the state root a lock file keeps it to one, and
// the one that waited sees the result in the shared file and reads nothing.
// fetch returns what to merge into the document and the outcome.
func (s *Service) runQuotaRead(wait context.Context, name string, due func(planLimitsDocument, time.Time) bool,
	fetch func(context.Context) (func(*planLimitsDocument), storedRead)) {
	if !due(s.planLimitsDocument(), s.currentTime()) {
		return
	}

	q := &s.quotaReads
	q.mu.Lock()
	done, running := q.running[name]
	if !running {
		done = make(chan struct{})
		if q.running == nil {
			q.running = map[string]chan struct{}{}
		}
		q.running[name] = done
		go s.quotaRead(name, done, due, fetch)
	}
	q.mu.Unlock()

	select {
	case <-done:
	case <-wait.Done():
	}
}

func (s *Service) quotaRead(name string, done chan struct{}, due func(planLimitsDocument, time.Time) bool,
	fetch func(context.Context) (func(*planLimitsDocument), storedRead)) {
	defer func() {
		s.quotaReads.mu.Lock()
		delete(s.quotaReads.running, name)
		s.quotaReads.mu.Unlock()
		close(done)
	}()

	s.quotaReads.mu.Lock()
	timeout := s.quotaReads.timeout
	s.quotaReads.mu.Unlock()
	if timeout <= 0 {
		timeout = quotaReadTimeout
	}

	store := s.planLimitsStore()
	if store.path != "" {
		unlock, err := lockFileWithin(store.path+"."+name+".lock", timeout+5*time.Second)
		if err != nil {
			log.Printf("%s quota not read: %v", name, err)
			return
		}
		defer unlock()
	}
	if !due(s.planLimitsDocument(), s.currentTime()) {
		// Another service of the root read it while this one waited.
		return
	}

	ctx, cancel := context.WithTimeout(s.context, timeout)
	defer cancel()
	apply, outcome := fetch(ctx)
	if s.context.Err() != nil {
		// The service stops; a read it cut off says nothing.
		return
	}
	outcome.AttemptedAt = s.currentTime().UTC()
	s.persistPlanLimits(func(doc *planLimitsDocument) {
		if apply != nil {
			apply(doc)
		}
		doc.mergeRead(name, outcome)
	})
}

// readQuotaSources runs every read that is due and waits for them, at most
// until ctx ends.
func (s *Service) readQuotaSources(ctx context.Context, copilot *storedCopilot, now time.Time) {
	keys, providers, codexReader := s.quotaReads.setup()

	var group sync.WaitGroup
	group.Go(func() { s.readCopilotForQuotas(ctx, copilot, now) })
	if codexReader != nil {
		group.Go(func() { s.runQuotaRead(ctx, quotaReadCodex, codexReadDue, s.fetchCodexAccount(codexReader)) })
	}
	if keys != nil && providers != nil {
		group.Go(func() {
			s.runQuotaRead(ctx, quotaReadOpenCodeGo, providerReadDue(quotaReadOpenCodeGo), s.fetchOpenCodeGo(keys, providers))
		})
		group.Go(func() {
			s.runQuotaRead(ctx, quotaReadOpenRouter, providerReadDue(quotaReadOpenRouter), s.fetchOpenRouter(keys, providers))
		})
	}
	group.Wait()
}

// codexReadDue: no Codex limits, from a session or a short read, are younger
// than five minutes, and no short read ran in that time.
func codexReadDue(doc planLimitsDocument, now time.Time) bool {
	if doc.Codex != nil && now.Sub(doc.Codex.ReadAt) < quotaReadInterval {
		return false
	}
	return !recentlyAttempted(doc, quotaReadCodex, now)
}

func providerReadDue(name string) func(planLimitsDocument, time.Time) bool {
	return func(doc planLimitsDocument, now time.Time) bool { return !recentlyAttempted(doc, name, now) }
}

func (s *Service) fetchCodexAccount(reader CodexAccountReader) func(context.Context) (func(*planLimitsDocument), storedRead) {
	return func(ctx context.Context) (func(*planLimitsDocument), storedRead) {
		limits, err := reader(ctx)
		if err != nil {
			return nil, storedRead{Failure: codexReadFailure(ctx, err)}
		}

		at := s.currentTime().UTC()
		account := &storedCodexAccount{ReadAt: at}
		for _, bucket := range limits.Buckets {
			account.Buckets = append(account.Buckets, storedCodexBucket{LimitID: bucket.LimitID, LimitName: bucket.LimitName,
				Primary: storedCodexWindow(bucket.Primary), Secondary: storedCodexWindow(bucket.Secondary)})
		}
		if credits := limits.Credits; credits != nil {
			account.Credits = &storedCodexCredits{HasCredits: credits.HasCredits, Unlimited: credits.Unlimited, Balance: credits.Balance}
		}
		if individual := limits.Individual; individual != nil {
			account.Individual = &storedIndividual{Used: individual.Used, Limit: individual.Limit, Remaining: individual.Remaining,
				Unit: individual.Unit, ResetsAt: individual.ResetsAt}
		}
		var snapshot *storedCodex
		if limits.Primary != nil || limits.Secondary != nil {
			snapshot = &storedCodex{ReadAt: at, PlanType: limits.PlanType,
				Primary: storedCodexWindow(limits.Primary), Secondary: storedCodexWindow(limits.Secondary)}
		}

		return func(doc *planLimitsDocument) {
			doc.mergeCodex(snapshot)
			doc.CodexAccount = laterSnapshot(doc.CodexAccount, account)
		}, storedRead{}
	}
}

func storedCodexWindow(window *codexquota.Window) *storedWindow {
	if window == nil {
		return nil
	}
	return &storedWindow{UsedPercent: ptr(window.UsedPercent), DurationMinutes: window.DurationMinutes, ResetsAt: window.ResetsAt}
}

// codexReadFailure says in general words why the short read failed; the
// error itself goes to service.log.
func codexReadFailure(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, codexquota.ErrUsageUnavailable):
		return "Codex reports that the usage of this account is unavailable"
	case errors.Is(err, codexquota.ErrNotSignedIn):
		return "Codex is not signed in (codex login)"
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return "the codex binary was not found, so its App Server did not start"
	case errors.Is(err, codexquota.ErrStart):
		log.Printf("Codex limits not read: %v", err)
		return "the Codex App Server did not start; service.log has the details"
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil:
		log.Printf("Codex limits not read: %v", err)
		return "the Codex App Server did not answer in time and was ended"
	default:
		log.Printf("Codex limits not read: %v", err)
		return "the Codex App Server gave no limits; service.log has the details"
	}
}

// providerFailure says in general words why a provider read failed. It never
// uses the error's text: a client may put a key into it.
func providerFailure(provider string, err error) storedRead {
	var status providerquota.StatusError
	switch {
	case errors.Is(err, providerquota.ErrRejected):
		return storedRead{Rejected: true, Failure: provider + " refused the key in the Keychain (HTTP 401 or 403)"}
	case errors.As(err, &status):
		return storedRead{Failure: fmt.Sprintf("%s answered HTTP %d", provider, status.Status)}
	case errors.Is(err, providerquota.ErrShape):
		return storedRead{Failure: provider + " answered in a shape this build does not read"}
	case errors.Is(err, context.DeadlineExceeded):
		return storedRead{Failure: provider + " did not answer in time"}
	case errors.As(err, new(providerquota.NetworkError)):
		return storedRead{Failure: provider + " could not be reached"}
	default:
		return storedRead{Failure: provider + " could not be read"}
	}
}

// providerKey reads the key of a provider. The second value is the outcome
// to record when there is none. Only a missing entry is NoKey; any other
// Keychain error is a failed attempt and waits the five minutes.
func providerKey(ctx context.Context, keys QuotaKeyStore, service, provider string) (string, *storedRead) {
	key, err := keys.Key(ctx, service)
	switch {
	case errors.Is(err, keychain.ErrNotFound):
		return "", &storedRead{NoKey: true, Failure: "no key set up"}
	case err != nil:
		// Only the package's own fixed messages are passed on: another
		// store could put what it read into its error.
		reason := "the " + provider + " key could not be read from the Keychain"
		var timeout *keychain.TimeoutError
		if errors.Is(err, keychain.ErrUnavailable) || errors.As(err, &timeout) {
			reason += ": " + err.Error()
		}
		return "", &storedRead{Failure: reason}
	}
	return key, nil
}

func (s *Service) fetchOpenCodeGo(keys QuotaKeyStore, client ProviderQuotaClient) func(context.Context) (func(*planLimitsDocument), storedRead) {
	return func(ctx context.Context) (func(*planLimitsDocument), storedRead) {
		key, missing := providerKey(ctx, keys, keychain.OpenCodeGoService, "OpenCode Go")
		if missing != nil {
			return nil, *missing
		}
		meters, err := client.OpenCodeGo(ctx, key)
		if err != nil {
			return nil, providerFailure("OpenCode Go", err)
		}

		snapshot := &storedOpenCodeGo{ReadAt: s.currentTime().UTC()}
		for _, meter := range meters {
			snapshot.Meters = append(snapshot.Meters, storedMeter{Name: meter.Name, DurationMinutes: meter.DurationMinutes,
				UsedPercent: meter.UsedPercent, RemainingPercent: meter.RemainingPercent, Status: meter.Status, ResetsAt: meter.ResetsAt})
		}
		return func(doc *planLimitsDocument) { doc.OpenCodeGo = laterSnapshot(doc.OpenCodeGo, snapshot) }, storedRead{}
	}
}

func (s *Service) fetchOpenRouter(keys QuotaKeyStore, client ProviderQuotaClient) func(context.Context) (func(*planLimitsDocument), storedRead) {
	return func(ctx context.Context) (func(*planLimitsDocument), storedRead) {
		key, missing := providerKey(ctx, keys, keychain.OpenRouterService, "OpenRouter")
		if missing != nil {
			return nil, *missing
		}
		answer, err := client.OpenRouter(ctx, key)
		if err != nil {
			return nil, providerFailure("OpenRouter", err)
		}

		at := s.currentTime().UTC()
		snapshot := &storedOpenRouter{ReadAt: at}
		if credits := answer.Credits; credits != nil {
			snapshot.Credits = &storedOpenRouterCredits{Total: credits.TotalCredits, Used: credits.TotalUsage}
		} else {
			snapshot.CreditsFailure = providerFailure("OpenRouter", answer.CreditsErr).Failure
		}
		if limit := answer.Key; limit != nil {
			snapshot.Key = &storedOpenRouterKey{Limit: limit.Limit, LimitRemaining: limit.LimitRemaining, LimitReset: limit.LimitReset,
				ResetsAt: providerquota.NextOpenRouterReset(limit.LimitReset, at),
				Usage:    limit.Usage, UsageDaily: limit.UsageDaily, UsageWeekly: limit.UsageWeekly, UsageMonthly: limit.UsageMonthly}
		} else {
			snapshot.KeyFailure = providerFailure("OpenRouter", answer.KeyErr).Failure
		}
		return func(doc *planLimitsDocument) { doc.OpenRouter = laterSnapshot(doc.OpenRouter, snapshot) }, storedRead{}
	}
}
