package core

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelRefusalKeepsTheReplyAndNotesThatARetryWillProbablyBeRefused(t *testing.T) {
	t.Parallel()
	service := newRejectingService(t, &rejectingBackend{refuse: true})
	receipt, outcome := startRejectedWriter(t, service)
	if outcome.Status != failed || !outcome.ModelRefused || outcome.Reply != "I started, but" ||
		!strings.Contains(outcome.Error, "the model github-copilot/gpt-5.6-luna refused the request (ACP stop reason refusal)") {
		t.Fatalf("outcome = %+v, want a refusal that keeps the reply", outcome)
	}

	status, err := service.Status(receipt.RequestID)
	if err != nil || !status.CanRetry || status.RetryNote != RefusalRetryNote {
		t.Fatalf("status = %+v, %v; want can_retry with the retry note", status, err)
	}
	if !strings.Contains(status.RetryNote, "rephrase") || !strings.Contains(status.RetryNote, "another model") {
		t.Errorf("retry note = %q", status.RetryNote)
	}
	if result := status.CoordinatorResult(false); !result.ModelRefused || result.Reply != "I started, but" {
		t.Errorf("coordinator result = %+v", result)
	}
}

func TestOtherFailuresHaveNoRetryNote(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	receipt := startFailingWorker(t, service)
	status, err := service.Status(receipt.RequestID)
	if err != nil || !status.CanRetry || status.RetryNote != "" || status.ModelRefused {
		t.Fatalf("status = %+v, %v; want a plain failure", status, err)
	}
}

func TestRefusalRecordedByAnOlderBuildStillLoads(t *testing.T) {
	t.Parallel()
	var request Request
	old := `{"task":"t","status":"failed","error":"OpenCode refused the request","reply":"text"}`
	if err := json.Unmarshal([]byte(old), &request); err != nil {
		t.Fatal(err)
	}
	if request.ModelRefused || request.Error != "OpenCode refused the request" || request.retryNote() != "" {
		t.Fatalf("request = %+v", request)
	}
}
