package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCloseGuidanceForMissingConversation(t *testing.T) {
	for _, reason := range []string{"worker has no owning conversation", "close requires a conversation identity"} {
		t.Run(reason, func(t *testing.T) {
			refusal := fmt.Errorf("%w: %s", core.ErrWorkerCloseRefused, reason)
			err := closeGuidance(refusal)
			if !errors.Is(err, refusal) || !errors.Is(err, core.ErrWorkerCloseRefused) {
				t.Fatalf("close guidance lost the refusal: %v", err)
			}
			for _, text := range []string{refusal.Error(), "better-orchestrator tui", "select the worker, press F1, and confirm with Enter"} {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("close guidance %q is missing %q", err, text)
				}
			}
			if strings.Contains(err.Error(), "claim") {
				t.Errorf("close guidance suggests claiming without a conversation: %v", err)
			}
		})
	}
}

func TestCloseGuidancePreservesOtherOutcomes(t *testing.T) {
	for name, outcome := range map[string]error{
		"success":           nil,
		"foreign worker":    fmt.Errorf("%w: worker belongs to another conversation", core.ErrWorkerCloseRefused),
		"busy worker":       fmt.Errorf("%w: worker has an active request; use cancel to stop its work", core.ErrWorkerCloseRefused),
		"canceling worker":  core.CancelingRefusal("worker is still canceling its work"),
		"client canceled":   context.Canceled,
		"no timely reply":   context.DeadlineExceeded,
		"older service":     errors.New("shared service is older; run better-orchestrator update"),
		"unclassified text": errors.New("worker close refused: close requires a conversation identity"),
	} {
		t.Run(name, func(t *testing.T) {
			if err := closeGuidance(outcome); err != outcome {
				t.Fatalf("close guidance changed %v into %v", outcome, err)
			}
		})
	}
}

func TestCloseHelpExplainsArchivingWithoutAConversation(t *testing.T) {
	page := strings.Join(strings.Fields(callHelp(t, "close", "--help")), " ")
	for _, text := range []string{
		"CLI close requires the worker's owning conversation",
		"better-orchestrator tui, select the worker, press F1, and confirm with Enter",
		"archive, TUI Ctrl+Y",
		"Worktree and branch removal has separate checks. A local merge alone does not qualify.",
	} {
		if !strings.Contains(page, text) {
			t.Errorf("close help omits %q", text)
		}
	}
}
