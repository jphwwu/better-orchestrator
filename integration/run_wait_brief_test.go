package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const briefRunLongReplyTask = "Return a long reply after three failed steps"

func TestRunWaitBriefIncludesNineWorkersAcrossCLIAndMCP(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	const run = "nine-workers"
	wantLines := make([]string, 0, 9)
	for i := range 9 {
		name := fmt.Sprintf("Worker %d", i+1)
		worker := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", run, "--name", name, "--task", briefRunLongReplyTask)
		wantLines = append(wantLines, name+" "+worker.RequestID+" completed | steps: 3 (3 failed, 0 denied) | cost: not reported | "+
			strings.Repeat("界", 199)+"…")
	}

	stdout, stderr, err := cliOutput(owner, "wait", "--run", run, "--brief", "--until-quiescent", "--debounce", "0")
	if err != nil {
		t.Fatalf("CLI brief wait: %v\n%s", err, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 11 || !strings.HasPrefix(lines[0], "bundle: ") ||
		lines[1] != "woke_for: quiescent | more: false | repeat: false | busy: []" {
		t.Fatalf("CLI brief wait = %d lines, want the bundle, metadata and nine workers\n%s", len(lines), stdout)
	}
	id := strings.TrimPrefix(lines[0], "bundle: ")
	if !slices.Equal(slices.Sorted(slices.Values(lines[2:])), slices.Sorted(slices.Values(wantLines))) {
		t.Fatal("CLI brief wait did not include all nine workers with their shortened replies and failure counts")
	}

	// Older CLI builds render the returned entries themselves.
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	t.Setenv("CLAUDE_CODE_SESSION_ID", deliveryOwnerSession)
	t.Setenv("CODEX_THREAD_ID", "")
	coordinator, err := local.CoordinatorClient()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := coordinator.WaitRun(owner.context, core.RunWaitInput{RunLabel: run, Brief: true, UntilQuiescent: true})
	if err != nil || raw.BundleID != id || len(raw.Entries) != 9 {
		t.Fatalf("brief response on the coordinator socket = %s, %d entries, %v", raw.BundleID, len(raw.Entries), err)
	}
	for _, entry := range raw.Entries {
		if !entry.ReplyTruncated || entry.Reply != strings.Repeat("界", 199)+"…" {
			t.Errorf("service brief reply for %s has %d code points (truncated %t)", entry.RequestID, utf8.RuneCountInString(entry.Reply), entry.ReplyTruncated)
		}
	}

	session := connectMCP(owner)
	input := map[string]any{"run_label": run, "brief": true, "until_quiescent": true, "debounce_seconds": 0}
	type briefBundle struct {
		BundleID string   `json:"bundle_id"`
		More     bool     `json:"more"`
		Repeat   bool     `json:"repeat"`
		Entries  []string `json:"entries"`
	}
	requireBrief := func() {
		result := mcpJSON[briefBundle](owner, session, "wait_for_run", input)
		if result.BundleID != id || !result.Repeat || result.More || !slices.Equal(result.Entries, lines[2:]) {
			t.Fatalf("MCP brief repeat = %s, repeat %t, more %t, %d lines, want the original CLI bundle and lines",
				result.BundleID, result.Repeat, result.More, len(result.Entries))
		}
	}
	requireBrief()
	delete(input, "brief")
	full := mcpJSON[core.RunBundle](owner, session, "wait_for_run", input)
	if full.BundleID != id || !full.Repeat || full.More || len(full.Entries) != 9 {
		t.Fatalf("MCP full repeat = %s, repeat %t, more %t, %d entries", full.BundleID, full.Repeat, full.More, len(full.Entries))
	}
	size := 0
	excerptLength := utf8.RuneCountInString(full.Entries[0].Reply)
	for i, entry := range full.Entries {
		if !strings.HasPrefix(lines[i+2], entry.WorkerName+" "+entry.RequestID+" ") ||
			entry.StepSummary == nil || entry.StepSummary.Failed != 3 {
			t.Fatalf("MCP full entry %s does not match the CLI line or its failure count", entry.RequestID)
		}
		if length := utf8.RuneCountInString(entry.Reply); length == 0 || length != excerptLength || length >= 2000 || !entry.ReplyTruncated {
			t.Errorf("MCP full entry %s has a %d-character excerpt (truncated %t), want the same shortened excerpt for all nine workers", entry.RequestID, length, entry.ReplyTruncated)
		}
		data, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		size += len(data)
	}
	if size > core.RunBundleBudget {
		t.Fatalf("MCP full repeat entries take %d bytes", size)
	}
	input["brief"] = true
	requireBrief()

	h.crash()
	h.startService()
	session = connectMCP(owner)
	requireBrief()
}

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
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "bundle: ") {
		t.Fatalf("brief wait = %q, want the bundle line and two entry lines", output)
	}
	id := strings.TrimPrefix(lines[0], "bundle: ")
	for _, want := range []string{
		"First worker " + first.RequestID + " completed | steps: 0 (0 failed, 0 denied) | cost: not reported | Independent session ready.",
		"Second worker " + second.RequestID + " completed | steps: 0 (0 failed, 0 denied) | cost: not reported | Independent session ready.",
	} {
		if lines[2] != want && lines[3] != want {
			t.Errorf("brief wait = %q, missing %q", output, want)
		}
	}
	if lines[1] != "woke_for: quiescent | more: false | repeat: false | busy: []" {
		t.Errorf("brief metadata = %q", lines[1])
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
