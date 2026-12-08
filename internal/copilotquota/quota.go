// Package copilotquota reads how many GitHub AI credits a signed-in Copilot
// user has left. It asks the installed Copilot CLI (account.getQuota over the
// CLI's JSON-RPC server) and so uses the CLI's own sign-in: it passes no token
// to the CLI and never reads OpenCode's stored Copilot token.
//
// It speaks the protocol directly instead of importing the Copilot SDK for Go:
// the SDK module is deprecated in favor of a v2 module, needs a newer Go than
// this repository, brings a dozen transitive modules, and marks the call as
// experimental, while the two calls needed here are a few lines of framing.
package copilotquota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// BinaryEnv names the variable that points to the Copilot CLI when it is not
// on PATH.
const BinaryEnv = "BETTER_ORCHESTRATOR_COPILOT"

// Binary is the Copilot CLI to run: the configured path or "copilot".
func Binary() string {
	if configured := os.Getenv(BinaryEnv); configured != "" {
		return configured
	}

	return "copilot"
}

// ErrNone says the CLI answered but reported no AI credits for the user.
var ErrNone = errors.New("no Copilot AI credits snapshot")

// Quota is the user's remaining AI credits for the current period.
type Quota struct {
	// Unlimited is set when the plan has no limit; the other fields are unset.
	Unlimited bool
	// RemainingPercent is between 0 and 100.
	RemainingPercent float64
	// ResetsAt is when the allowance renews; zero when the CLI gave no date.
	ResetsAt time.Time
}

// Fetch asks the Copilot CLI for the remaining AI credits. It returns ErrNone
// when the CLI reports none for this user.
func Fetch(ctx context.Context, binary string) (Quota, error) {
	result, err := callMethod(ctx, binary, "account.getQuota")
	if err != nil {
		return Quota{}, err
	}

	return Parse(result)
}

// SignedIn reports whether the CLI is signed in, by asking it for the current
// account. It runs the CLI like Fetch and reads no credential itself.
func SignedIn(ctx context.Context, binary string) error {
	result, err := callMethod(ctx, binary, "account.getCurrentAuth")
	if err != nil {
		return err
	}

	var auth struct {
		AuthInfo json.RawMessage `json:"authInfo"`
	}
	if json.Unmarshal(result, &auth) != nil || len(auth.AuthInfo) == 0 || string(auth.AuthInfo) == "null" {
		return errors.New("not signed in")
	}

	return nil
}

type snapshot struct {
	EntitlementRequests    int64      `json:"entitlementRequests"`
	IsUnlimitedEntitlement bool       `json:"isUnlimitedEntitlement"`
	RemainingPercentage    float64    `json:"remainingPercentage"`
	ResetDate              *time.Time `json:"resetDate"`
	// HasQuota is false for a quota the plan does not include; the CLI sends it
	// next to the documented fields.
	HasQuota *bool `json:"hasQuota"`
}

// creditKeys lists the snapshots that can carry AI credits, best first. A paid
// plan reports its credits as premium_interactions; on the Free plan
// premium_interactions has no quota and the monthly credits are in chat. The
// completions snapshot counts code completions, not credits.
var creditKeys = []string{"premium_interactions", "chat"}

// Parse reads the result of account.getQuota. It takes the first snapshot of
// creditKeys that the plan includes and returns ErrNone when there is none.
func Parse(result []byte) (Quota, error) {
	var answer struct {
		QuotaSnapshots map[string]snapshot `json:"quotaSnapshots"`
	}
	if err := json.Unmarshal(result, &answer); err != nil {
		return Quota{}, fmt.Errorf("read quota: %w", err)
	}

	for _, key := range creditKeys {
		entry, found := answer.QuotaSnapshots[key]
		if !found || entry.HasQuota != nil && !*entry.HasQuota {
			continue
		}

		if entry.IsUnlimitedEntitlement || entry.EntitlementRequests == -1 {
			return Quota{Unlimited: true}, nil
		}
		if entry.EntitlementRequests <= 0 || entry.RemainingPercentage < 0 || entry.RemainingPercentage > 100 {
			continue
		}

		quota := Quota{RemainingPercent: entry.RemainingPercentage}
		if entry.ResetDate != nil {
			quota.ResetsAt = *entry.ResetDate
		}

		return quota, nil
	}

	return Quota{}, ErrNone
}
