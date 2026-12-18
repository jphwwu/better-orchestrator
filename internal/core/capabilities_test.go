package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// capabilityService is a service whose version reader and sign-in check are
// fakes: nothing in it starts a program.
func capabilityService(t *testing.T, versions map[Runtime]string) *Service {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	service.SetVersionReader(func(_ context.Context, runtime Runtime) (string, error) {
		version, ok := versions[runtime]
		if !ok {
			return "", errors.New("not installed")
		}
		return version, nil
	})
	service.SetSignInCheck(func(context.Context, string, string) error { return nil })
	return service
}

func capabilitiesOf(t *testing.T, service *Service, runtime Runtime, role string) worker.Capabilities {
	t.Helper()
	report, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: runtime, Role: role})
	if err != nil || len(report.Runtimes) != 1 || len(report.Runtimes[0].Roles) != 1 {
		t.Fatalf("RuntimeCapabilities(%s, %s) = %+v, %v", runtime, role, report, err)
	}
	return report.Runtimes[0].Roles[0].Capabilities
}

func TestChooseMCPServersRefusesUnsupportedRuntimes(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)
	for _, runtime := range []Runtime{RuntimeOpenCode, RuntimeClaudeCode} {
		t.Run(string(runtime), func(t *testing.T) {
			reason := capabilitiesOf(t, service, runtime, readOnly).MCPServers.Refusal()
			if reason == "" {
				t.Fatal("capabilities accepted MCP server selection")
			}
			for _, selection := range [][]string{{"alpha"}, {}} {
				input := StartInput{Runtime: runtime, Repository: "/fixture", Task: "Read.", MCPServers: selection}
				if _, err := service.Start(input); err == nil || err.Error() != reason {
					t.Errorf("start with %#v = %v, want %q", selection, err, reason)
				}
				if _, err := service.PreviewWorkerStart(input.Options()); err == nil || err.Error() != reason {
					t.Errorf("preview with %#v = %v, want %q", selection, err, reason)
				}
			}
		})
	}
}

// For every runtime and role, what the start validators refuse, what the
// unavailability flags of list_workers say and what runtime_capabilities
// reports are one answer: all of them read the backend's description.
func TestStartValidatorsAndWorkerFlagsAgreeWithRuntimeCapabilities(t *testing.T) {
	// The dependency caches it creates in HOME change what other tests
	// see, so it gets a HOME of its own and runs apart from them.
	t.Setenv("HOME", t.TempDir())
	versions := map[Runtime]string{
		RuntimeCodex: "codex-cli 0.9.0", RuntimeOpenCode: "2.5.1", RuntimeClaudeCode: "2.1.340 (Claude Code)", RuntimeCopilot: "1.0.125",
	}
	for _, withCaches := range []bool{false, true} {
		service := capabilityService(t, versions)
		if !slices.Contains(service.backends.Runtimes(), worker.Runtime(RuntimeCopilot)) {
			t.Fatal("the table does not cover the Copilot runtime")
		}
		if withCaches {
			sandboxtest.NewDependencyCaches(t, os.Getenv("HOME"))
		}
		for _, registered := range service.backends.Runtimes() {
			runtime := Runtime(registered)
			for _, role := range []string{readOnly, writing} {
				t.Run(fmt.Sprintf("%s %s caches %v", runtime, role, withCaches), func(t *testing.T) {
					capabilities := capabilitiesOf(t, service, runtime, role)
					isWriter := role == writing

					// Start options only some runtimes and roles take.
					for name, option := range map[string]struct {
						refused error
						support worker.Capability
					}{
						"simulator_tests": {service.checkWriterOnlyOptions(isWriter, runtime, "", nil, true), capabilities.SimulatorTests},
						"env_file":        {service.checkWriterOnlyOptions(isWriter, runtime, "/tmp/env", nil, false), capabilities.TestDatabase},
						"allow_localhost": {service.checkWriterOnlyOptions(isWriter, runtime, "", []int{5432}, false), capabilities.TestDatabase},
						"mcp_servers":     {service.checkMCPServerSelection(runtime, worker.Role(role)), capabilities.MCPServers},
					} {
						if (option.refused == nil) != (option.support.Support == worker.Supported) {
							t.Errorf("%s: refusal %v, capability %+v", name, option.refused, option.support)
						}
						if option.refused != nil && option.refused.Error() != option.support.Reason {
							t.Errorf("%s: refusal %q is not the reason %q", name, option.refused, option.support.Reason)
						}
					}

					backend, err := service.backendFor(runtime)
					if err != nil {
						t.Fatal(err)
					}
					descriptor := worker.Descriptor{Runtime: worker.Runtime(runtime), Role: worker.Role(role), StateDirectories: service.stateDirectories()}

					// The flag of list_workers: Send now, before a session is open.
					sendNow := backend.(worker.SendNowSupport).SendNowUnavailable(nil, descriptor)
					if sendNow != capabilities.SendNow.Refusal() || (sendNow == "") == (capabilities.SendNow.Support == worker.Unsupported) {
						t.Errorf("send_now_unavailable %q, capability %+v", sendNow, capabilities.SendNow)
					}

					// The flag of list_workers: interrupt and send, and the cancel it needs.
					run := &workerRun{worker: Worker{Runtime: runtime, Role: role}}
					interrupt := service.stopEndsSession(run)
					if interrupt != capabilities.InterruptAndSend.Refusal() || interrupt != capabilities.CancelKeepsSession.Refusal() {
						t.Errorf("interrupt_unavailable %q, capabilities %+v and %+v", interrupt, capabilities.InterruptAndSend, capabilities.CancelKeepsSession)
					}
				})
			}
		}
	}
}

// Send now of a Claude Code reader follows the machine's dependency caches;
// that is the only difference between its roles here.
func TestClaudeCodeReaderSendNowFollowsTheDependencyCaches(t *testing.T) {
	// The dependency caches it creates in HOME change what other tests
	// see, so it gets a HOME of its own and runs apart from them.
	t.Setenv("HOME", t.TempDir())
	service := capabilityService(t, map[Runtime]string{RuntimeClaudeCode: "2.1.340"})
	if got := capabilitiesOf(t, service, RuntimeClaudeCode, readOnly).SendNow; got.Support != worker.Unsupported || got.Reason == "" {
		t.Errorf("without caches Send now = %+v", got)
	}

	sandboxtest.NewDependencyCaches(t, os.Getenv("HOME"))
	if got := capabilitiesOf(t, service, RuntimeClaudeCode, readOnly).SendNow; got.Support != worker.Supported {
		t.Errorf("with caches Send now = %+v", got)
	}
}

// A Copilot CLI worker keeps its session across a cancel, so it offers Send
// now and interrupt & send in both roles.
func TestCopilotWorkersOfferSendNowAndInterruptAndKeepTheirSession(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, map[Runtime]string{RuntimeCopilot: "1.0.125"})
	for _, role := range []string{readOnly, writing} {
		capabilities := capabilitiesOf(t, service, RuntimeCopilot, role)
		if reason := capabilities.SendNow.Reason; !strings.Contains(reason, "user_abort") || !strings.Contains(reason, "Queue the message") {
			t.Errorf("%s send_now reason = %q", role, reason)
		}
		for name, capability := range map[string]worker.Capability{
			"send now": capabilities.SendNow, "interrupt and send": capabilities.InterruptAndSend, "cancel keeps session": capabilities.CancelKeepsSession,
		} {
			if capability.Support != worker.Supported || capability.Reason == "" {
				t.Errorf("%s %s = %+v, want it supported with a reason", role, name, capability)
			}
		}
	}
}

// A capability that depends on the version shows the value of the installed
// version; one that only a session knows is unknown, with the reason.
func TestVersionDependentCapabilitiesShowTheInstalledVersion(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		version string
		want    worker.Support
		reason  string
	}{
		{"2.5.1", worker.Supported, ""},
		{"opencode v2.4.3", worker.Unsupported, "does not offer ACP steering"},
		{"", worker.Unknown, worker.KnownAfterFirstRequest},
		{"something odd", worker.Unknown, worker.KnownAfterFirstRequest},
	} {
		service := capabilityService(t, map[Runtime]string{RuntimeOpenCode: tt.version})
		report, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: RuntimeOpenCode})
		if err != nil {
			t.Fatal(err)
		}
		entry := report.Runtimes[0]
		sendNow := entry.Roles[0].SendNow
		if sendNow.Support != tt.want || !strings.Contains(sendNow.Reason, tt.reason) || entry.Version != tt.version {
			t.Errorf("version %q: Send now %+v, version %q", tt.version, sendNow, entry.Version)
		}
	}
}

// A runtime without a version (not installed) is still described, with the
// reason, and starts nothing.
func TestRuntimeWithoutAVersionIsDescribedWithTheReason(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)

	report, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: RuntimeOpenCode})
	entry := report.Runtimes[0]
	if err != nil || entry.Version != "" || !strings.Contains(entry.VersionNote, "not installed") || len(entry.Roles) != 2 {
		t.Fatalf("entry = %+v, %v", entry, err)
	}
	if entry.Roles[0].SendNow.Support != worker.Unknown {
		t.Errorf("Send now = %+v", entry.Roles[0].SendNow)
	}
}

// Getting the capabilities starts no session: a backend that fails the test
// when it opens one or runs a request sees none, and the version is read once
// within the cache time.
func TestRuntimeCapabilitiesStartNoRuntimeSession(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)
	var reads atomic.Int32
	service.SetVersionReader(func(context.Context, Runtime) (string, error) { reads.Add(1); return "2.5.1", nil })
	for _, registered := range service.backends.Runtimes() {
		runtime := Runtime(registered)
		service.backends.Register(worker.Runtime(runtime), &sessionForbiddenBackend{t: t, Backend: realDescriber(t, service, runtime)})
	}

	for range 2 {
		report, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{})
		if err != nil || len(report.Runtimes) != 4 {
			t.Fatalf("report = %+v, %v", report, err)
		}
	}
	if got := reads.Load(); got != 4 {
		t.Errorf("--version was read %d times for four runtimes and two calls, want 4", got)
	}
}

type sessionForbiddenBackend struct {
	t *testing.T
	worker.Backend
}

func (b *sessionForbiddenBackend) Describe(version string, role worker.Role, host worker.Host) worker.Capabilities {
	return b.Backend.(worker.Describer).Describe(version, role, host)
}

func (b *sessionForbiddenBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	b.t.Error("a backend opened a session")
	return nil, worker.OpenInfo{}, errors.New("no session")
}

func (b *sessionForbiddenBackend) Run(worker.Session, worker.Request) (worker.Session, string, error) {
	b.t.Error("a backend ran a request")
	return nil, "", errors.New("no request")
}

func realDescriber(t *testing.T, service *Service, runtime Runtime) worker.Backend {
	t.Helper()
	backend, err := service.backendFor(runtime)
	if err != nil {
		t.Fatal(err)
	}
	return backend
}

// A runtime that is not signed in is reported so, with the reason; a check
// that could not run says unknown, not signed out.
func TestRuntimeCapabilitiesReportTheSignInState(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, map[Runtime]string{RuntimeCodex: "1", RuntimeOpenCode: "2.5.1", RuntimeClaudeCode: "2.1.340"})
	service.SetSignInCheck(func(_ context.Context, runtime, _ string) error {
		switch runtime {
		case "codex":
			return errors.New("Codex is not signed in; sign in with: codex login")
		case "claude-code":
			return &unchecked{}
		}
		return nil
	})

	report, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[Runtime]SignIn{}
	for _, entry := range report.Runtimes {
		got[entry.Runtime] = entry.SignedIn
	}
	if got[RuntimeCodex].State != SignInNo || !strings.Contains(got[RuntimeCodex].Reason, "codex login") ||
		got[RuntimeClaudeCode].State != SignInUnknown || got[RuntimeOpenCode].State != SignInYes {
		t.Errorf("sign-in = %+v", got)
	}
}

type unchecked struct{}

func (*unchecked) Error() string       { return "could not check the Claude Code sign-in" }
func (*unchecked) SignInUnknown() bool { return true }

func TestRuntimeCapabilitiesRefuseAnUnknownRuntimeOrRole(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)
	if _, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: "gemini"}); err == nil {
		t.Error("an unknown runtime was accepted")
	}
	if _, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Role: "admin"}); err == nil {
		t.Error("an unknown role was accepted")
	}
}
