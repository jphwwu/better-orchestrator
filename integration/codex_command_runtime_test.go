package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCodexWritingWorkerKeepsItsCommandRuntimeBetweenRequests(t *testing.T) {
	const followUp = "Run the second command."
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []struct {
				Role    string
				Content []struct{ Text string }
				CallID  string `json:"call_id"`
				Output  json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		id := "first"
		for _, item := range request.Input {
			if item.Role == "user" && len(item.Content) == 1 && taskWithoutRevision(item.Content[0].Text) == followUp {
				id = "second"
			}
		}
		for _, item := range request.Input {
			if item.CallID == id && len(item.Output) != 0 {
				conversationReply(w, id, string(item.Output))
				return
			}
		}

		// A direct exec_command call would bypass the Code Mode host.
		command := "echo second"
		if id == "first" {
			// /bin/sh, because zsh's BG_NICE writes "nice(5) failed" into
			// the output inside the sandbox.
			command = `/bin/sh -c 'nohup /bin/sleep 600 </dev/null >/dev/null 2>&1 &
child=$!
echo "$child" > background.pid && kill -0 "$child" && echo first'`
		}
		cell := fmt.Sprintf(`text(await tools.exec_command({cmd: %q, login: false}))`, command)
		writeResponse(w, "response-"+id, map[string]any{
			"type": "custom_tool_call", "name": "exec", "call_id": id, "id": "call-" + id, "input": cell,
		})
	}))
	config := filepath.Join(filepath.Dir(h.repo), "codex", "config.toml")
	writeTestFile(t, config, "features.code_mode = true\nfeatures.code_mode_prewarm = false\n"+readFile(t, config))
	commitInitialFile(h)

	check := func(receipt testReceipt, output string) {
		t.Helper()
		result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID, "--tool-groups")
		if result.Status != "completed" || strings.Contains(strings.ToLower(result.Reply), "exec runtime was replaced") {
			t.Fatalf("request = %s (%s), reply = %q", result.Status, result.Error, result.Reply)
		}
		var commands []core.ToolGroup
		for _, group := range result.ToolGroups {
			if strings.Contains(strings.ToLower(group.Output), "exec runtime was replaced") {
				t.Fatalf("unexpected runtime replacement in tool output: %q", group.Output)
			}
			if group.Kind == "exec" {
				commands = append(commands, group)
			}
		}
		if len(commands) != 1 || commands[0].ExitCode == nil || *commands[0].ExitCode != 0 || strings.TrimSpace(commands[0].Output) != output {
			t.Fatalf("want one successful command printing %q: groups = %+v, reply = %q", output, result.ToolGroups, result.Reply)
		}
	}

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "codex", "--role", "writing", "--task", "Run the first command.")
	check(first, "first")
	tree := waitForWritingCheckout(h, first.WorkerID)
	pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(tree.Path, "background.pid"))))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid background process PID %d: %v", pid, err)
	}
	pollUntil(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })

	second := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", followUp)
	check(second, "second")
}
