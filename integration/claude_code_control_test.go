package integration

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// The fake CLI asks for a background command, which still asks the user
// (a foreground one would run in the host sandbox without asking).
func TestClaudeCodeWritingControlProtocol(t *testing.T) {
	for _, test := range []struct {
		name      string
		decisions []string
		executed  string
	}{
		{name: "AllowOnce", decisions: []string{"allow"}, executed: "x"},
		{name: "DenyOnce", decisions: []string{"deny"}},
		{name: "IdenticalAttempts", decisions: []string{"allow", "deny"}, executed: "x"},
		{name: "CancelPendingApproval", decisions: []string{"cancel"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			configureClaudeControlFixture(t, len(test.decisions), "acceptEdits")
			h := newSessionFixture(t)
			// Only the owning conversation may cancel the worker.
			h = inClaudeConversation(h, deliveryOwnerSession)
			base := commitInitialFile(h)
			receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals",
				"--repo", h.repo, "--task", "Run the fixture command.")
			if receipt.Runtime != "claude-code" {
				t.Fatalf("worker receipt = %+v", receipt)
			}

			status := func() core.RequestStatus {
				return cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
			}
			ids := make(map[string]bool)
			var checkout string
			for index, decision := range test.decisions {
				current := waitForApprovalStatus(h, status, index)
				approval := current.Approvals[index]
				if current.Runtime != core.RuntimeClaudeCode || current.EffectiveModel != "claude-fixture" ||
					current.Provider != "anthropic" || current.Worktree == nil || current.Worktree.BaseCommit != base {
					t.Fatalf("Claude Code writing status = %+v", current)
				}
				checkout = current.Worktree.Path
				if ids[approval.ID] || approval.Command != "printf x >> attempts.txt" || approval.Cwd != checkout ||
					approval.Purpose != "Record one attempt" || approval.Rights == "" {
					t.Fatalf("invalid approval %d: %+v", index, approval)
				}
				ids[approval.ID] = true

				if decision == "cancel" {
					cliJSON[core.CancelResult](h, "cancel", receipt.WorkerID)
					continue
				}
				if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, decision); code != http.StatusOK {
					t.Fatalf("decision %s returned HTTP %d", decision, code)
				}
			}

			finished := cliJSON[core.Request](h, "wait", receipt.RequestID, "--tool-groups")
			if test.decisions[0] == "cancel" {
				if finished.Status != "canceled" || len(finished.Approvals) != 1 || finished.Approvals[0].State != "canceled" {
					t.Fatalf("canceled request = %+v", finished)
				}
				if got := readFile(t, filepath.Join(checkout, "cancel-denial")); got != "received" {
					t.Fatalf("the fake CLI did not receive the cancellation denial: %q", got)
				}

				follow := cliJSON[testReceipt](h, "submit", "--worker", receipt.WorkerID, "--task", "Continue in the same checkout.")
				if result := cliJSON[core.Request](h, "wait", follow.RequestID); result.Status != "completed" || result.Reply != "Resumed the same session." {
					t.Fatalf("follow-up after cancel = %+v", result)
				}
			} else {
				if finished.Status != "completed" || finished.Reply != "Finished the fixture." ||
					len(finished.Approvals) != len(test.decisions) || len(finished.ToolGroups) != len(test.decisions) {
					t.Fatalf("writing request = %+v", finished)
				}
				states := map[string]string{"allow": "allowed", "deny": "denied"}
				results := map[string]string{"allow": "completed", "deny": "failed"}
				for index, decision := range test.decisions {
					if approved := finished.Approvals[index]; approved.State != states[decision] || approved.Result != results[decision] {
						t.Fatalf("approval decision = %+v", approved)
					}
				}
			}

			path := filepath.Join(checkout, "attempts.txt")
			if test.executed == "" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("denied command wrote to the worktree or stat failed: %v", err)
				}
			} else if got := readFile(t, path); got != test.executed {
				t.Fatalf("command execution history = %q, want %q", got, test.executed)
			}
		})
	}
}

func TestClaudeCodeWritingRejectsUnverifiedPermissionsBeforeSendingTask(t *testing.T) {
	configureClaudeControlFixture(t, 0, "plan")
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing",
		"--repo", h.repo, "--task", "This task must stay with the orchestrator.")
	result := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if result.Status != "failed" || !strings.Contains(result.Error, "require permission mode acceptEdits") {
		t.Fatalf("writing restrictions mismatch = %+v", result)
	}
	status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
	if status.Worktree != nil {
		if _, err := os.Stat(filepath.Join(status.Worktree.Path, "unexpected-task")); !os.IsNotExist(err) {
			t.Fatalf("the CLI received a task despite invalid restrictions: %v", err)
		}
	}
}

func waitForApprovalStatus(h *harness, status func() core.RequestStatus, index int) core.RequestStatus {
	h.t.Helper()
	for {
		current := status()
		if current.Status == "completed" || current.Status == "failed" {
			h.t.Fatalf("request ended before approval %d: %+v", index, current)
		}
		if len(current.Approvals) == index+1 && current.Approvals[index].State == "pending" {
			return current
		}
		select {
		case <-h.context.Done():
			h.t.Fatalf("no pending approval %d before the harness deadline: %+v", index, current)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func configureClaudeControlFixture(t *testing.T, attempts int, mode string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}

	profile := t.TempDir()
	binary := filepath.Join(profile, "claude")
	script := "#!/bin/sh\nset -eu\nattempts=" + fmt.Sprint(attempts) + "\npermission_mode=" + mode + "\n" + claudeControlFixture
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", binary)
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
}

const claudeControlFixture = `case "$1" in
--version) printf '%s\n' '2.1.332 (Claude Code)'; exit ;;
--restricted) printf '%s\n' '{"loggedIn":true,"apiProvider":"firstParty"}'; exit ;;
--print) ;;
*) exit 1 ;;
esac

last=
for argument; do
    session_flag=$last
    last=$argument
done
session_id=$last

init_event() {
    printf '{"type":"system","subtype":"init","session_id":"%s","permissionMode":"%s","tools":["Write","Read","Glob","Grep","Edit","Bash"],"mcp_servers":[],"model":"claude-fixture"}\n' "$session_id" "$permission_mode"
}

result_event() {
    printf '{"type":"result","subtype":"success","session_id":"%s","num_turns":%s,"result":"%s"}\n' "$session_id" "$1" "$2"
}

IFS= read -r initialize
case "$initialize" in *'"subtype":"initialize"'*'"type":"control_request"'*) ;; *) exit 2 ;; esac
printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"initialize","response":{}}}'
IFS= read -r bootstrap
case "$bootstrap" in *'"content":[]'*'"shouldQuery":false'*'"type":"user"'*) ;; *) exit 3 ;; esac
init_event
result_event 0 ""

IFS= read -r task
if [ "$permission_mode" != "acceptEdits" ]; then
    printf received > unexpected-task
    exit 4
fi
init_event
if [ "$session_flag" = "--resume" ]; then
    test "$session_id" = "$(cat native-session)"
    case "$task" in *"Continue in the same checkout."*) ;; *) exit 5 ;; esac
    result_event 1 "Resumed the same session."
else
    test "$session_flag" = "--session-id"
    printf '%s' "$session_id" > native-session
    input='{"command":"printf x >> attempts.txt","description":"Record one attempt","timeout":1234,"run_in_background":true}'
    index=1
    while [ "$index" -le "$attempts" ]; do
        printf '{"type":"assistant","session_id":"%s","message":{"content":[{"type":"tool_use","id":"tool-%s","name":"Bash","input":%s}]}}\n' "$session_id" "$index" "$input"
        printf '{"type":"control_request","request_id":"request-%s","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"tool-%s","input":%s,"permission_suggestions":[{"type":"addRules"}]}}\n' "$index" "$index" "$input"
        IFS= read -r answer
        case "$answer" in *'"updatedPermissions"'*|*'"permission_suggestions"'*) exit 6 ;; esac
        case "$answer" in *'"request_id":"request-'"$index"'"'*) ;; *) exit 7 ;; esac
        case "$answer" in
            *'"behavior":"allow","updatedInput":'"$input"*) printf x >> attempts.txt; error=false ;;
            *'"behavior":"deny","message":"User denied"'*) error=true ;;
            *'"behavior":"deny","message":"Request canceled"'*) printf received > cancel-denial; exec /bin/sleep 30 ;;
            *) exit 8 ;;
        esac
        printf '{"type":"user","session_id":"%s","message":{"content":[{"type":"tool_result","tool_use_id":"tool-%s","is_error":%s,"content":"Fixture tool result"}]}}\n' "$session_id" "$index" "$error"
        index=$((index + 1))
    done
    result_event 1 "Finished the fixture."
fi
if IFS= read -r unexpected; then exit 9; fi
exit 0
`
