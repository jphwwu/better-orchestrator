package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInspectToolGroupsWhileSwitchingWorkers(t *testing.T) {
	const (
		firstTask   = "Inspect a streamed command"
		secondTask  = "A separate worker history"
		firstStart  = "alpha-stream"
		firstEnd    = "alpha-finished"
		secondEnd   = "beta-failed"
		otherOutput = "other-worker"
		nextGroup   = "\x1b[1;3B"
		prevGroup   = "\x1b[1;3A"
		toggle      = "\x1b\r"
	)
	releaseFirstCall := make(chan struct{})
	var firstCommand string
	secondCommand := "printf '%s-%s\\n' beta failed; exit 7"

	model := func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []struct {
				Type, Role string
				CallID     string `json:"call_id"`
				Content    []struct{ Text string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		separateWorker := false
		for _, item := range payload.Input {
			if item.Role == "user" && len(item.Content) > 0 && taskWithoutRevision(item.Content[0].Text) == secondTask {
				separateWorker = true
			}
		}

		id := "tool-first"
		for _, item := range payload.Input {
			if item.Type != "function_call_output" {
				continue
			}

			if separateWorker || item.CallID == "tool-second" {
				scriptedReply(w, r)
				return
			}

			if item.CallID == "tool-first" {
				id = "tool-second"
			}
		}

		var command string
		switch {
		case separateWorker:
			command = "printf '%s-%s\\n' other worker"
		case id == "tool-second":
			command = secondCommand
		default:
			select {
			case <-releaseFirstCall:
				command = firstCommand
			case <-r.Context().Done():
				return
			}
		}

		args, _ := json.Marshal(map[string]any{"cmd": command, "login": false, "yield_time_ms": 30000})
		writeResponse(w, id, map[string]any{
			"id": id, "type": "function_call", "name": "exec_command", "call_id": id, "arguments": string(args),
		})
	}

	h := newHarness(t, http.HandlerFunc(model))
	fixture := filepath.Dir(h.repo)
	emitPath, releasePath := filepath.Join(fixture, "emit"), filepath.Join(fixture, "release")
	firstCommand = fmt.Sprintf(
		"while [ ! -f %q ]; do sleep 0.1; done; printf '%%s-%%s\\n' alpha stream; "+
			"while [ ! -f %q ]; do sleep 0.1; done; printf '%%s-%%s\\n' alpha finished", emitPath, releasePath,
	)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", firstTask)
	cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", secondTask)

	useFlatWorkerList(h)
	terminal := openTerminalAt(h, 30, 46)
	press := func(keys string, expected ...string) {
		t.Helper()
		checkpoint := len(terminal.contents())
		terminal.typeKeys(t, keys)
		for _, text := range expected {
			ctx, cancel := context.WithTimeout(h.context, 4*time.Second)
			defer cancel()
			terminal.expectAfter(ctx, t, checkpoint, text)
		}
	}

	// The narrow worker list places activity on the line below the selected row.
	terminal.expect(h.context, t, "▌ ● repo  working")
	close(releaseFirstCall)
	terminal.expect(h.context, t, "· Running while")
	terminal.expect(h.context, t, "▸ exec")
	press(nextGroup, "› ▸ exec")
	press(toggle, "Result running")
	if err := os.WriteFile(emitPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	terminal.expect(h.context, t, firstStart)
	press("\x1b[B", secondTask)

	// A finished request is folded into one summary line; open it before its groups.
	// A key pressed while the request still runs finds no such line.
	terminal.expect(h.context, t, "▸ 1 step")
	press(nextGroup, "› ▸ 1 step")
	press(toggle, "› ▾ 1 step")
	press(nextGroup, "› ▸ exec printf")
	press(toggle, otherOutput)

	// The first call remains expanded and continues streaming while another worker is selected.
	if err := os.WriteFile(releasePath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "completed" {
		t.Fatalf("first worker result = %+v", result)
	}

	// The finished first request is folded now; its focus falls back to the summary.
	press("\x1b[A", "› ▸ 2 steps")
	press(toggle, firstEnd, "Result ran (exit 0)")
	terminal.expect(h.context, t, "  ▸ exec printf '%s-%s\\n' beta")
	press(nextGroup, "› ▾ exec while")
	press(nextGroup, "› ▸ exec printf")
	press(toggle, secondEnd, "Result failed (exit 7)")
	press(prevGroup, "› ▾ exec while")
	press(toggle, "› ▸ exec while")
	press(nextGroup, "› ▾ exec printf")
	press(toggle, "› ▸ exec printf")

	type groupsStatus struct {
		ToolGroups []struct {
			Call, Output, Status string
			ExitCode             int `json:"exit_code"`
		} `json:"tool_groups"`
	}
	status := cliJSON[groupsStatus](h, "status", first.RequestID, "--tool-groups")
	if len(status.ToolGroups) != 2 {
		t.Fatalf("want two distinct tool groups, got %+v", status)
	}

	firstGroup, secondGroup := status.ToolGroups[0], status.ToolGroups[1]
	if firstGroup.Call != firstCommand || firstGroup.Output != firstStart+"\n"+firstEnd+"\n" ||
		firstGroup.Status != "completed" || firstGroup.ExitCode != 0 {
		t.Fatalf("first group = %+v", firstGroup)
	}

	if secondGroup.Call != secondCommand || secondGroup.Output != secondEnd+"\n" ||
		secondGroup.Status != "failed" || secondGroup.ExitCode != 7 {
		t.Fatalf("second group = %+v", secondGroup)
	}
}
