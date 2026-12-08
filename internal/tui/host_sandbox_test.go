package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestReviewAfterAHostSandboxDenialShowsTheCommandAndWhatWasDenied(t *testing.T) {
	m := reviewOf(t, core.Approval{ID: "approval_1", State: "pending", Sequence: 1,
		Operation: runtime.Operation{Kind: runtime.HostSandboxDenialKind, Command: "./probe.sh", Cwd: "/r",
			Purpose: "It ran once in the host sandbox and failed", Rights: "Run it once more in Claude Code's own sandbox",
			Denials: []string{"cat: file-read-data /Users/u/secret.txt", "nc: network-outbound *:443"},
			Grant:   "./probe.sh *", GrantRights: runtime.HostSandboxGrantRights}})

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"host sandbox denial", `Command "./probe.sh"`, `Directory "/r"`,
		"file-read-data /Users/u/secret.txt", "network-outbound *:443", "Allow once", "w Allow for this worker", "Deny"} {
		if !strings.Contains(text, want) {
			t.Fatalf("review is missing %q:\n%s", want, text)
		}
	}
}
