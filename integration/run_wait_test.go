package integration

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// waitAnyArgs is wait --any with the given arguments. This build's CLI holds
// results for its default debounce; the tests ask it to return at once. An
// older CLI has no such flag.
func waitAnyArgs(h *harness, args ...string) []string {
	waitArgs := []string{"wait", "--any"}
	if h.binary == suiteBinary {
		waitArgs = append(waitArgs, "--debounce", "0")
	}
	return append(waitArgs, args...)
}

// waitRun runs one wait --run without debounce and returns stdout. On
// failure, it also returns the diagnostics for the test to report.
func waitRun(h *harness, args ...string) (string, error) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.context, 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, h.binary, append([]string{"wait", "--debounce", "0", "--run"}, args...)...)
	command.Env = h.env
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return string(output) + stderr.String(), err
	}
	return string(output), err
}

// runBundle reads the output of a wait --run: the bundle line, if any, and
// the bundle.
func runBundle(t *testing.T, output string) (string, core.RunBundle) {
	t.Helper()
	var id string
	if first, rest, found := strings.Cut(output, "\n"); strings.HasPrefix(first, "bundle: ") && found {
		id, output = strings.TrimPrefix(first, "bundle: "), rest
	}
	var bundle core.RunBundle
	if err := json.Unmarshal([]byte(output), &bundle); err != nil {
		t.Fatalf("decode wait --run output %q: %v", output, err)
	}
	if id != bundle.BundleID {
		t.Fatalf("bundle line %q, bundle_id %q", id, bundle.BundleID)
	}
	return id, bundle
}

func entryRequests(bundle core.RunBundle) []string {
	var ids []string
	for _, entry := range bundle.Entries {
		ids = append(ids, entry.RequestID)
	}
	slices.Sort(ids)
	return ids
}

func TestRunWaitReturnsTheRunsRequestsOnceItIsQuiescent(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "night", "--task", independent)
	second := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "night", "--task", independent)
	other := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "day", "--task", independent)

	output, err := waitRun(owner, "night", "--until-quiescent")
	if err != nil {
		t.Fatalf("wait --run: %v\n%s", err, output)
	}
	id, bundle := runBundle(t, output)
	want := []string{first.RequestID, second.RequestID}
	slices.Sort(want)
	if id == "" || !bundle.Quiescent || bundle.WokeFor != core.WokeForQuiescent || !slices.Equal(entryRequests(bundle), want) {
		t.Fatalf("run bundle = %+v, want %v", bundle, want)
	}

	again, err := waitRun(owner, "night", "--until-quiescent")
	if _, repeat := runBundle(t, again); err != nil || !repeat.Repeat || repeat.BundleID != id {
		t.Fatalf("wait --run without the ack = %s, %v; want the bundle again", again, err)
	}
	confirmed, err := waitRun(owner, "night", "--until-quiescent", "--ack", id)
	if _, empty := runBundle(t, confirmed); err != nil || empty.BundleID != "" || !empty.Quiescent || len(empty.Entries) != 0 {
		t.Fatalf("wait --run after the ack = %s, %v; want an empty quiescent return", confirmed, err)
	}

	// The other run's request stays for a wait that covers it.
	results := waitForDelivery(owner)
	requireReceipts(t, results, other)
}

func TestRunWaitIsRefusedWithoutAConversationOrForARunWithoutWorkers(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "night", "--task", independent)

	if output, err := waitRun(inClaudeConversation(h, ""), "night"); err == nil || !strings.Contains(output, "requires one conversation ID") {
		t.Fatalf("wait --run without a conversation = %s, %v", output, err)
	}
	if output, err := waitRun(owner, "day"); err == nil || !strings.Contains(output, "day") {
		t.Fatalf("wait --run for a run without workers = %s, %v", output, err)
	}

	session := connectMCP(inClaudeConversation(h, ""))
	refused, err := session.CallTool(h.context, &mcp.CallToolParams{Name: "wait_for_run", Arguments: map[string]any{"run_label": "night"}})
	if err != nil || !refused.IsError || !strings.Contains(toolText(refused), "conversation ID") {
		t.Fatalf("shared wait_for_run without a conversation = %+v, %v", refused, err)
	}
}

func TestPrivateSessionWaitsForItsRunThroughMCP(t *testing.T) {
	h := newSessionFixture(t)
	session := connectSession(h, "run-wait", "--session", "run-wait")
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "task": independent, "run_label": "night"})

	input := map[string]any{"run_label": "night", "until_quiescent": true, "debounce_seconds": 0, "timeout_seconds": 10}
	bundle := mcpJSON[core.RunBundle](h, session, "wait_for_run", input)
	if bundle.BundleID == "" || !bundle.Quiescent || !slices.Equal(entryRequests(bundle), []string{receipt.RequestID}) {
		t.Fatalf("private wait_for_run = %+v, want the finished request", bundle)
	}
	input["ack"] = bundle.BundleID
	if empty := mcpJSON[core.RunBundle](h, session, "wait_for_run", input); empty.BundleID != "" || !empty.Quiescent || len(empty.Entries) != 0 {
		t.Fatalf("private wait_for_run after the ack = %+v, want an empty quiescent return", empty)
	}
}

func TestNewClientsRunWaitAgainstAnOlderServiceNamesTheUpdate(t *testing.T) {
	h := newSessionFixture(t)
	h.crash()
	older := withBinary(h, olderBinary(t))
	older.startService()
	owner := inClaudeConversation(h, deliveryOwnerSession)
	cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "night", "--task", independent)

	if output, err := waitRun(owner, "night", "--until-quiescent"); err == nil || !strings.Contains(output, "better-orchestrator update") {
		t.Fatalf("wait --run against an older service = %s, %v; want the update named", output, err)
	}
	session := connectMCP(owner)
	refused, err := session.CallTool(h.context, &mcp.CallToolParams{Name: "wait_for_run", Arguments: map[string]any{"run_label": "night"}})
	if err != nil || !refused.IsError || !strings.Contains(toolText(refused), "better-orchestrator update") {
		t.Fatalf("shared wait_for_run against an older service = %+v, %v", refused, err)
	}
}

func TestOlderClientsWaitAnyIsNotHeldByTheNewServicesDebounce(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	older := withBinary(owner, olderBinary(t))
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)
	if delivered := waitAny(older); delivered.err != nil || !strings.Contains(string(delivered.output), first.RequestID) {
		t.Fatalf("older wait --any = %s, %v", delivered.output, delivered.err)
	}

	// The wait runs before the request finishes: a 20 second debounce would
	// outlast the wait's 15 second limit.
	pending := startWaitAny(older)
	requireDeliveryWaitBlocked(t, pending)
	next := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	if delivered := <-pending; delivered.err != nil || !strings.Contains(string(delivered.output), next.RequestID) {
		t.Fatalf("older wait --any for a request that finished during it = %s, %v", delivered.output, delivered.err)
	}
}

// toolText is the text of a tool result, such as its error.
func toolText(result *mcp.CallToolResult) string {
	text := &strings.Builder{}
	for _, block := range result.Content {
		if content, ok := block.(*mcp.TextContent); ok {
			text.WriteString(content.Text)
		}
	}
	return text.String()
}
