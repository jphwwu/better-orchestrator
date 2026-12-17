package core

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Status of an account quota source.
const (
	// QuotaAvailable: the values were read recently enough to rely on.
	QuotaAvailable = "available"
	// QuotaStale: the last values show with their read time, but nothing
	// reads them now, or a window has rolled over since.
	QuotaStale = "stale"
	// QuotaNoData: the source has nothing to show; reason says why.
	QuotaNoData = "no-data"
)

// Names of the sources of account_quotas.
const (
	QuotaSourceCodex      = "codex"
	QuotaSourceClaude     = "claude-code"
	QuotaSourceCopilot    = "copilot"
	QuotaSourceOpenCodeGo = "opencode-go"
	QuotaSourceOpenRouter = "openrouter"
	QuotaSourceReporter   = "opencode-reporter"
)

// QuotaSources are the sources of account_quotas in the order it lists them.
var QuotaSources = []string{QuotaSourceCodex, QuotaSourceClaude, QuotaSourceCopilot, QuotaSourceOpenCodeGo, QuotaSourceOpenRouter, QuotaSourceReporter}

// AccountQuotaReport is what account_quotas answers: the plan limits of every
// account the runtimes use. It names the plan and usage of each account, so
// whoever coordinates sees all of them.
type AccountQuotaReport struct {
	AsOf    time.Time            `json:"as_of"`
	Sources []AccountQuotaSource `json:"sources"`
	// Notes say what the service ignored, for example a broken
	// plan-limits.json.
	Notes []string `json:"notes,omitempty"`
}

// AccountQuotaSource is one source: a runtime's account or the optional
// OpenCode reporter.
type AccountQuotaSource struct {
	Source string `json:"source"`
	Status string `json:"status"`
	// Reason says why a source is stale or has no data, or what to know
	// about its values.
	Reason   string `json:"reason,omitempty"`
	PlanType string `json:"plan_type,omitempty"`
	// ReadAt is when the newest value was read; AgeSeconds is its age now.
	ReadAt     time.Time           `json:"read_at,omitzero"`
	AgeSeconds int64               `json:"age_seconds,omitempty"`
	Limits     []AccountQuotaLimit `json:"limits,omitempty"`
}

// AccountQuotaLimit is one limit of an account. Which fields are set depends
// on the source: windows carry used_percent, a Copilot snapshot used, entitled
// and remaining.
type AccountQuotaLimit struct {
	Name             string    `json:"name"`
	UsedPercent      *float64  `json:"used_percent,omitempty"`
	RemainingPercent *float64  `json:"remaining_percent,omitempty"`
	DurationMinutes  int64     `json:"duration_minutes,omitempty"`
	ResetsAt         time.Time `json:"resets_at,omitzero"`
	ReadAt           time.Time `json:"read_at,omitzero"`
	AgeSeconds       int64     `json:"age_seconds,omitempty"`
	Stale            bool      `json:"stale,omitempty"`
	StaleReason      string    `json:"stale_reason,omitempty"`
	// Status is the state Claude Code reports for a window.
	Status string `json:"status,omitempty"`

	// Copilot: the snapshot the numbers come from and the unit the CLI names.
	SnapshotKey       string   `json:"snapshot_key,omitempty"`
	Unit              string   `json:"unit,omitempty"`
	Used              *float64 `json:"used,omitempty"`
	Entitled          *float64 `json:"entitled,omitempty"`
	Remaining         *float64 `json:"remaining,omitempty"`
	Unlimited         bool     `json:"unlimited,omitempty"`
	TokenBasedBilling *bool    `json:"token_based_billing,omitempty"`

	// OpenCode reporter.
	Provider    string `json:"provider,omitempty"`
	BillingMode string `json:"billing_mode,omitempty"`

	// Codex: the limit ID of a further pot of rateLimitsByLimitId, and the
	// credits balance as Codex sent it.
	LimitID    string `json:"limit_id,omitempty"`
	Balance    string `json:"balance,omitempty"`
	HasCredits *bool  `json:"has_credits,omitempty"`

	// OpenRouter: amounts in USD, and how often a key limit resets (daily,
	// weekly or monthly).
	LimitUSD     *float64 `json:"limit_usd,omitempty"`
	UsedUSD      *float64 `json:"used_usd,omitempty"`
	RemainingUSD *float64 `json:"remaining_usd,omitempty"`
	ResetPeriod  string   `json:"reset_period,omitempty"`
}

// AccountQuotas lists the plan limits of every account. It reads the shared
// file of the state root and what this service read itself, newest first.
// What it reads itself it reads at most every five minutes over every service
// of the state root: Copilot's CLI, a short Codex App Server when no Codex
// limits are that recent, and the OpenCode Go and OpenRouter endpoints with
// the keys from the Keychain. It starts no Claude process.
func (s *Service) AccountQuotas(ctx context.Context) (AccountQuotaReport, error) {
	now := s.currentTime()
	doc := s.planLimitsDocument()
	s.readQuotaSources(ctx, doc.Copilot, now)
	now = s.currentTime()
	doc = s.planLimitsDocument()

	keys, providers, codexReader := s.quotaReads.setup()
	codexSource := codexQuotaSource(doc.Codex, now, s.planLimitsRefresh)
	if codexReader != nil {
		codexSource = codexAccountQuotaSource(codexSource, doc, now)
	}
	reporter, reporterNotes := s.reporterQuotaSource(now)
	report := AccountQuotaReport{AsOf: now, Notes: append(doc.notes, reporterNotes...), Sources: []AccountQuotaSource{
		codexSource,
		claudeQuotaSource(doc.Claude, now),
		s.copilotQuotaSource(doc.Copilot, now),
		openCodeGoQuotaSource(doc, now, keys, providers),
		openRouterQuotaSource(doc, now, keys, providers),
		reporter,
	}}
	sort.Strings(report.Notes)

	return report, nil
}

// planLimitsDocument merges the shared file with what this service holds.
func (s *Service) planLimitsDocument() planLimitsDocument {
	doc := s.planLimitsStore().read()

	s.mu.Lock()
	if s.planLimits != nil {
		doc.mergeCodex(storedCodexSnapshot(*s.planLimits))
	}
	if s.claudePlanLimits != nil {
		windows := map[string]storedWindow{}
		for kind, window := range s.claudePlanLimits.Windows {
			windows[string(kind)] = storedClaudeWindow(window)
		}
		doc.mergeClaude(windows)
	}
	s.mu.Unlock()
	doc.mergeCopilot(s.copilotQuota.stored())

	return doc
}

func ageOf(now, readAt time.Time) time.Duration {
	return max(now.Sub(readAt), 0)
}

func describeAge(age time.Duration) string {
	if age < time.Minute {
		return "less than a minute"
	}

	return age.Round(time.Minute).String()
}

func rolledOver(resetsAt, now time.Time) bool {
	return !resetsAt.IsZero() && !now.Before(resetsAt)
}

func codexQuotaSource(snapshot *storedCodex, now time.Time, refresh time.Duration) AccountQuotaSource {
	source := AccountQuotaSource{Source: QuotaSourceCodex, Status: QuotaNoData,
		Reason: "no Codex session has read the limits yet: Codex limits are read only while a Codex session is open"}
	if snapshot == nil {
		return source
	}

	age := ageOf(now, snapshot.ReadAt)
	source.PlanType, source.ReadAt, source.AgeSeconds = snapshot.PlanType, snapshot.ReadAt, int64(age.Seconds())
	for name, window := range map[string]*storedWindow{"primary": snapshot.Primary, "secondary": snapshot.Secondary} {
		if window == nil {
			continue
		}

		limit := AccountQuotaLimit{Name: name, UsedPercent: window.UsedPercent, DurationMinutes: window.DurationMinutes,
			ResetsAt: window.ResetsAt, ReadAt: snapshot.ReadAt, AgeSeconds: source.AgeSeconds}
		if rolledOver(window.ResetsAt, now) {
			limit.Stale, limit.StaleReason = true, "the window reset after the limit was read"
		}
		source.Limits = append(source.Limits, limit)
	}
	sort.Slice(source.Limits, func(i, j int) bool { return source.Limits[i].Name < source.Limits[j].Name })

	if len(source.Limits) == 0 {
		source.Reason = fmt.Sprintf("Codex reported no plan limits for this account when it was read %s ago", describeAge(age))
		return source
	}

	staleAfter := 2 * refresh
	if refresh <= 0 {
		staleAfter = 2 * DefaultPlanLimitsRefresh
	}
	source.Status, source.Reason = QuotaAvailable, ""
	switch {
	case age > staleAfter:
		source.Status = QuotaStale
		source.Reason = fmt.Sprintf("last read %s ago; Codex limits are re-read only while a Codex session is open", describeAge(age))
	case allStale(source.Limits):
		source.Status = QuotaStale
		source.Reason = "every window has reset since it was read"
	}

	return source
}

func allStale(limits []AccountQuotaLimit) bool {
	for _, limit := range limits {
		if !limit.Stale {
			return false
		}
	}

	return len(limits) > 0
}

func claudeQuotaSource(windows map[string]storedWindow, now time.Time) AccountQuotaSource {
	source := AccountQuotaSource{Source: QuotaSourceClaude, Status: QuotaNoData, Reason: "no data: no Claude Code worker has run and no Claude Code statusline has reported (better-orchestrator quotas report-claude)"}
	if len(windows) == 0 {
		return source
	}

	for name, window := range windows {
		age := ageOf(now, window.ReadAt)
		limit := AccountQuotaLimit{Name: name, UsedPercent: window.UsedPercent, ResetsAt: window.ResetsAt, Status: window.Status,
			ReadAt: window.ReadAt, AgeSeconds: int64(age.Seconds())}
		if reason := claudeWindowStale(window, now); reason != "" {
			limit.Stale, limit.StaleReason = true, reason
		}
		source.Limits = append(source.Limits, limit)
		if window.ReadAt.After(source.ReadAt) {
			source.ReadAt, source.AgeSeconds = window.ReadAt, int64(age.Seconds())
		}
	}
	sort.Slice(source.Limits, func(i, j int) bool { return source.Limits[i].Name < source.Limits[j].Name })

	source.Status, source.Reason = QuotaAvailable, ""
	if allStale(source.Limits) {
		source.Status = QuotaStale
		source.Reason = fmt.Sprintf("no Claude Code worker or statusline reported in the last %s; last read %s ago. Claude limits arrive only from running Claude Code workers and the statusline reporter (better-orchestrator quotas report-claude)",
			claudePlanLimitsMaxAge, describeAge(ageOf(now, source.ReadAt)))
	}

	return source
}

// claudeWindowStale applies the rule of the TUI to a stored window and says
// which part of it made the window stale.
func claudeWindowStale(window storedWindow, now time.Time) string {
	cached := ClaudePlanLimitWindow{ReceivedAt: window.ReadAt, UtilizationExpiresAt: window.UtilizationExpiresAt}
	if !window.ResetsAt.IsZero() {
		cached.ResetsAt = window.ResetsAt.Unix()
	}
	if !cached.Stale(now) {
		return ""
	}
	if rolledOver(window.ResetsAt, now) {
		return "the window reset after the limit was read"
	}

	return fmt.Sprintf("read more than %s ago", claudePlanLimitsMaxAge)
}
