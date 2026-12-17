package providerquota

import (
	"context"
	"errors"
	"time"
)

// OpenRouterKey is the limit and usage of one OpenRouter API key, in USD.
type OpenRouterKey struct {
	// Limit is the key's spending limit; nil when none is set.
	Limit *float64
	// LimitRemaining is what is left of the limit; nil without a limit.
	LimitRemaining *float64
	// LimitReset is how often the limit resets (daily, weekly or monthly);
	// empty when it never does.
	LimitReset string
	// Usage is the key's spending over its whole life, the others over the
	// current UTC day, week and month.
	Usage, UsageDaily, UsageWeekly, UsageMonthly *float64
}

// OpenRouterCredits is the balance of the OpenRouter account, in USD.
type OpenRouterCredits struct {
	TotalCredits, TotalUsage float64
}

// Remaining is what is left of the account's credits.
func (c OpenRouterCredits) Remaining() float64 { return c.TotalCredits - c.TotalUsage }

// OpenRouter is what the two endpoints answered: either part may be missing,
// with the error that took its place.
type OpenRouter struct {
	Key        *OpenRouterKey
	KeyErr     error
	Credits    *OpenRouterCredits
	CreditsErr error
}

// OpenRouter reads the key's limit (GET /api/v1/key) and the account's
// credits (GET /api/v1/credits). The label of the key, which can show a part
// of it, is not read. It fails only when neither endpoint answered.
func (c Client) OpenRouter(ctx context.Context, key string) (OpenRouter, error) {
	var answer OpenRouter

	var keyAnswer struct {
		Data *struct {
			Limit          *float64 `json:"limit"`
			LimitRemaining *float64 `json:"limit_remaining"`
			LimitReset     *string  `json:"limit_reset"`
			Usage          *float64 `json:"usage"`
			UsageDaily     *float64 `json:"usage_daily"`
			UsageWeekly    *float64 `json:"usage_weekly"`
			UsageMonthly   *float64 `json:"usage_monthly"`
		} `json:"data"`
	}
	answer.KeyErr = c.get(ctx, orDefault(c.OpenRouterKey, OpenRouterKeyURL), key, &keyAnswer)
	if answer.KeyErr == nil && keyAnswer.Data == nil {
		answer.KeyErr = ErrShape
	}
	if answer.KeyErr == nil {
		data := keyAnswer.Data
		answer.Key = &OpenRouterKey{Limit: data.Limit, LimitRemaining: data.LimitRemaining,
			Usage: data.Usage, UsageDaily: data.UsageDaily, UsageWeekly: data.UsageWeekly, UsageMonthly: data.UsageMonthly}
		if data.LimitReset != nil {
			answer.Key.LimitReset = *data.LimitReset
		}
	}

	var creditsAnswer struct {
		Data *struct {
			TotalCredits *float64 `json:"total_credits"`
			TotalUsage   *float64 `json:"total_usage"`
		} `json:"data"`
	}
	answer.CreditsErr = c.get(ctx, orDefault(c.OpenRouterCredits, OpenRouterCredsURL), key, &creditsAnswer)
	if answer.CreditsErr == nil && (creditsAnswer.Data == nil || creditsAnswer.Data.TotalCredits == nil || creditsAnswer.Data.TotalUsage == nil) {
		answer.CreditsErr = ErrShape
	}
	if answer.CreditsErr == nil {
		answer.Credits = &OpenRouterCredits{TotalCredits: *creditsAnswer.Data.TotalCredits, TotalUsage: *creditsAnswer.Data.TotalUsage}
	}

	if answer.Key == nil && answer.Credits == nil {
		return answer, errors.Join(answer.KeyErr, answer.CreditsErr)
	}

	return answer, nil
}

// NextOpenRouterReset is when a key limit that resets every period resets
// next: OpenRouter resets limits at midnight UTC, a weekly one on Monday and
// a monthly one on the first of the month. It is zero for another period.
func NextOpenRouterReset(period string, now time.Time) time.Time {
	now = now.UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case "daily":
		return midnight.AddDate(0, 0, 1)
	case "weekly":
		days := (8 - int(midnight.Weekday())) % 7
		if days == 0 {
			days = 7
		}
		return midnight.AddDate(0, 0, days)
	case "monthly":
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
	}
	return time.Time{}
}
