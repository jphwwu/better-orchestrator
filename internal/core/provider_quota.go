package core

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
	"golang.org/x/sys/unix"
)

type AccountQuota struct {
	Status     string        `json:"status,omitempty"`
	ReportedAt time.Time     `json:"reported_at,omitzero"`
	Windows    []QuotaWindow `json:"windows,omitempty"`
	// Unlimited is set when the plan has no limit, which a Copilot plan can
	// report; such a quota has no windows.
	Unlimited bool `json:"unlimited,omitempty"`
}

// QuotaWindow is the share of an allowance still left. A Copilot allowance
// renews at a date, not after a fixed span, so its window has no duration.
type QuotaWindow struct {
	DurationMinutes int64     `json:"duration_minutes,omitempty"`
	Remaining       float64   `json:"remaining_percent"`
	ResetsAt        time.Time `json:"resets_at,omitzero"`
}

func (w Worker) accountQuotaSnapshot(now time.Time) *AccountQuota {
	if w.Runtime != RuntimeOpenCode {
		return nil
	}

	if w.AccountQuota == nil {
		if w.BillingMode == worker.BillingCopilot {
			// A failed query or a plan without credits shows nothing.
			return nil
		}

		return &AccountQuota{Status: "unavailable"}
	}

	const maximumAge = 15 * time.Minute
	quota := *w.AccountQuota
	quota.Windows = slices.Clone(quota.Windows)
	if now.Sub(quota.ReportedAt) > maximumAge || slices.ContainsFunc(quota.Windows, func(window QuotaWindow) bool {
		return !window.ResetsAt.IsZero() && !window.ResetsAt.After(now)
	}) {
		quota.Status = "stale"
	}

	return &quota
}

type quotaReport []struct {
	Provider     string             `json:"provider"`
	CredentialID string             `json:"credential_id"`
	BillingMode  worker.BillingMode `json:"billing_mode"`
	ReportedAt   time.Time          `json:"reported_at"`
	Windows      []struct {
		DurationMinutes int64     `json:"duration_minutes"`
		Remaining       *float64  `json:"remaining_percent"`
		ResetsAt        time.Time `json:"resets_at"`
	} `json:"windows"`
}

func readQuotaReport(path string) quotaReport {
	var report quotaReport
	if json.Unmarshal(privateQuotaReport(path), &report) != nil {
		return nil
	}

	return report
}

func (run *workerRun) setOpenCodeAccess(provider, model string, access worker.Access, quotaPath string) {
	if run.worker.Provider != provider || run.openCodeAccess != access || run.worker.BillingMode != access.BillingMode {
		run.worker.AccountQuota = nil
	}
	run.openCodeAccess = access
	run.worker.Provider, run.worker.EffectiveModel = provider, model
	run.worker.BillingMode = access.BillingMode
	if access.CredentialID != "" {
		run.refreshAccountQuota(readQuotaReport(quotaPath))
	}
}

func (run *workerRun) refreshAccountQuota(report quotaReport) {
	quota, valid := report.lookup(run.worker.Provider, run.openCodeAccess)
	if valid {
		run.worker.AccountQuota = quota
		return
	}

	if previous := run.worker.AccountQuota; previous != nil {
		stale := *previous
		stale.Status = "stale"
		run.worker.AccountQuota = &stale
	}
}

func (report quotaReport) lookup(provider string, access worker.Access) (*AccountQuota, bool) {
	if report == nil {
		return nil, false
	}
	if access.CredentialID == "" {
		return nil, true
	}

	var matched *AccountQuota
	for _, entry := range report {
		if entry.Provider != provider || entry.CredentialID != access.CredentialID || entry.BillingMode != access.BillingMode {
			continue
		}
		if matched != nil || entry.ReportedAt.IsZero() || entry.ReportedAt.After(time.Now()) || len(entry.Windows) == 0 {
			return nil, false
		}

		matched = &AccountQuota{Status: "available", ReportedAt: entry.ReportedAt}
		for _, value := range entry.Windows {
			if value.Remaining == nil || *value.Remaining < 0 || *value.Remaining > 100 ||
				value.DurationMinutes <= 0 || !value.ResetsAt.After(entry.ReportedAt) {
				return nil, false
			}

			matched.Windows = append(matched.Windows, QuotaWindow{
				DurationMinutes: value.DurationMinutes, Remaining: *value.Remaining, ResetsAt: value.ResetsAt,
			})
		}
	}

	return matched, true
}

func privateQuotaReport(path string) []byte {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}

	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil
	}

	const maximumSize = 256 << 10
	content, err := io.ReadAll(io.LimitReader(file, maximumSize+1))
	if err != nil || len(content) > maximumSize {
		return nil
	}

	return content
}
