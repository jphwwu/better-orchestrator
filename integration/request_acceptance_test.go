package integration

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRequestAcceptanceAcrossCLISharedMCPAndF10(t *testing.T) {
	for _, tc := range []struct {
		name, check   string
		dirty, review bool
		want          []string
	}{
		{"missing", "", false, false, []string{"no check configured"}},
		{"failed", "exit 1", false, false, []string{"check failed"}},
		{"review missing", "true", false, true, []string{"review missing"}},
		{"untracked", "true", true, false, []string{"uncommitted changes", "check revision stale"}},
		{"overlap", "exit 1", true, true, []string{"uncommitted changes", "check failed", "review missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			steps := []checkStep{{"Inspect this project", "", "PASS. Tests passed and review clean."}}
			h := newHarness(t, checkProvider(t, steps, &calls))
			commitInitialFile(h)
			h = inCodexThread(h, deliveryOwnerSession)
			args := []string{"start", "--repo", h.repo, "--role", "writing", "--task", "Inspect this project"}
			if tc.check != "" {
				args = append(args, "--check", tc.check)
			}
			if tc.review {
				args = append(args, "--reviewer-runtime", "codex")
			}
			writer := cliJSON[testReceipt](h, args...)
			got := cliJSON[core.Request](h, "wait", writer.RequestID)
			if got.Status != "completed" || !strings.Contains(got.Reply, "PASS") {
				t.Fatalf("writer: %+v", got)
			}
			if tc.dirty {
				tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
				if err := os.WriteFile(filepath.Join(tree.Path, "unexpected"), []byte("new"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cli := cliJSON[core.RequestChanges](h, "changes", writer.RequestID)
			mcp := mcpJSON[core.RequestChanges](h, connectMCP(h), "request_changes", map[string]any{"request_id": writer.RequestID})
			if !reflect.DeepEqual(cli, mcp) || cli.RequestStatus != "completed" || cli.Acceptance.Ready || cli.Acceptance.NextAction == "" || cli.Test != nil {
				t.Fatalf("CLI and MCP: %+v / %+v", cli, mcp)
			}
			terminal := openTerminalAt(h, 48, 210)
			ctx, cancel := context.WithTimeout(h.context, eventDeadline)
			defer cancel()
			terminal.expect(ctx, t, "F10 changes")
			terminal.typeKeys(t, "\x1b[21~")
			terminal.expect(ctx, t, "Acceptance · blocked")
			terminal.expect(ctx, t, cli.Acceptance.NextAction)
			for _, text := range tc.want {
				if !strings.Contains(strings.Join(cli.Acceptance.Blockers, " "), text) {
					t.Fatalf("missing %q: %+v", text, cli.Acceptance)
				}
				terminal.expect(ctx, t, text)
			}
			if tc.dirty {
				terminal.expect(ctx, t, "unexpected")
			}
			if strings.Contains(terminal.contents(), "Acceptance · ready") || calls.Load() != 1 {
				t.Fatal("misleading reply promoted or inspection started another turn")
			}
		})
	}
}
