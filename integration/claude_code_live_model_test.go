package integration

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestClaudeCodeReportsEffectiveModelBeforeItsFirstReply(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}

	profile := t.TempDir()
	fixture := filepath.Join(profile, "claude")
	script := `#!/bin/sh
case "$1" in
--version) printf '%s\n' '2.1.332 (Claude Code)' ;;
--restricted) printf '%s\n' '{"loggedIn":true,"apiProvider":"firstParty"}' ;;
--print)
    for session_id; do :; done
    printf '{"type":"system","subtype":"init","session_id":"%s","permissionMode":"plan","tools":["Glob","Grep","Read"],"model":"claude-fixture"}\n' "$session_id"
    exec /bin/sleep 30
    ;;
esac
`
	if err := os.WriteFile(fixture, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", fixture)
	t.Setenv("CLAUDE_CONFIG_DIR", profile)

	h := newSessionFixture(t)
	session := connectMCP(h)
	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review the checkout.")
	pollUntil(t, func() bool {
		status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
		if status.Status == "queued" {
			return false
		}
		if status.Status != "working" || status.Reply != "" {
			t.Fatalf("expected an active request before the reply: %+v", status)
		}

		return status.EffectiveModel == "claude-fixture"
	})

	status := mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	if status.Status != "working" || status.Reply != "" || status.Provider != "anthropic" || status.EffectiveModel != "claude-fixture" || status.Worktree != nil || status.WorktreeRemoved {
		t.Fatalf("live Claude Code status = %+v", status)
	}
	if status.Usage != nil {
		t.Fatalf("live Claude Code usage = %+v, want no usage report", status.Usage)
	}

	mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": receipt.WorkerID})
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "canceled" {
		t.Fatalf("test request could not be stopped: %+v", result)
	}
}
