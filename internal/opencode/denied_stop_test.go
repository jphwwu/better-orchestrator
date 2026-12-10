package opencode

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

const stoppedByOpenCode = `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"cancelled"}}`

// permissionLine is a permission request OpenCode sends for a tool call.
func permissionLine(id int, kind, name, title, status string, input map[string]any) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/request_permission","params":{"sessionId":"session-1","toolCall":%s,`+
		`"options":[{"kind":"allow_once","optionId":"once"},{"kind":"reject_once","optionId":"reject"}]}}`,
		id, toolCallJSON(kind, status, input, name, title))
}

// displayLine reports a call as running, as OpenCode does before it asks.
func displayLine(kind, name, title string, input map[string]any) string {
	update := toolCallJSON(kind, "in_progress", input, name, title)
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":%s}}`,
		strings.Replace(update, "{", `{"sessionUpdate":"tool_call_update",`, 1))
}

// writerWithApprovals makes the scripted session a writer whose user answers
// every approval with the given decision.
func writerWithApprovals(t *testing.T, decision runtime.Decision) (configure func(*Session), checkout string) {
	t.Helper()
	checkout = sandboxtest.HostTempDir(t)
	return func(s *Session) {
		s.private, s.checkout = true, checkout
		s.shellScope = shellScope(WorkerPolicy{Checkout: checkout}, os.Environ())
		s.Approvals = &runtime.ApprovalObserver{
			Pending: func(_ string, _ runtime.Operation, resolve func(runtime.Decision) error) {
				_ = resolve(decision)
			},
			Resolved: func(string) {}, Changed: func(string) {}, Completed: func(string, string, *int) {},
		}
	}, checkout
}

func TestStoppedTurnNamesTheCommandTheUserDeclined(t *testing.T) {
	configure, checkout := writerWithApprovals(t, runtime.Deny)
	input := map[string]any{"command": "mvn verify", "workdir": checkout}

	_, _, err := runScriptedPrompt(t, configure,
		displayLine("execute", "shell", "mvn verify", input), permissionLine(7, "execute", "shell", "mvn verify", "pending", input), stoppedByOpenCode)

	if err == nil {
		t.Fatal("the stopped turn did not fail")
	}
	for _, want := range []string{`command "mvn verify"`, "the user declined it"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "operations were denied") {
		t.Errorf("error = %q, want no count for a single denial", err)
	}
}

func TestStoppedTurnNamesTheWriteOutsideTheWorktree(t *testing.T) {
	configure, _ := writerWithApprovals(t, runtime.AllowOnce)
	input := map[string]any{"filePath": "/etc/outside.txt", "content": "x"}

	_, _, err := runScriptedPrompt(t, configure,
		permissionLine(7, "edit", "edit", "Edit /etc/outside.txt", "pending", input), stoppedByOpenCode)

	if err == nil {
		t.Fatal("the stopped turn did not fail")
	}
	for _, want := range []string{"edit", "/etc/outside.txt", "no approval"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
}

func TestStoppedTurnNamesTheLastDenialAndCountsTheOthers(t *testing.T) {
	configure, _ := writerWithApprovals(t, runtime.Deny)
	_, _, err := runScriptedPrompt(t, configure,
		permissionLine(7, "edit", "edit", "Edit /etc/first.txt", "pending", map[string]any{"filePath": "/etc/first.txt"}),
		permissionLine(8, "edit", "edit", "Edit /etc/second.txt", "pending", map[string]any{"filePath": "/etc/second.txt"}),
		stoppedByOpenCode)

	if err == nil || !strings.Contains(err.Error(), "/etc/second.txt") || strings.Contains(err.Error(), "/etc/first.txt") ||
		!strings.Contains(err.Error(), "2 operations were denied") {
		t.Fatalf("error = %v, want the last denied operation and a count of 2", err)
	}
}

func TestStoppedTurnWithoutADenialSaysNoneWasRecorded(t *testing.T) {
	_, _, err := runScriptedPrompt(t, nil, stoppedByOpenCode)

	if err == nil || !strings.Contains(err.Error(), "denied no operation") {
		t.Fatalf("error = %v, want it to say that Better Orchestrator denied nothing", err)
	}
}

func TestEveryDenialWithoutAReportRecordsItsReason(t *testing.T) {
	for _, tc := range []struct {
		name string
		// ask sends the permission request that is denied.
		ask  func(t *testing.T, f *acpFixture)
		want []string
	}{
		{"read-only worker", func(t *testing.T, f *acpFixture) {
			f.session.private = false
			f.turn.approvals = nil
			f.ask(t, 1, "edit", "edit", "Edit a.txt", map[string]any{"filePath": f.checkout + "/a.txt"})
		}, []string{"edit", "a.txt", "read-only"}},
		{"command outside the worktree", func(t *testing.T, f *acpFixture) {
			f.ask(t, 1, "execute", "shell", "ls", map[string]any{"command": "ls", "cwd": os.TempDir()})
		}, []string{`command "ls"`, "not inside the worktree"}},
		{"request that does not match the displayed command", func(t *testing.T, f *acpFixture) {
			f.handle(t, permissionLine(1, "execute", "shell", "ls", "pending", map[string]any{"command": "ls", "workdir": f.checkout}))
		}, []string{`command "ls"`, "did not match"}},
		{"permission request for another session", func(t *testing.T, f *acpFixture) {
			f.handle(t, strings.Replace(permissionLine(1, "edit", "edit", "Edit a.txt", "pending", nil), `"sessionId":"session-1"`, `"sessionId":"other"`, 1))
		}, []string{"another session"}},
		{"web fetch that does not match", func(t *testing.T, f *acpFixture) {
			f.handle(t, permissionLine(1, "fetch", "webfetch", "https://example.com", "pending", map[string]any{"url": "https://example.com"}))
		}, []string{"https://example.com", "did not match"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newACPFixture(t)
			tc.ask(t, f)

			got := f.turn.denialSummary()
			if got == "" {
				t.Fatal("the denial was not recorded")
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("summary = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}
