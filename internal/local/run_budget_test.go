package local

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestBudgetedStartNeverFallsBackToAnOlderService(t *testing.T) {
	calls := 0
	legacy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/v3/workers" {
			t.Fatalf("budgeted start reached a legacy route: %s %s", r.Method, r.URL.Path)
		}
		http.NotFound(w, r)
	})
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: legacy}}}
	_, err := client.Start(t.Context(), core.StartInput{
		Repository: "/fixture", Task: "Use the fake", SubmissionID: "budget-test",
		RunBudget: &core.RunBudget{RunID: "run", LimitNanoAIU: 10, ReserveNanoAIU: 5},
	})
	if !errors.Is(err, errOlderService) || calls != 1 {
		t.Fatalf("budgeted start against older build = %v after %d calls", err, calls)
	}
}

func TestReviewSubmissionNeverFallsBackToAnOlderService(t *testing.T) {
	var calls int
	legacy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/requests/review" || r.URL.Path == "/workers" {
			t.Fatal("older service could start a second paid review")
		}
		http.NotFound(w, r)
	})
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: legacy}}}
	_, err := client.StartIndependentReview(t.Context(), core.ReviewRequestInput{RequestID: "writer", SubmissionID: "retry"})
	if !errors.Is(err, errOlderService) || calls != 1 {
		t.Fatalf("older service: %v after %d calls", err, calls)
	}
	if _, err = client.ListWorkerCosts(t.Context(), false, []string{"writer"}); !errors.Is(err, errOlderService) || calls != 2 {
		t.Fatalf("older service silently dropped cost attribution: %v after %d calls", err, calls)
	}
}
