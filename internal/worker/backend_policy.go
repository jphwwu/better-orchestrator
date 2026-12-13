package worker

// Availability is implemented by a backend that may be withheld from
// discovery and execution.
type Availability interface {
	Available() bool
}

// StartRestrictor answers which starts a runtime refuses before it checks model settings.
type StartRestrictor interface {
	StartRestrictions(role Role) StartRestrictions
}

type StartRestrictions struct {
	Role       error
	GitHubRead error
}

// StartModelValidator checks explicit model and effort syntax without opening a session.
// A nil effort is omitted; a pointer to an empty string is an explicit setting.
type StartModelValidator interface {
	ValidateStartModel(model string, effort *string) error
}

// ModelChangeSupport answers how to apply new settings to an existing worker.
type ModelChangeSupport interface {
	ModelChange() ModelChange
}

type ModelChange struct {
	// InSession allows follow-up settings and a pending choice for a failed request.
	InSession bool
	// ReopenMissingModel allows retrying a failed request with a fresh session
	// and tells the caller what to supply when the replacement model is missing.
	ReopenMissingModel string
}

// ModelCheckSupport says when the service should check explicit settings
// against the runtime's live catalog.
type ModelCheckSupport interface {
	ModelChecks() ModelChecks
}

type ModelChecks struct {
	// AtStart defers a worker's check until its session opens and asks for
	// the same check in a throwaway directory before admitting a reviewer.
	AtStart bool
	// BeforeRestart asks for a preflight before a cancellation or retry.
	BeforeRestart bool
}

// ProviderSignIn describes sign-in checks that depend on the chosen model.
type ProviderSignIn interface {
	SignInProvider(model string) (provider, defaultCheckNote string)
}

// SessionHome supplies the private directory that holds a worker's native sessions.
type SessionHome interface {
	SessionHome(stateDir, workerID string) string
}

// UnthrottledCommands reports that heavy runtime commands can be counted from
// their tool updates but cannot wait for a heavy-command slot before running.
type UnthrottledCommands interface {
	CountCommandsWithoutWaiting() bool
}

// PlanLimitsRefresher asks an open session for the account's plan limits
// and reports whether there was a session to ask.
type PlanLimitsRefresher interface {
	RefreshPlanLimits() bool
}
