package integration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const rateFixtureTask = "Commit the rate program and its smoke test."
const trackedRateFixtureTask = "Commit the rate program with a tracked rate."

func commitRateFixture(dec *json.Decoder, enc *json.Encoder, turn string, tracked bool) error {
	if err := os.Mkdir("build", 0700); err != nil {
		return err
	}
	rateFile := "build/rate.txt"
	files := ".gitignore rate smoke"
	if tracked {
		rateFile = "rate.txt"
		files += " rate.txt"
	}
	for path, content := range map[string]string{
		".gitignore": "build/\n",
		rateFile:     "700\n",
		"rate":       "cat " + rateFile + "\n",
		"smoke":      "if test -d build; then echo run >> build/runs; fi\ntest \"$(sh rate 1)\" = 700\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			return err
		}
	}
	return commitFixtureFiles(dec, enc, turn, files, "Add-rate")
}

func TestWriterCheckScopeAcrossCLISharedMCPAndF10(t *testing.T) {
	for _, tc := range []struct {
		name, command, cases, fresh string
		ready, tracked              bool
	}{
		{"local only", "", "not configured", "No fresh checkout evidence.", true, false},
		{"ignored input", "sh rate", "failed", "Fresh checkout: required cases only (failed).", false, false},
		{"unrelated case", "printf 700", "verified", "Fresh checkout: required cases only (verified).", true, false},
		{"self contained", "sh rate", "verified", "Fresh checkout: required cases only (verified).", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
			gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
			gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
			base := commitInitialFile(h)
			task := rateFixtureTask
			if tc.tracked {
				task = trackedRateFixtureTask
			}
			args := []string{"start", "--repo", h.repo, "--role", "writing", "--task", task, "--check", "sh smoke"}
			if tc.command != "" {
				args = append(args, "--required-case", `{"version":"v1","command":"`+tc.command+`","input":"1","expected":"700"}`)
			}
			writer := cliJSON[testReceipt](h, args...)
			waitForDeliveryWorkerReady(h, writer.WorkerID)
			cli := cliJSON[core.RequestChanges](h, "changes", writer.RequestID)
			mcp := mcpJSON[core.RequestChanges](h, connectMCP(h), "request_changes", map[string]any{"request_id": writer.RequestID})
			if !reflect.DeepEqual(cli, mcp) || cli.Acceptance.Ready != tc.ready || cli.Acceptance.RequiredCases != tc.cases ||
				cli.Transfer.Match != "verified" || cli.Acceptance.CheckMatch != "verified" || cli.Check == nil ||
				len(cli.Check.Commands) == 0 || cli.Check.Commands[0].Command != "sh smoke" || cli.Check.Commands[0].Failed() {
				t.Fatalf("CLI and MCP: %+v / %+v", cli, mcp)
			}
			head := cli.Worktree.Revision.Head
			if head == base || head != cli.Check.Revision.Head || head != gitInCheckout(h, cli.Worktree.Path, "rev-parse", "HEAD") {
				t.Fatal("expected a checked writer commit")
			}
			fresh := filepath.Join(t.TempDir(), "fresh")
			gitInCheckout(h, h.repo, "clone", "--quiet", "--no-checkout", h.repo, fresh)
			gitInCheckout(h, fresh, "checkout", "--detach", head)
			smoke := exec.CommandContext(h.context, "sh", "smoke")
			smoke.Dir = fresh
			if output, err := smoke.CombinedOutput(); (err == nil) != tc.tracked || !tc.tracked && !strings.Contains(string(output), "build/rate.txt") {
				t.Fatalf("fresh checkout smoke: %s (%v)", output, err)
			}
			if tc.command != "" {
				if len(cli.Check.Commands) != 2 || cli.Check.Commands[1].Case == nil ||
					cli.Check.Commands[1].Case.Command != tc.command || cli.Check.Commands[1].Failed() == tc.ready {
					t.Fatalf("required case: %+v", cli.Check)
				}
				if !tc.ready && !strings.Contains(cli.Check.Commands[1].Output, "build/rate.txt") {
					t.Fatalf("missing dependency diagnosis: %+v", cli.Check)
				}
			}
			terminal := openTerminalAt(h, 48, 210)
			terminal.expect(h.context, t, "F10 changes")
			terminal.typeKeys(t, "\x1b[21~")
			terminal.expect(h.context, t, "Transfer · verified")
			terminal.expect(h.context, t, "✓ sh smoke · exit 0")
			if tc.command != "" {
				terminal.expect(h.context, t, "Fresh checkout · required cases")
			}
			for _, text := range []string{"Local checks may use ignored files.", "Git transfer checks content only.", tc.fresh} {
				if !strings.Contains(cli.Acceptance.ExecutionScope, text) {
					t.Errorf("missing %q in acceptance %+v", text, cli.Acceptance)
				}
				terminal.expect(h.context, t, text)
			}
			terminal.detach(h.context, t)
			if got := readFile(t, filepath.Join(cli.Worktree.Path, "build", "runs")); got != "run\n" {
				t.Fatalf("local checks ran more than once: %q", got)
			}
		})
	}
}
