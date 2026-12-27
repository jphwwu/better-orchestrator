package integration

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRequiredCasesSurviveLostReceiptsAndUnconfirmedDelivery(t *testing.T) {
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	commitInitialFile(h)
	writeTestFile(t, filepath.Join(h.repo, "price"), "echo 250\n")
	gitInCheckout(h, h.repo, "add", "price")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Flat price")
	args := []string{"start", "--repo", h.repo, "--role", "writing", "--task", independent, "--submission-id", "fixed-price",
		"--check", "test \"$(sh price 6001)\" = 250", "--required-case", `{"version":"shipping-v1","command":"sh price","input":"5999","expected":"700"}`}
	loseTargetedDelivery(t, h, args...)
	writer := cliJSON[testReceipt](h, args...)
	waitForDeliveryWorkerReady(h, writer.WorkerID)
	if workers := cliJSON[core.WorkerList](h, "list"); len(workers.Workers) != 1 {
		t.Fatalf("duplicate writer: %+v", workers)
	}
	changed := append([]string{}, args...)
	changed[len(changed)-1] = strings.Replace(changed[len(changed)-1], "700", "250", 1)
	if out, err := h.command(changed...).CombinedOutput(); err == nil || !strings.Contains(string(out), "different submission") {
		t.Fatalf("replaced expected price: %v %s", err, out)
	}
	loseTargetedDelivery(t, h, "wait", writer.RequestID)
	h.crash()
	h.startService()
	waitForWriterInspection(h, writer.RequestID)
	inspection := assertBlockedAcceptance(h, writer, "required cases failed", "check failed")
	if inspection.Check == nil || len(inspection.Check.Commands) != 2 || inspection.Check.Commands[0].Failed() || !strings.Contains(inspection.Check.Describe(), `expected "700", got "250"`) {
		t.Fatalf("missing price mismatch: %+v", inspection)
	}
	terminal := openTerminalAt(h, 48, 210)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	terminal.expect(ctx, t, "Writer tests not observed")
	terminal.expect(ctx, t, "Required cases failed")
	terminal.expect(ctx, t, `expected "700", got "250"`)
	terminal.detach(ctx, t)

	first, second := startWaitAny(h), startWaitAny(h)
	a, b := <-first, <-second
	requireReceipts(t, a.requests(t), writer)
	if a.bundle(t) != b.bundle(t) || a.content() != b.content() || a.repeat() == b.repeat() {
		t.Fatalf("two different deliveries: %s %s", a.output, b.output)
	}
	if late := waitAny(h); late.bundle(t) != a.bundle(t) || !late.repeat() {
		t.Fatalf("lost unconfirmed result: %s", late.output)
	}
	requireDeliveryWaitBlocked(t, startWaitAny(h, "--ack", a.bundle(t)))
}

func TestRequiredCasesSharedMCPStartAndEvidenceIntegrity(t *testing.T) {
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	commitInitialFile(h)
	m := connectMCP(h)
	options := map[string]any{"role": "writing", "repository": h.repo, "check_commands": []string{"true"},
		"required_cases": []core.RequiredCase{{Version: "v1", Command: "printf '%s'", Input: "one 'literal' $(echo two)", Expected: "one 'literal' $(echo two)"}}}
	preview := mcpJSON[core.WorkerStartPreview](h, m, "preview_worker_start", options)
	if len(preview.RequiredCases) != 1 {
		t.Fatalf("missing preview: %+v", preview)
	}
	options["task"] = independent
	writer := mcpJSON[testReceipt](h, m, "start_worker", options)
	waitForDeliveryWorkerReady(h, writer.WorkerID)
	before := cliJSON[core.RequestChanges](h, "changes", writer.RequestID)
	if !before.Acceptance.Ready || before.Acceptance.RequiredCases != "verified" || len(before.Check.Commands) != 2 {
		t.Fatalf("case evidence: %+v", before)
	}
	for _, change := range []string{"missing", "replaced", "version", "skipped", "truncated"} {
		check := *before.Check
		check.Commands = append([]core.CheckCommandResult(nil), check.Commands...)
		c := *check.Commands[1].Case
		check.Commands[1].Case = &c
		switch change {
		case "missing":
			check.Commands = check.Commands[:1]
		case "replaced":
			c.Expected = "replacement"
			c.Actual = c.Expected
		case "version":
			c.Version = "v2"
		case "skipped":
			c.Status = "skipped"
		case "truncated":
			check.Commands[1].OutputTruncated = true
		}
		data, err := json.Marshal(check)
		if err != nil {
			t.Fatal(err)
		}
		h.crash()
		editHistorySection(t, filepath.Join(h.stateDir, writer.RequestID+".json"), "request", func(fields map[string]json.RawMessage) { fields["check"] = data })
		h.startService()
		waitForWriterInspection(h, writer.RequestID)
		got := cliJSON[core.RequestChanges](h, "changes", writer.RequestID)
		if got.Acceptance.Ready || got.Acceptance.RequiredCases == "verified" || got.Acceptance.RequiredCases == "not configured" || got.Acceptance.NextAction == "" {
			t.Fatalf("accepted %s evidence: %+v", change, got.Acceptance)
		}
	}
}
