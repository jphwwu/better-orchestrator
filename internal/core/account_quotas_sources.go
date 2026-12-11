package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// copilotQuotaNote goes with every Copilot value: the CLI names the counts
// requests, and only the Copilot Free plan was ever recorded.
const copilotQuotaNote = "used and entitled are the counts the Copilot CLI reports (it names them requests; with token-based billing they may be AI credits), " +
	"and remaining_percent is the CLI's own share, which can differ from them; unverified for paid plans, because only the Copilot Free plan was recorded"

// readCopilotForQuotas reads the Copilot quota unless a read of any service
// of the state root is younger than five minutes. It waits for the CLI, which
// the cache starts at most once in that time.
func (s *Service) readCopilotForQuotas(ctx context.Context, shared *storedCopilot, now time.Time) {
	if !s.copilotQuota.hasSource() {
		return
	}
	if shared != nil && now.Sub(shared.ReadAt) < copilotQuotaMaxAge {
		return
	}

	s.copilotQuota.refreshAndWait(s.context, ctx)
}

func (s *Service) copilotQuotaSource(snapshot *storedCopilot, now time.Time) AccountQuotaSource {
	source := AccountQuotaSource{Source: QuotaSourceCopilot, Status: QuotaNoData}
	failure := s.copilotQuota.failureReason()
	if snapshot == nil {
		switch {
		case failure != "":
			source.Reason = "no data: " + failure
		case !s.copilotQuota.hasSource():
			source.Reason = "the Copilot quota is not read in this service: no Copilot CLI is set up to read it"
		default:
			source.Reason = "no data: the Copilot quota has not been read yet"
		}

		return source
	}

	age := ageOf(now, snapshot.ReadAt)
	source.ReadAt, source.AgeSeconds = snapshot.ReadAt, int64(age.Seconds())
	name := snapshot.SnapshotKey
	if name == "" {
		name = "quota"
	}
	limit := AccountQuotaLimit{Name: name, SnapshotKey: snapshot.SnapshotKey, Unit: snapshot.Unit, ReadAt: snapshot.ReadAt,
		AgeSeconds: source.AgeSeconds, Unlimited: snapshot.Unlimited, ResetsAt: snapshot.ResetsAt, TokenBasedBilling: snapshot.TokenBasedBilling}
	if !snapshot.Unlimited {
		limit.Used, limit.Entitled, limit.Remaining = ptr(snapshot.Used), ptr(snapshot.Entitled), ptr(snapshot.Remaining)
		limit.RemainingPercent = ptr(snapshot.RemainingPercent)
		limit.UsedPercent = ptr(100 - snapshot.RemainingPercent)
	}

	source.Status, source.Reason = QuotaAvailable, copilotQuotaNote
	switch {
	case rolledOver(snapshot.ResetsAt, now):
		limit.Stale, limit.StaleReason = true, "the allowance renewed after it was read"
		source.Status = QuotaStale
		source.Reason = "the allowance renewed after it was read; " + copilotQuotaNote
	case age > 2*copilotQuotaMaxAge:
		source.Status = QuotaStale
		reason := fmt.Sprintf("last read %s ago", describeAge(age))
		if failure != "" {
			reason += "; " + failure
		}
		source.Reason = reason + "; " + copilotQuotaNote
	}
	source.Limits = []AccountQuotaLimit{limit}

	return source
}

// reporterMaxAge is how old an OpenCode reporter entry may be to count as
// current, the age the workers' account quota uses.
const reporterMaxAge = 15 * time.Minute

type reporterEntry struct {
	Provider    string             `json:"provider"`
	BillingMode worker.BillingMode `json:"billing_mode"`
	ReportedAt  time.Time          `json:"reported_at"`
	Windows     []struct {
		DurationMinutes int64     `json:"duration_minutes"`
		Remaining       *float64  `json:"remaining_percent"`
		ResetsAt        time.Time `json:"resets_at"`
	} `json:"windows"`
}

// reporterQuotaSource lists the optional local reporter opencode-quota.json.
// It lists each entry that passes the checks a worker's quota applies; an
// entry that does not is left out, with a note.
func (s *Service) reporterQuotaSource(now time.Time) (AccountQuotaSource, []string) {
	source := AccountQuotaSource{Source: QuotaSourceReporter, Status: QuotaNoData}
	const optional = "opencode-quota.json is an optional local reporter"
	if s.providerQuotaPath == "" {
		source.Reason = optional + "; none is set up in this service"
		return source, nil
	}

	content, err := readPrivateFile(s.providerQuotaPath, 256<<10)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		source.Reason = optional + "; the file does not exist"
		return source, nil
	case err != nil:
		source.Reason = fmt.Sprintf("opencode-quota.json was not read (it must be a regular file owned by you with mode 0600): %v", err)
		return source, nil
	}

	var entries []reporterEntry
	if err := json.Unmarshal(content, &entries); err != nil {
		source.Reason = "opencode-quota.json is not valid and was ignored"
		return source, []string{"opencode-quota.json is not valid JSON of the reporter's shape and was ignored"}
	}

	var notes []string
	for index, entry := range entries {
		limits, ok := reporterLimits(entry, now)
		if !ok {
			notes = append(notes, fmt.Sprintf("entry %d of opencode-quota.json has no usable reported_at or an invalid window and was ignored", index+1))
			continue
		}
		source.Limits = append(source.Limits, limits...)
	}
	sort.Slice(source.Limits, func(i, j int) bool { return source.Limits[i].Name < source.Limits[j].Name })

	if len(source.Limits) == 0 {
		source.Reason = "opencode-quota.json lists no valid entry"
		return source, notes
	}
	for _, limit := range source.Limits {
		if limit.ReadAt.After(source.ReadAt) {
			source.ReadAt, source.AgeSeconds = limit.ReadAt, limit.AgeSeconds
		}
	}
	source.Status = QuotaAvailable
	if allStale(source.Limits) {
		source.Status, source.Reason = QuotaStale, "every limit of the reporter is stale"
	}

	return source, notes
}

// reporterLimits turns one entry into limits under the checks a worker's
// quota applies. The connection ID of the entry is not passed on.
func reporterLimits(entry reporterEntry, now time.Time) ([]AccountQuotaLimit, bool) {
	if entry.ReportedAt.IsZero() || entry.ReportedAt.After(now) || len(entry.Windows) == 0 {
		return nil, false
	}

	age := ageOf(now, entry.ReportedAt)
	var limits []AccountQuotaLimit
	for _, window := range entry.Windows {
		if window.Remaining == nil || *window.Remaining < 0 || *window.Remaining > 100 || window.DurationMinutes <= 0 || !window.ResetsAt.After(entry.ReportedAt) {
			return nil, false
		}

		limit := AccountQuotaLimit{
			Name:     fmt.Sprintf("%s %s %dm", entry.Provider, entry.BillingMode, window.DurationMinutes),
			Provider: entry.Provider, BillingMode: string(entry.BillingMode),
			UsedPercent: ptr(100 - *window.Remaining), RemainingPercent: ptr(*window.Remaining),
			DurationMinutes: window.DurationMinutes, ResetsAt: window.ResetsAt, ReadAt: entry.ReportedAt, AgeSeconds: int64(age.Seconds()),
		}
		switch {
		case age > reporterMaxAge:
			limit.Stale, limit.StaleReason = true, fmt.Sprintf("read more than %s ago", reporterMaxAge)
		case rolledOver(window.ResetsAt, now):
			limit.Stale, limit.StaleReason = true, "the window reset after the limit was read"
		}
		limits = append(limits, limit)
	}

	return limits, true
}
