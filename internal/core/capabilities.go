package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Backends can describe what they offer (worker.Describer). The start
// validators, the unavailability flags of
// list_workers (the backends' SendNowUnavailable and StopEndsSession) and
// runtime_capabilities all read that one description, so they cannot
// disagree. The version comes from the runtime's --version, never from a
// session.

// VersionReader returns the output of a runtime's --version.
type VersionReader func(ctx context.Context, runtime Runtime) (string, error)

// SetVersionReader makes runtime_capabilities read runtime versions with
// read. The default reads none, so every version is unknown.
func (s *Service) SetVersionReader(read VersionReader) {
	s.versionsMu.Lock()
	defer s.versionsMu.Unlock()
	s.versionReader = read
	s.versions = nil
}

// versionCacheTime is how long a version read with --version is trusted.
const versionCacheTime = 3 * time.Minute

// versionReadTimeout bounds one run of --version.
const versionReadTimeout = 10 * time.Second

type cachedVersion struct {
	version string
	err     error
	at      time.Time
}

// describerOf finds the description of runtime, the registered backend's
// when it has one.
func (s *Service) describerOf(runtime Runtime) (worker.Describer, bool) {
	if backend, err := s.backendFor(runtime); err == nil {
		if describer, ok := backend.(worker.Describer); ok {
			return describer, true
		}
	}
	return nil, false
}

func runtimeDescriptionUnavailable(runtime Runtime) string {
	return runtime.Label() + " does not describe what it offers"
}

func (s *Service) checkMCPServerSelection(runtime Runtime, role worker.Role) error {
	backend, err := s.backendFor(runtime)
	if err != nil {
		return err
	}
	describer, ok := backend.(worker.Describer)
	if !ok {
		return errors.New(runtimeDescriptionUnavailable(runtime))
	}
	if reason := describer.Describe("", role, worker.Host{}).MCPServers.Refusal(); reason != "" {
		return errors.New(reason)
	}
	return nil
}

// checkStartApprovals preserves the approval defaults of the other runtimes.
// Copilot refuses the explicit option for either role.
func (s *Service) checkStartApprovals(runtime Runtime, role string, ask bool) error {
	if !ask || runtime != RuntimeCopilot {
		return nil
	}
	if describer, ok := s.describerOf(runtime); ok {
		if reason := describer.Describe("", worker.Role(role), worker.Host{}).Approvals.Refusal(); reason != "" {
			return errors.New(reason)
		}
	}
	return nil
}

// RuntimeCapabilitiesInput selects what runtime_capabilities describes; an
// empty field selects everything.
type RuntimeCapabilitiesInput struct {
	Runtime Runtime `json:"runtime,omitempty" jsonschema:"Describe only this runtime: codex, opencode, claude-code or copilot. By default all four"`
	Role    string  `json:"role,omitempty" jsonschema:"Describe only this role: read-only or writing. By default both"`
}

// RuntimeCapabilityReport answers runtime_capabilities.
type RuntimeCapabilityReport struct {
	Runtimes []RuntimeCapabilities `json:"runtimes"`
}

// RuntimeCapabilities is what one runtime offers.
type RuntimeCapabilities struct {
	Runtime Runtime `json:"runtime"`
	Name    string  `json:"name"`
	// Version is the output of the runtime's --version. VersionNote says why
	// it is empty.
	Version     string `json:"version,omitempty"`
	VersionNote string `json:"version_note,omitempty"`
	// SignedIn is whether a start would pass the sign-in check.
	SignedIn SignIn             `json:"signed_in"`
	Roles    []RoleCapabilities `json:"roles,omitempty"`
	// Note says why the runtime has no roles.
	Note string `json:"note,omitempty"`
}

// RoleCapabilities is what a runtime offers one role.
type RoleCapabilities struct {
	Role string `json:"role"`
	worker.Capabilities
}

// Sign-in states.
const (
	SignInYes     = "signed-in"
	SignInNo      = "not-signed-in"
	SignInUnknown = "unknown"
)

// SignIn is whether the user is signed in to a runtime.
type SignIn struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// RuntimeCapabilities describes what each runtime offers each role, from the
// backends' descriptions. It starts no runtime session: the version comes
// from --version, the sign-in from the start's own check.
func (s *Service) RuntimeCapabilities(ctx context.Context, input RuntimeCapabilitiesInput) (RuntimeCapabilityReport, error) {
	selected, err := s.selectRuntimes(input.Runtime)
	if err != nil {
		return RuntimeCapabilityReport{}, err
	}
	roles := []string{readOnly, writing}
	if input.Role != "" {
		if input.Role != readOnly && input.Role != writing {
			return RuntimeCapabilityReport{}, fmt.Errorf("unknown role %q: use read-only or writing", input.Role)
		}
		roles = []string{input.Role}
	}

	report := RuntimeCapabilityReport{Runtimes: make([]RuntimeCapabilities, len(selected))}
	var group sync.WaitGroup
	for index, runtime := range selected {
		group.Go(func() { report.Runtimes[index] = s.describeRuntime(ctx, Runtime(runtime), roles) })
	}
	group.Wait()

	return report, nil
}

// selectRuntimes keeps the registry order in reports and refusal messages.
func (s *Service) selectRuntimes(requested Runtime) ([]worker.Runtime, error) {
	if requested == "" {
		return s.backends.Runtimes(), nil
	}
	if _, err := s.backends.Lookup(worker.Runtime(requested)); err == nil {
		return []worker.Runtime{worker.Runtime(requested)}, nil
	}
	listed := s.backends.Runtimes()
	names := make([]string, len(listed))
	for index, runtime := range listed {
		names[index] = string(runtime)
	}
	choices := strings.Join(names, ", ")
	if len(names) > 1 {
		choices = strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
	}
	return nil, fmt.Errorf("unknown runtime %q: use %s", requested, choices)
}

func (s *Service) describeRuntime(ctx context.Context, runtime Runtime, roles []string) RuntimeCapabilities {
	entry := RuntimeCapabilities{Runtime: runtime, Name: runtime.Label()}
	var group sync.WaitGroup
	group.Go(func() { entry.Version, entry.VersionNote = s.runtimeVersion(ctx, runtime) })
	group.Go(func() { entry.SignedIn = s.signInOf(ctx, runtime) })
	group.Wait()

	describer, ok := s.describerOf(runtime)
	if !ok {
		entry.Note = runtimeDescriptionUnavailable(runtime)
		return entry
	}
	host := worker.Host{StateDirectories: s.stateDirectories()}
	for _, role := range roles {
		entry.Roles = append(entry.Roles, RoleCapabilities{Role: role, Capabilities: describer.Describe(entry.Version, worker.Role(role), host)})
	}

	return entry
}

// runtimeVersion returns the runtime's --version output, cached for a few
// minutes, or why there is none.
func (s *Service) runtimeVersion(ctx context.Context, runtime Runtime) (version, note string) {
	s.versionsMu.Lock()
	read := s.versionReader
	cached, found := s.versions[runtime]
	s.versionsMu.Unlock()
	if read == nil {
		return "", "the service reads no runtime versions"
	}
	if found && s.currentTime().Sub(cached.at) < versionCacheTime {
		return cached.result()
	}

	ctx, cancel := context.WithTimeout(ctx, versionReadTimeout)
	defer cancel()
	output, err := read(ctx, runtime)
	cached = cachedVersion{version: strings.TrimSpace(output), err: err, at: s.currentTime()}
	if ctx.Err() == nil {
		s.versionsMu.Lock()
		if s.versions == nil {
			s.versions = make(map[Runtime]cachedVersion)
		}
		s.versions[runtime] = cached
		s.versionsMu.Unlock()
	}

	return cached.result()
}

func (c cachedVersion) result() (version, note string) {
	if c.err != nil {
		return "", "could not read the version: " + c.err.Error()
	}
	return c.version, ""
}

// signInOf asks the start's own sign-in check. A runtime that cannot be
// checked is unknown, not signed out.
func (s *Service) signInOf(ctx context.Context, runtime Runtime) SignIn {
	s.mu.Lock()
	check := s.signInCheck
	s.mu.Unlock()
	if check == nil {
		return SignIn{State: SignInUnknown, Reason: "the service has no sign-in check"}
	}

	err := check(ctx, string(runtime), "")
	var unchecked interface{ SignInUnknown() bool }
	switch {
	case err == nil:
		_, note := s.signInProvider(runtime, "")
		return SignIn{State: SignInYes, Reason: note}
	case errors.As(err, &unchecked) && unchecked.SignInUnknown():
		return SignIn{State: SignInUnknown, Reason: err.Error()}
	default:
		return SignIn{State: SignInNo, Reason: err.Error()}
	}
}
