package integration

import (
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCodexClaimPreservesRunAndPendingReply(t *testing.T) {
	h := newSessionFixture(t)
	caller := func(thread string) *harness {
		c := *h
		c.env = append(slices.Clone(h.env), "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID="+thread, "CODEX_SESSION_ID=")
		return &c
	}

	outside := caller("")
	chat := caller(deliveryOwnerSession)
	other := caller(deliveryOtherSession)
	receipt := cliJSON[testReceipt](outside, "start", "--repo", h.repo, "--name", "Build", "--run", "Night", "--task", independent)
	waitForDeliveryWorkerReady(h, receipt.WorkerID)

	claim := []string{"claim", receipt.WorkerID}
	if err := outside.command(claim...).Run(); err == nil {
		t.Fatal("claimed without a conversation")
	}
	identity := cliJSON[core.WorkerIdentity](chat, claim...)
	if identity.Name != "Build" || identity.RunLabel != "Night" {
		t.Fatalf("claim changed the worker labels: %+v", identity)
	}
	if err := other.command(claim...).Run(); err == nil {
		t.Fatal("another conversation claimed an owned worker")
	}

	requireDelivery(t, waitForDelivery(chat), receipt, "completed")
	renamed := cliJSON[core.WorkerIdentity](other, "rename", "--worker", receipt.WorkerID, "--run", "Release")
	if renamed.Name != "Build" || renamed.RunLabel != "Release" {
		t.Fatalf("run update = %+v", renamed)
	}
	if err := other.command(claim...).Run(); err == nil {
		t.Fatal("editing the run label transferred ownership")
	}
}
