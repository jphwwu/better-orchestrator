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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// BinaryEnv names a Copilot CLI to run instead of copilot on PATH.
const BinaryEnv = "BETTER_ORCHESTRATOR_COPILOT"

// BinaryName is the Copilot CLI to look up: the one BinaryEnv names, else
// copilot. The quota, the sign-in check, doctor and the Copilot runtime all
// resolve it this way, so they run one executable with one keychain identity.
func BinaryName(getenv func(string) string) string {
	if configured := getenv(BinaryEnv); configured != "" {
		return configured
	}
	return "copilot"
}

// Binary is the absolute path of the Copilot CLI BinaryName names, looked up
// on PATH.
func Binary() (string, error) {
	path, err := exec.LookPath(BinaryName(os.Getenv))
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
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

	// SnapshotKey is the quotaSnapshots entry the numbers come from:
	// premium_interactions or chat.
	SnapshotKey string
	// Unit is what the CLI calls the counts: its fields are named
	// entitlementRequests and usedRequests.
	Unit string
	// Entitled and Used are the counts as the CLI gave them, Remaining the
	// difference, never below zero. With the token-based billing of the
	// recorded Free plan the counts and RemainingPercent can disagree (0 of 200
	// used, 99.9 % left): none of them is derived from another here.
	Entitled, Used, Remaining float64
	// TokenBasedBilling is the snapshot's own tokenBasedBilling; nil when it
	// did not say.
	TokenBasedBilling *bool
}

// Unit is the unit the CLI names for the counts of a snapshot.
const Unit = "requests"

// Fetch asks the Copilot CLI for the remaining AI credits. It returns ErrNone
// when the CLI reports none for this user.
func Fetch(ctx context.Context, binary string) (Quota, error) {
	result, err := callMethod(ctx, binary, nil, "account.getQuota")
	if err != nil {
		return Quota{}, err
	}

	return Parse(result)
}

// ErrNotSignedIn is SignedIn's answer when the CLI has no account.
var ErrNotSignedIn = errors.New("not signed in")

// SignedIn reports whether the CLI is signed in, by asking it for the current
// account. It runs the CLI like Fetch and reads no credential itself.
func SignedIn(ctx context.Context, binary string) error {
	return SignedInWith(ctx, binary, nil)
}

// SignedInWith is SignedIn for a CLI that runs with environment; nil means
// this process's own.
func SignedInWith(ctx context.Context, binary string, environment []string) error {
	result, err := callMethod(ctx, binary, environment, "account.getCurrentAuth")
	if err != nil {
		return err
	}

	var auth struct {
		AuthInfo   json.RawMessage `json:"authInfo"`
		AuthErrors []string        `json:"authErrors"`
	}
	if err := json.Unmarshal(result, &auth); err != nil {
		return fmt.Errorf("could not read the Copilot CLI account answer: %w", err)
	}
	if len(auth.AuthErrors) > 0 {
		if len(auth.AuthErrors) == 1 && auth.AuthErrors[0] == "no login" {
			return ErrNotSignedIn
		}
		// Measured with 1.0.129 for a token GitHub no longer takes: "Failed to
		// fetch PAT user login (401): GitHub returned: Bad credentials".
		if slices.ContainsFunc(auth.AuthErrors, func(text string) bool { return strings.Contains(text, "(401)") }) {
			return fmt.Errorf("%w: GitHub rejected the stored login", ErrNotSignedIn)
		}
		return errors.New("Copilot CLI reported an account error")
	}
	// Without a stored login 1.0.129 answers with an empty object (measured).
	if string(auth.AuthInfo) == "null" || strings.TrimSpace(string(result)) == "{}" {
		return ErrNotSignedIn
	}
	var account map[string]json.RawMessage
	if json.Unmarshal(auth.AuthInfo, &account) != nil || len(account) == 0 {
		return errors.New("Copilot CLI returned no usable account status")
	}

	return nil
}

type snapshot struct {
	// The counts are fractional when the credits are, so they are floats.
	EntitlementRequests    float64    `json:"entitlementRequests"`
	UsedRequests           float64    `json:"usedRequests"`
	IsUnlimitedEntitlement bool       `json:"isUnlimitedEntitlement"`
	RemainingPercentage    float64    `json:"remainingPercentage"`
	ResetDate              *time.Time `json:"resetDate"`
	// HasQuota is false for a quota the plan does not include; the CLI sends it
	// next to the documented fields.
	HasQuota          *bool `json:"hasQuota"`
	TokenBasedBilling *bool `json:"tokenBasedBilling"`
}

// included reports whether the plan includes this quota.
func (s snapshot) included() bool {
	return s.HasQuota == nil || *s.HasQuota
}

// Parse reads the result of account.getQuota. AI credits are the
// premium_interactions snapshot whenever the plan includes it, whatever its
// numbers say. Only when it is missing or has hasQuota false, the credits are
// the chat snapshot. The completions snapshot counts code completions, not
// credits. With neither snapshot, Parse returns ErrNone.
//
// Unverified: the choice of premium_interactions for paid plans is an
// assumption. The only recording is from the Copilot Free plan, where
// premium_interactions has hasQuota false and chat carries the monthly credits
// (testdata/getquota-free-plan.json).
func Parse(result []byte) (Quota, error) {
	var answer struct {
		QuotaSnapshots map[string]snapshot `json:"quotaSnapshots"`
	}
	if err := json.Unmarshal(result, &answer); err != nil {
		return Quota{}, fmt.Errorf("read quota: %w", err)
	}

	key := "premium_interactions"
	entry, found := answer.QuotaSnapshots[key]
	if !found || !entry.included() {
		key = "chat"
		entry, found = answer.QuotaSnapshots[key]
		if !found || !entry.included() {
			return Quota{}, ErrNone
		}
	}

	if entry.IsUnlimitedEntitlement || entry.EntitlementRequests == -1 {
		return Quota{Unlimited: true, SnapshotKey: key, Unit: Unit, TokenBasedBilling: entry.TokenBasedBilling}, nil
	}

	// Usage past the allowance (overage) reports a negative share: 0 % left.
	quota := Quota{
		RemainingPercent: min(max(entry.RemainingPercentage, 0), 100),
		SnapshotKey:      key, Unit: Unit, TokenBasedBilling: entry.TokenBasedBilling,
		Entitled: entry.EntitlementRequests, Used: entry.UsedRequests,
		Remaining: max(entry.EntitlementRequests-entry.UsedRequests, 0),
	}
	if entry.ResetDate != nil {
		quota.ResetsAt = *entry.ResetDate
	}

	return quota, nil
}
