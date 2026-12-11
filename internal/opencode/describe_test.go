package opencode

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Send now depends on the OpenCode version: 2.5 offers ACP steering, 2.4
// does not, and the output of --version comes with or without its name. The
// description of a version says what the handshake of that version's open
// session says.
func TestDescribeSendNowFollowsTheInstalledVersion(t *testing.T) {
	for _, tt := range []struct {
		version  string
		want     worker.Support
		canSteer bool
	}{
		{"2.5.1", worker.Supported, true},
		{"opencode v2.5.0\n", worker.Supported, true},
		{"2.4.3", worker.Unsupported, false},
		{"opencode v2.4.1", worker.Unsupported, false},
		{"2.6.0", worker.Supported, true},
	} {
		got := Backend{}.Describe(tt.version, worker.Writing, worker.Host{}).SendNow
		if got.Support != tt.want {
			t.Errorf("version %q: Send now %+v, want %s", tt.version, got, tt.want)
		}

		session := &Session{canSteer: tt.canSteer}
		if flag := (Backend{}).SendNowUnavailable(session, worker.Descriptor{}); flag != got.Refusal() {
			t.Errorf("version %q: the open session says %q, the description %q", tt.version, flag, got.Refusal())
		}
	}
}

func TestDescribeLeavesAnUnreadableVersionToTheOpenSession(t *testing.T) {
	for _, version := range []string{"", "opencode", "dev", "2", "x.y.z"} {
		got := Backend{}.Describe(version, worker.ReadOnly, worker.Host{}).SendNow
		if got.Support != worker.Unknown || got.Reason != worker.KnownAfterFirstRequest {
			t.Errorf("version %q: Send now %+v", version, got)
		}
	}
}

// Everything a coordinating agent asks before a start has an answer with a
// reason where the answer is no.
func TestDescribeGivesEveryCapabilityAnAnswer(t *testing.T) {
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		capabilities := Backend{}.Describe("2.5.1", role, worker.Host{})
		for name, capability := range map[string]worker.Capability{
			"send now": capabilities.SendNow, "interrupt": capabilities.InterruptAndSend, "cancel": capabilities.CancelKeepsSession,
			"questions": capabilities.Questions, "approvals": capabilities.Approvals, "simulator": capabilities.SimulatorTests,
			"test database": capabilities.TestDatabase, "network": capabilities.Network,
			"mcp servers": capabilities.MCPServers, "skills": capabilities.Skills,
		} {
			if capability.Support == "" || capability.Support != worker.Supported && !strings.Contains(capability.Reason, " ") {
				t.Errorf("%s %s = %+v", role, name, capability)
			}
		}
	}
}
