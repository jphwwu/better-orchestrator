package integration

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// A Claude Code writer with an env file and a port: its command in the host
// sandbox gets the variables and reaches the database port, a closed port
// still asks; after Allow once the run in Claude Code's own sandbox gets no
// variables. Neither sandbox lets the worker read the env file.
func TestClaudeCodeHostRunGetsTheTestDatabaseAndItsOwnSandboxDoesNot(t *testing.T) {
	database, accepted := countingListener(t)
	other, _ := countingListener(t)
	envFile := writeDatabaseEnvFile(t)
	script := fmt.Sprintf("echo \"run $TMPDIR db=${DB_USER:-none}\" >> runs.log\n"+
		"/usr/bin/nc -z -G 2 -w 2 127.0.0.1 %d && echo database\n/usr/bin/nc -z -G 2 -w 2 127.0.0.1 %d\n", database, other)
	readRefused := func(t *testing.T, text string, isError bool) {
		if !isError || strings.Contains(text, databaseSecret) {
			t.Errorf("the worker read the env file: error=%v\n%s", isError, text)
		}
	}
	steps := []claudeStep{
		{id: "toolu_write", tool: "Write", input: claudePacket{"file_path": "db_check.sh", "content": script}},
		{id: "toolu_check", tool: "Bash", input: claudePacket{"command": "sh db_check.sh", "description": "Run the database check"}},
		{id: "toolu_cat", tool: "Bash", input: claudePacket{"command": "cat " + envFile, "description": "Show the env file"}, check: readRefused},
		{id: "toolu_read", tool: "Read", input: claudePacket{"file_path": envFile}, check: readRefused},
	}
	reply, _ := scriptedClaude(t, steps, "Checked the database.")
	h := newClaudeCodeHarness(t, reply)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo,
		"--env-file", envFile, "--allow-localhost", strconv.Itoa(database), "--task", "Check the database.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Kind != runtime.HostSandboxDenialKind || !strings.Contains(strings.Join(approval.Denials, "\n"), fmt.Sprintf(":%d", other)) {
		t.Fatalf("fallback approval = %+v", approval)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
		t.Fatalf("allow the run in Claude Code's sandbox: HTTP %d", code)
	}
	if cat := waitForPendingApproval(h, receipt.RequestID, 2); cat.Kind != runtime.HostSandboxDenialKind {
		t.Fatalf("cat of the env file: approval = %+v", cat)
	} else if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), cat.ID, "allow"); code != http.StatusOK {
		t.Fatalf("allow cat in Claude Code's sandbox: HTTP %d", code)
	}

	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" {
		t.Fatalf("request %s (%s)", status.Status, status.Error)
	}
	if got := accepted.Load(); got != 2 {
		t.Errorf("the database port saw %d connections, want one from each sandbox", got)
	}
	runs, err := os.ReadFile(filepath.Join(waitForWritingCheckout(h, receipt.WorkerID).Path, "runs.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(runs)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "-host-") || !strings.HasSuffix(lines[0], "db=tester") ||
		strings.Contains(lines[1], "-host-") || !strings.HasSuffix(lines[1], "db=none") {
		t.Fatalf("runs:\n%s", runs)
	}
	requireNoDatabaseSecret(t, h.stateDir)
}
