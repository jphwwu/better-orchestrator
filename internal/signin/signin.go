// Package signin asks a worker runtime whether the user is signed in. Doctor
// and the service's start path share these probes, so both give the same
// answer and name the same fix. A probe never prompts and never writes.
package signin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
)

// ProbeTimeout bounds every program a probe runs; WaitDelay then bounds the
// wait for its output pipes after a kill, so a stuck child cannot hang a probe.
const (
	ProbeTimeout = 15 * time.Second
	WaitDelay    = 2 * time.Second
)

// CacheTTL is how long a successful probe is trusted. A failure is never
// cached.
const CacheTTL = 3 * time.Minute

// NotRunError reports that a program could not run at all: it did not start or
// it timed out. A program that ran and exited with an error is not one; that
// is its answer.
type NotRunError struct{ Err error }

func (e *NotRunError) Error() string { return e.Err.Error() }

func (e *NotRunError) Unwrap() error { return e.Err }

// Environment is everything a probe reads from the machine, so tests can
// replace it.
type Environment struct {
	Getenv   func(string) string
	LookPath func(string) (string, error)
	// Run runs a program with extra environment entries and returns its
	// standard output. It returns a *NotRunError when the program could not
	// run or timed out.
	Run func(ctx context.Context, env []string, name string, args ...string) (string, error)
	// OpenCodeProvider says whether OpenCode's own rule covers a provider; it
	// returns an *opencode.NotConnectedError only when the provider is
	// certainly missing. Nil means opencode.CheckProvider.
	OpenCodeProvider func(ctx context.Context, binary, provider string) error
	// CopilotSignedIn asks whether the Copilot CLI of a worker is signed in.
	// Nil means copilot.SignedIn.
	CopilotSignedIn func(ctx context.Context, binary string) error
}

// DefaultEnvironment reads the real machine.
func DefaultEnvironment() Environment {
	return Environment{Getenv: os.Getenv, LookPath: exec.LookPath, Run: RunCommand}
}

// RunCommand runs a program under ProbeTimeout and returns its standard output.
func RunCommand(ctx context.Context, env []string, name string, args ...string) (string, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()

	command := exec.CommandContext(ctx, name, args...)
	command.WaitDelay = WaitDelay
	command.Env = append(os.Environ(), env...)
	output, err := command.Output()
	if err == nil {
		return string(output), nil
	}
	if errors.Is(parent.Err(), context.Canceled) {
		return string(output), &NotRunError{fmt.Errorf("%s canceled", name)}
	}
	if ctx.Err() != nil {
		return string(output), &NotRunError{fmt.Errorf("%s timed out after %s", name, ProbeTimeout)}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return string(output), &NotRunError{err}
	}

	return string(output), err
}

// NotInstalledError is the refusal of a runtime whose program was not found.
// The service recognizes it through RuntimeMissing to name the runtimes that
// are installed instead.
type NotInstalledError struct{ err error }

func (e *NotInstalledError) Error() string { return e.err.Error() }

// RuntimeMissing marks the error as a missing program.
func (e *NotInstalledError) RuntimeMissing() bool { return true }

// CouldNotCheckError is the refusal of a probe that could not run, as
// opposed to one that ran and found the user signed out. Nothing is known
// about the sign-in then; the start still refuses.
type CouldNotCheckError struct{ err error }

func (e *CouldNotCheckError) Error() string { return e.err.Error() }

func (e *CouldNotCheckError) Unwrap() error { return e.err }

// SignInUnknown marks the error for callers that tell it from a signed-out
// answer without importing this package.
func (e *CouldNotCheckError) SignInUnknown() bool { return true }

// State is what a probe found.
type State int

const (
	// SignedIn means the runtime answered that the user is signed in.
	SignedIn State = iota
	// SignedOut means the runtime answered that the user is not.
	SignedOut
	// Failed means the probe did not give a usable sign-in answer.
	Failed
	Missing
	VersionUnreadable
	WrongRelease
	signInNotRequired
)

// Finding keeps the reason for the runtime's availability with the version
// observation used to check its pin.
type Finding struct {
	Path, Version, Detail string
	State                 State
}

// Runtime is one worker runtime and how to probe it.
type Runtime struct {
	ID, Name, EnvVar, DefaultBinary string
	Install, Login                  string

	signedIn func(ctx context.Context, env Environment, binary, provider string) (State, string)
}

// Runtimes lists the runtimes in the order doctor reports them.
func Runtimes() []Runtime {
	return []Runtime{
		{
			ID: "codex", Name: "Codex", EnvVar: "BETTER_ORCHESTRATOR_CODEX", DefaultBinary: "codex",
			Install: "npm install -g @openai/codex", Login: "codex login",
			signedIn: codexSignedIn,
		},
		{
			ID: "claude-code", Name: "Claude Code", EnvVar: "BETTER_ORCHESTRATOR_CLAUDE", DefaultBinary: "claude",
			Install: "https://code.claude.com/docs/en/setup", Login: "claude auth login",
			signedIn: func(ctx context.Context, env Environment, binary, _ string) (State, string) {
				output, err := env.Run(ctx, nil, binary, "auth", "status", "--json")
				if failed(err) {
					return Failed, err.Error()
				}
				var status struct {
					LoggedIn *bool `json:"loggedIn"`
				}
				if json.Unmarshal([]byte(output), &status) != nil || status.LoggedIn == nil {
					return Failed, probeFailure(err, "Claude Code returned no login status")
				}
				if !*status.LoggedIn {
					return SignedOut, "not signed in"
				}
				if err != nil {
					return Failed, err.Error()
				}

				return SignedIn, "signed in"
			},
		},
		{
			ID: "opencode", Name: "OpenCode", EnvVar: "BETTER_ORCHESTRATOR_OPENCODE", DefaultBinary: "opencode",
			Install: "https://opencode.ai", Login: "opencode auth login",
			signedIn: openCodeSignedIn,
		},
		{
			ID: "copilot", Name: "Copilot CLI", EnvVar: copilotquota.BinaryEnv, DefaultBinary: "copilot",
			Install: "https://docs.github.com/copilot/how-tos/copilot-cli", Login: "copilot login",
			signedIn: copilotSignedIn,
		},
	}
}

// copilotSignedIn asks the Copilot CLI for its account as a worker would run
// it. It reads no credential itself.
func copilotSignedIn(ctx context.Context, env Environment, binary, _ string) (State, string) {
	check := env.CopilotSignedIn
	if check == nil {
		check = copilot.SignedIn
	}
	err := check(ctx, binary)
	switch {
	case err == nil:
		return SignedIn, "signed in"
	case errors.Is(err, copilotquota.ErrNotSignedIn):
		return SignedOut, err.Error()
	default:
		return Failed, err.Error()
	}
}

// Lookup finds a runtime by its ID.
func Lookup(id string) (Runtime, bool) {
	for _, runtime := range Runtimes() {
		if runtime.ID == id {
			return runtime, true
		}
	}

	return Runtime{}, false
}

func failed(err error) bool {
	var notRun *NotRunError

	return errors.As(err, &notRun)
}

func codexSignedIn(ctx context.Context, env Environment, binary, _ string) (State, string) {
	output, err := env.Run(ctx, nil, binary, "login", "status")
	if failed(err) {
		return Failed, err.Error()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		output += "\n" + string(exit.Stderr)
	}
	for line := range strings.SplitSeq(output, "\n") {
		if strings.EqualFold(strings.TrimSpace(line), "Not logged in") {
			return SignedOut, "not signed in"
		}
	}
	if err != nil {
		return Failed, err.Error()
	}
	return SignedIn, "signed in"
}

func probeFailure(err error, detail string) string {
	if err != nil {
		return detail + ": " + err.Error()
	}
	return detail
}

// authProvider is one entry of `opencode auth list --format json`.
type authProvider struct {
	ID          string            `json:"id"`
	Connections []json.RawMessage `json:"connections"`
}

func openCodeSignedIn(ctx context.Context, env Environment, binary, provider string) (State, string) {
	if provider != "" {
		// A start's question: the worker's own rule for a chosen provider, so
		// both can never disagree. It lets a start through when it cannot decide.
		check := env.OpenCodeProvider
		if check == nil {
			check = opencode.CheckProvider
		}
		if err := check(ctx, binary, provider); err != nil {
			return SignedOut, err.Error()
		}

		return SignedIn, provider + " is available"
	}

	// Doctor's advisory question: is any provider connected? An in-memory
	// database keeps the probe from writing OpenCode's own.
	output, err := env.Run(ctx, []string{opencode.InMemoryDatabaseEnv}, binary, "auth", "list", "--format", "json")
	if err != nil {
		return Failed, err.Error()
	}

	var providers []authProvider
	if json.Unmarshal([]byte(output), &providers) != nil || providers == nil {
		return Failed, "OpenCode returned no provider list"
	}
	if len(providers) == 0 {
		return SignedOut, "no provider connected"
	}

	return SignedIn, fmt.Sprintf("%d provider(s) connected", len(providers))
}

// Binary returns the path of the runtime's program: the one its environment
// variable names, else the default, looked up on the path.
func (r Runtime) Binary(env Environment) (string, error) {
	binary := r.DefaultBinary
	if configured := env.Getenv(r.EnvVar); configured != "" {
		binary = configured
	}

	return env.LookPath(binary)
}

// Version runs the runtime's program with --version and returns what it
// prints, which is all runtime_capabilities reads of an installation: no
// session starts. binary overrides the program (Codex has its own setting);
// empty means the one Binary finds. The program is not run in a sandbox,
// like the sign-in probes.
func (r Runtime) Version(ctx context.Context, env Environment, binary string) (string, error) {
	path := binary
	if path == "" {
		var err error
		if path, err = r.Binary(env); err != nil {
			return "", fmt.Errorf("%s is not installed or not found (set %s if it lives elsewhere)", r.Name, r.EnvVar)
		}
	} else if resolved, err := env.LookPath(path); err == nil {
		path = resolved
	}

	output, err := env.Run(ctx, nil, path, "--version")
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", r.Name, err)
	}
	return strings.TrimSpace(output), nil
}

// Diagnose reads the version and sign-in for a report without starting a worker.
func (r Runtime) Diagnose(ctx context.Context, env Environment) Finding {
	return r.probe(ctx, env, "", true)
}

func (r Runtime) probe(ctx context.Context, env Environment, provider string, diagnose bool) Finding {
	path, err := r.Binary(env)
	if err != nil {
		return Finding{State: Missing}
	}

	finding := Finding{Path: path}
	pinned := r.ID == "copilot"
	if diagnose || pinned {
		output, err := env.Run(ctx, nil, path, "--version")
		line, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
		if err == nil {
			finding.Version = line
		}
		if pinned && err != nil {
			finding.State = VersionUnreadable
			finding.Detail = fmt.Sprintf("could not read the %s release: %v", r.Name, err)
			return finding
		}
		if pinned {
			if err := copilot.CheckVersion(output); err != nil {
				finding.State, finding.Detail = WrongRelease, err.Error()
				if copilot.ReleaseOf(output) == "" {
					finding.State = VersionUnreadable
				}
				return finding
			}
		}
	}

	if !diagnose && r.ID == "opencode" && provider == "" {
		// Workers can use OpenCode's free models without a connection.
		finding.State = signInNotRequired
	} else {
		finding.State, finding.Detail = r.signedIn(ctx, env, path, provider)
	}
	return finding
}

// Check reports the refusal, if any, for a worker start.
func (r Runtime) Check(ctx context.Context, env Environment, provider string) error {
	finding := r.probe(ctx, env, provider, false)
	detail := finding.Detail
	switch finding.State {
	case Missing:
		return &NotInstalledError{err: fmt.Errorf("%s is not installed or not found (set %s if it lives elsewhere); install: %s", r.Name, r.EnvVar, r.Install)}
	case VersionUnreadable:
		return &CouldNotCheckError{err: errors.New(detail)}
	case WrongRelease:
		return errors.New(detail)
	case SignedOut:
		if r.ID == "opencode" {
			// The detail already names the provider and what to run.
			return fmt.Errorf("%s: %s", r.Name, detail)
		}

		return fmt.Errorf("%s is not signed in (%s); sign in with: %s", r.Name, detail, r.Login)
	case Failed:
		return &CouldNotCheckError{err: fmt.Errorf("could not check the %s sign-in: %s; run doctor to see the state of the runtimes", r.Name, detail)}
	default:
		return nil
	}
}

// Checker runs Check and remembers successes for CacheTTL, so parallel starts
// do not each run the probe. Failures are probed again every time. One probe
// per runtime and provider runs at a time and callers for the same key wait
// for it; a different key never waits, and a waiter leaves when its context
// ends.
type Checker struct {
	env Environment
	now func() time.Time

	mu       sync.Mutex
	last     map[string]time.Time
	inFlight map[string]*probeRun
}

type probeRun struct {
	done chan struct{}
	err  error
}

// NewChecker returns a Checker that reads the real machine.
func NewChecker() *Checker {
	return newChecker(DefaultEnvironment(), time.Now)
}

func newChecker(env Environment, now func() time.Time) *Checker {
	return &Checker{env: env, now: now, last: make(map[string]time.Time), inFlight: make(map[string]*probeRun)}
}

// Check returns nil when the user is signed in to the runtime, else the
// refusal. An unknown runtime ID is not this package's to judge and passes.
func (c *Checker) Check(ctx context.Context, runtimeID, provider string) error {
	runtime, known := Lookup(runtimeID)
	if !known {
		return nil
	}

	key := runtimeID + "/" + strings.TrimSpace(provider)
	c.mu.Lock()
	if at, found := c.last[key]; found && c.now().Sub(at) < CacheTTL {
		c.mu.Unlock()

		return nil
	}
	run, running := c.inFlight[key]
	if !running {
		run = &probeRun{done: make(chan struct{})}
		c.inFlight[key] = run
		// The probe outlives a caller that gives up, so callers waiting for
		// the same key still get its answer. Its programs have timeouts.
		go c.probe(context.WithoutCancel(ctx), runtime, provider, key, run)
	}
	c.mu.Unlock()

	select {
	case <-run.done:
		return run.err
	case <-ctx.Done():
		return &CouldNotCheckError{err: fmt.Errorf("could not check the %s sign-in: %w", runtime.Name, ctx.Err())}
	}
}

func (c *Checker) probe(ctx context.Context, runtime Runtime, provider, key string, run *probeRun) {
	err := runtime.Check(ctx, c.env, provider)

	c.mu.Lock()
	delete(c.inFlight, key)
	if err == nil {
		c.last[key] = c.now()
	} else {
		delete(c.last, key)
	}
	c.mu.Unlock()

	run.err = err
	close(run.done)
}
