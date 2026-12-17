package core

import (
	"fmt"
	"sort"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/keychain"
)

// providerStaleAfter is the age after which a provider's values are stale:
// a view or a call reads them again after five minutes, so an older value
// means the reads failed since.
const providerStaleAfter = 2 * quotaReadInterval

// keyReason says what to do about a missing or refused key.
func keyReason(keys QuotaKeyStore, service, provider string, read storedRead) string {
	command := keys.SetupCommand(service)
	if read.Rejected {
		return fmt.Sprintf("%s; replace the key in the Keychain with: %s", read.Failure, command)
	}
	if read.Failure != "no key set up" {
		return read.Failure
	}
	return fmt.Sprintf("no key set up: add the %s API key to the macOS Keychain with: %s", provider, command)
}

// providerSource fills the status and reason of a provider source from the
// age of its values and the last read.
func providerSource(source AccountQuotaSource, readAt time.Time, read storedRead, hasRead bool, failure string, now time.Time) AccountQuotaSource {
	age := ageOf(now, readAt)
	source.ReadAt, source.AgeSeconds = readAt, int64(age.Seconds())
	failed := hasRead && read.AttemptedAt.After(readAt) && failure != ""
	switch {
	case len(source.Limits) == 0:
		source.Status = QuotaNoData
		if source.Reason == "" {
			source.Reason = "the answer held no limits"
		}
	case allStale(source.Limits):
		source.Status, source.Reason = QuotaStale, "every limit has reset since it was read"
	case age > providerStaleAfter || failed:
		source.Status, source.Reason = QuotaStale, fmt.Sprintf("last read %s ago", describeAge(age))
		if failed {
			source.Reason += "; the last read failed: " + failure
		}
	default:
		source.Status = QuotaAvailable
	}
	return source
}

func openCodeGoQuotaSource(doc planLimitsDocument, now time.Time, keys QuotaKeyStore, providers ProviderQuotaClient) AccountQuotaSource {
	source := AccountQuotaSource{Source: QuotaSourceOpenCodeGo, Status: QuotaNoData}
	if keys == nil || providers == nil {
		source.Reason = "the OpenCode Go quota is not read in this service"
		return source
	}

	read, hasRead := doc.Reads[quotaReadOpenCodeGo]
	failure := ""
	if hasRead && read.Failure != "" {
		failure = keyReason(keys, keychain.OpenCodeGoService, "OpenCode Go", read)
	}
	snapshot := doc.OpenCodeGo
	if snapshot == nil {
		source.Reason = "no data: the OpenCode Go quota has not been read yet"
		if failure != "" {
			source.Reason = "no data: " + failure
		}
		return source
	}

	age := int64(ageOf(now, snapshot.ReadAt).Seconds())
	for _, meter := range snapshot.Meters {
		limit := AccountQuotaLimit{Name: meter.Name, DurationMinutes: meter.DurationMinutes, Status: meter.Status, ResetsAt: meter.ResetsAt,
			UsedPercent: meter.UsedPercent, RemainingPercent: meter.RemainingPercent, ReadAt: snapshot.ReadAt, AgeSeconds: age}
		switch {
		case limit.UsedPercent == nil && limit.RemainingPercent != nil:
			limit.UsedPercent = ptr(100 - *limit.RemainingPercent)
		case limit.RemainingPercent == nil && limit.UsedPercent != nil:
			limit.RemainingPercent = ptr(100 - *limit.UsedPercent)
		}
		if rolledOver(meter.ResetsAt, now) {
			limit.Stale, limit.StaleReason = true, "the window reset after the limit was read"
		}
		source.Limits = append(source.Limits, limit)
	}
	if len(source.Limits) == 0 {
		source.Reason = "no data: OpenCode Go reported no meters"
	}

	return providerSource(source, snapshot.ReadAt, read, hasRead, failure, now)
}

func openRouterQuotaSource(doc planLimitsDocument, now time.Time, keys QuotaKeyStore, providers ProviderQuotaClient) AccountQuotaSource {
	source := AccountQuotaSource{Source: QuotaSourceOpenRouter, Status: QuotaNoData}
	if keys == nil || providers == nil {
		source.Reason = "the OpenRouter quota is not read in this service"
		return source
	}

	read, hasRead := doc.Reads[quotaReadOpenRouter]
	failure := ""
	if hasRead && read.Failure != "" {
		failure = keyReason(keys, keychain.OpenRouterService, "OpenRouter", read)
	}
	snapshot := doc.OpenRouter
	if snapshot == nil {
		source.Reason = "no data: the OpenRouter quota has not been read yet"
		if failure != "" {
			source.Reason = "no data: " + failure
		}
		return source
	}

	age := int64(ageOf(now, snapshot.ReadAt).Seconds())
	if credits := snapshot.Credits; credits != nil {
		source.Limits = append(source.Limits, AccountQuotaLimit{Name: "account credits", Unit: "USD",
			LimitUSD: ptr(credits.Total), UsedUSD: ptr(credits.Used), RemainingUSD: ptr(credits.Total - credits.Used),
			ReadAt: snapshot.ReadAt, AgeSeconds: age})
	}
	if key := snapshot.Key; key != nil && key.Limit != nil {
		limit := AccountQuotaLimit{Name: "key limit", Unit: "USD", LimitUSD: key.Limit, RemainingUSD: key.LimitRemaining,
			ResetPeriod: key.LimitReset, ResetsAt: key.ResetsAt, ReadAt: snapshot.ReadAt, AgeSeconds: age}
		switch key.LimitReset {
		case "daily":
			limit.UsedUSD = key.UsageDaily
		case "weekly":
			limit.UsedUSD = key.UsageWeekly
		case "monthly":
			limit.UsedUSD = key.UsageMonthly
		default:
			limit.UsedUSD = key.Usage
		}
		if rolledOver(key.ResetsAt, now) {
			limit.Stale, limit.StaleReason = true, "the limit reset after it was read"
		}
		source.Limits = append(source.Limits, limit)
	}

	var notes []string
	if snapshot.CreditsFailure != "" {
		notes = append(notes, "the account credits were not read: "+snapshot.CreditsFailure)
	}
	if snapshot.KeyFailure != "" {
		notes = append(notes, "the key limit was not read: "+snapshot.KeyFailure)
	} else if snapshot.Key != nil && snapshot.Key.Limit == nil {
		notes = append(notes, "the key has no limit of its own")
	}
	if len(source.Limits) == 0 {
		source.Reason = "no data"
	}
	source = providerSource(source, snapshot.ReadAt, read, hasRead, failure, now)
	for _, note := range notes {
		if source.Reason != "" {
			source.Reason += "; "
		}
		source.Reason += note
	}

	return source
}

// codexAccountQuotaSource adds to the Codex source what a short App Server
// read gave besides the two windows, and says why that read failed.
func codexAccountQuotaSource(source AccountQuotaSource, doc planLimitsDocument, now time.Time) AccountQuotaSource {
	read, hasRead := doc.Reads[quotaReadCodex]
	failed := hasRead && read.Failure != "" && (doc.Codex == nil || read.AttemptedAt.After(doc.Codex.ReadAt))
	switch {
	case source.Status == QuotaNoData && failed:
		source.Reason = "no data: " + read.Failure
	case source.Status == QuotaNoData:
		source.Reason = "no data: the Codex limits have not been read yet"
	case source.Status == QuotaStale && failed:
		source.Reason = fmt.Sprintf("last read %s ago; the last read failed: %s", describeAge(ageOf(now, source.ReadAt)), read.Failure)
	case source.Status == QuotaStale && !allStale(source.Limits):
		source.Reason = fmt.Sprintf("last read %s ago; Codex limits are re-read every 5 minutes while a Codex session is open, and otherwise at most every 5 minutes when quotas are asked for",
			describeAge(ageOf(now, source.ReadAt)))
	}

	account := doc.CodexAccount
	if account == nil {
		return source
	}
	age := int64(ageOf(now, account.ReadAt).Seconds())
	window := func(name, id string, stored *storedWindow) {
		if stored == nil {
			return
		}
		limit := AccountQuotaLimit{Name: name, LimitID: id, UsedPercent: stored.UsedPercent, DurationMinutes: stored.DurationMinutes,
			ResetsAt: stored.ResetsAt, ReadAt: account.ReadAt, AgeSeconds: age}
		if rolledOver(stored.ResetsAt, now) {
			limit.Stale, limit.StaleReason = true, "the window reset after the limit was read"
		}
		source.Limits = append(source.Limits, limit)
	}
	buckets := append([]storedCodexBucket(nil), account.Buckets...)
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].LimitID < buckets[j].LimitID })
	for _, bucket := range buckets {
		if bucket.LimitID == "codex" || bucket.LimitID == "" {
			// The account's own limit is the primary and secondary above.
			continue
		}
		name := bucket.LimitName
		if name == "" {
			name = bucket.LimitID
		}
		window(name+" primary", bucket.LimitID, bucket.Primary)
		window(name+" secondary", bucket.LimitID, bucket.Secondary)
	}
	if credits := account.Credits; credits != nil {
		source.Limits = append(source.Limits, AccountQuotaLimit{Name: "credits", HasCredits: ptr(credits.HasCredits), Unlimited: credits.Unlimited,
			Balance: credits.Balance, ReadAt: account.ReadAt, AgeSeconds: age})
	}
	if individual := account.Individual; individual != nil {
		limit := AccountQuotaLimit{Name: "individual limit", Used: individual.Used, Entitled: individual.Limit, Remaining: individual.Remaining,
			Unit: individual.Unit, ResetsAt: individual.ResetsAt, ReadAt: account.ReadAt, AgeSeconds: age}
		if limit.Remaining == nil && limit.Used != nil && limit.Entitled != nil {
			limit.Remaining = ptr(max(*limit.Entitled-*limit.Used, 0))
		}
		if rolledOver(individual.ResetsAt, now) {
			limit.Stale, limit.StaleReason = true, "the limit reset after it was read"
		}
		source.Limits = append(source.Limits, limit)
	}
	if source.Status == QuotaNoData && len(source.Limits) > 0 {
		source.Status, source.Reason = QuotaAvailable, ""
		source.ReadAt, source.AgeSeconds = account.ReadAt, age
		if ageOf(now, account.ReadAt) > providerStaleAfter {
			source.Status, source.Reason = QuotaStale, fmt.Sprintf("last read %s ago", describeAge(ageOf(now, account.ReadAt)))
		}
	}

	return source
}
