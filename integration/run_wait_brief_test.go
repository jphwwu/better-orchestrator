package integration

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRunWaitBriefPrintsOneLinePerRequestAndCanBeAcknowledged(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "night", "--name", "First worker", "--task", independent)
	second := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "night", "--name", "Second worker", "--task", independent)

	cmd := exec.CommandContext(h.context, h.binary, "wait", "--run", "night", "--brief", "--until-quiescent", "--debounce", "0")
	cmd.Env = owner.env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("brief wait: %v\n%s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "bundle: ") {
		t.Fatalf("brief wait = %q, want the bundle line and two entry lines", output)
	}
	id := strings.TrimPrefix(lines[0], "bundle: ")
	for _, want := range []string{
		"First worker " + first.RequestID + " completed | steps: 0 (0 failed, 0 denied) | cost: not reported | Independent session ready.",
		"Second worker " + second.RequestID + " completed | steps: 0 (0 failed, 0 denied) | cost: not reported | Independent session ready.",
	} {
		if lines[1] != want && lines[2] != want {
			t.Errorf("brief wait = %q, missing %q", output, want)
		}
	}
	if !strings.Contains(stderr.String(), "woke_for: quiescent") {
		t.Errorf("brief wait stderr = %q, missing wake reason", stderr.String())
	}

	full, err := waitRun(owner, "night", "--until-quiescent")
	if err != nil {
		t.Fatalf("full wait after brief wait: %v\n%s", err, full)
	}
	if _, repeat := runBundle(t, full); repeat.BundleID != id || !repeat.Repeat || len(repeat.Entries) != 2 {
		t.Fatalf("full wait after brief wait = %+v, want the same unconfirmed bundle", repeat)
	}
	confirmed, err := waitRun(owner, "night", "--until-quiescent", "--ack", id)
	if _, empty := runBundle(t, confirmed); err != nil || empty.BundleID != "" || !empty.Quiescent || len(empty.Entries) != 0 {
		t.Fatalf("wait after acknowledging brief bundle = %s, %v", confirmed, err)
	}
}

func TestPrivateRunWaitBriefThroughMCP(t *testing.T) {
	h := newSessionFixture(t)
	session := connectSession(h, "run-wait-brief", "--session", "run-wait-brief")
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "task": independent, "run_label": "night", "name": "Night worker",
	})
	input := map[string]any{"run_label": "night", "brief": true, "until_quiescent": true, "debounce_seconds": 0}
	type briefBundle struct {
		BundleID string   `json:"bundle_id"`
		WokeFor  string   `json:"woke_for"`
		Entries  []string `json:"entries"`
	}
	result := mcpJSON[briefBundle](h, session, "wait_for_run", input)
	want := "Night worker " + receipt.RequestID + " completed | steps: 0 (0 failed, 0 denied) | cost: not reported | Independent session ready."
	if result.BundleID == "" || result.WokeFor != core.WokeForQuiescent || len(result.Entries) != 1 || result.Entries[0] != want {
		t.Fatalf("brief MCP wait = %+v, want %q", result, want)
	}
	delete(input, "brief")
	input["ack"] = result.BundleID
	if empty := mcpJSON[core.RunBundle](h, session, "wait_for_run", input); empty.BundleID != "" || !empty.Quiescent || len(empty.Entries) != 0 {
		t.Fatalf("MCP wait after acknowledging brief bundle = %+v", empty)
	}
}
