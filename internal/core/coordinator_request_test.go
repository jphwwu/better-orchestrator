package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCoordinatorResultSerializesCurrentFindingsOnceByDefault(t *testing.T) {
	findings := []ReviewFinding{{
		ID: "finding-1", ReviewerRequestID: "reviewer-request", File: "main.go", Line: 5,
		Message: strings.Repeat("x", 11_000), Verification: "confirmed",
	}}
	status := RequestStatus{Request: Request{
		Review: &Review{
			Status: "findings", Findings: findings,
			Reviewers: []ReviewerResult{{RequestID: "reviewer-request", Status: "findings", Findings: findings}},
		},
		ReviewHistory: []Review{{Status: "clean"}},
	}}

	compact := status.CoordinatorResult(false)
	data, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) >= 20_000 || compact.DetailsOmitted || len(compact.ReviewHistory) != 1 {
		t.Fatalf("compact metadata is %d bytes, details_omitted = %t, %d prior reviews", len(data), compact.DetailsOmitted, len(compact.ReviewHistory))
	}
	if !slices.Equal(compact.Review.Findings, findings) {
		t.Fatal("compact result changed the current review findings")
	}
	reviewer := compact.Review.Reviewers[0]
	if reviewer.RequestID != "reviewer-request" || reviewer.Status != "findings" || len(reviewer.Findings) != 0 {
		t.Fatal("compact result lost reviewer metadata or repeated the findings")
	}

	full := status.CoordinatorResult(true)
	if !slices.Equal(full.Review.Reviewers[0].Findings, findings) {
		t.Fatal("detailed result lost the per-reviewer findings")
	}
}

func TestCoordinatorResultKeepsBothEndsOfAnOversizedErrorAndPreservesReviewHistory(t *testing.T) {
	message := "Worker startup failed.\n" + strings.Repeat("<&\x00é😀", 5_000) + "\nExit code 1."
	status := RequestStatus{Request: Request{
		Status:        failed,
		Error:         message,
		ReviewHistory: []Review{{Status: "findings", Findings: []ReviewFinding{{Message: "Prior finding"}}}},
	}}

	compact := status.CoordinatorResult(false)
	if !compact.DetailsOmitted || compact.metadataSize() >= 20_000 {
		t.Fatalf("compact metadata is %d bytes, details_omitted = %t", compact.metadataSize(), compact.DetailsOmitted)
	}
	start, rest, marked := strings.Cut(compact.Error, "\n[... ")
	count, end, closed := strings.Cut(rest, " characters omitted ...]\n")
	if !marked || !closed || !strings.HasPrefix(start, "Worker startup failed.") || !strings.HasPrefix(message, start) ||
		!strings.HasSuffix(end, "Exit code 1.") || !strings.HasSuffix(message, end) || !utf8.ValidString(compact.Error) {
		t.Fatal("compact error lost an end of the original diagnostic or its omission marker")
	}
	omitted := utf8.RuneCountInString(message) - utf8.RuneCountInString(start) - utf8.RuneCountInString(end)
	if want := fmt.Sprint(omitted); count != want {
		t.Fatalf("omission marker reports %q characters, want %s", count, want)
	}
	if len(compact.ReviewHistory) != 1 || compact.ReviewHistory[0] != (reviewRoundSummary{0, "findings", 1}) {
		t.Fatalf("compact review history = %+v", compact.ReviewHistory)
	}

	if full := status.CoordinatorResult(true); full.Error != message || full.DetailsOmitted {
		t.Fatal("detailed status lost the original diagnostic")
	}
}

func TestCoordinatorResultDropsOversizedCorrectionReportsWithoutChangingHistory(t *testing.T) {
	writerReport := strings.Repeat("Long correction report. ", 1_000)
	status := RequestStatus{Request: Request{
		Task:  strings.Repeat("Task. ", 4_000),
		Reply: strings.Repeat("Reply. ", 4_000),
		Correction: &CorrectionLoop{Round: 1, Limit: 1, StopReason: "clean", Rounds: []CorrectionRound{
			{WriterRequestID: "original"},
			{WriterRequestID: "correction", TestReport: writerReport},
		}},
		Review: &Review{Status: "clean"},
	}}

	compact := status.CoordinatorResult(false)
	if !compact.DetailsOmitted || compact.metadataSize() >= 20_000 {
		t.Fatalf("compact metadata is %d bytes, details_omitted = %t", compact.metadataSize(), compact.DetailsOmitted)
	}
	if compact.Task != status.Task || compact.Reply != status.Reply || compact.Review.Status != "clean" {
		t.Fatal("compacting the response changed the task, reply, or review")
	}
	if compact.Correction.StopReason != "clean" || compact.Correction.Round != 1 ||
		compact.Correction.Rounds[1].WriterRequestID != "correction" || compact.Correction.Rounds[1].TestReport != "" {
		t.Fatalf("compact correction = %+v", compact.Correction)
	}

	full := status.CoordinatorResult(true)
	if full.Correction.Rounds[1].TestReport != writerReport {
		t.Fatal("compacting the response changed the original report")
	}
}

func TestCoordinatorResultBoundsIncompleteReviewDiagnostics(t *testing.T) {
	reason := "The reviewer could not finish. " + strings.Repeat("<&é", 10_000)
	status := RequestStatus{Request: Request{
		Review: &Review{
			Status: "incomplete", Reason: reason,
			Reviewers: []ReviewerResult{{RequestID: "reviewer-request", Status: "incomplete", Reason: reason}},
		},
		ReviewHistory: []Review{{Status: "clean"}},
	}}

	compact := status.CoordinatorResult(false)
	if !compact.DetailsOmitted || compact.metadataSize() >= 20_000 || len(compact.ReviewHistory) != 1 {
		t.Fatalf("compact metadata is %d bytes, details_omitted = %t, %d prior reviews", compact.metadataSize(), compact.DetailsOmitted, len(compact.ReviewHistory))
	}
	if compact.Review.Status != "incomplete" || !strings.HasPrefix(compact.Review.Reason, "The reviewer could not finish.") ||
		compact.Review.Reviewers[0].RequestID != "reviewer-request" || compact.Review.Reviewers[0].Status != "incomplete" {
		t.Fatal("compaction lost the review verdict, reviewer state, or beginning of the reason")
	}

	full := status.CoordinatorResult(true)
	if full.Review.Reason != reason || full.Review.Reviewers[0].Reason != reason {
		t.Fatal("detailed status lost the full review diagnostics")
	}
}

func TestCoordinatorResultKeepsRequiredFindingsEvenWhenTheyExceedTheBudget(t *testing.T) {
	findings := []ReviewFinding{{Message: strings.Repeat("x", 21_000)}}
	status := RequestStatus{Request: Request{
		Review: &Review{Status: "findings", Findings: findings},
	}}

	compact := status.CoordinatorResult(false)
	if !slices.Equal(compact.Review.Findings, findings) {
		t.Fatal("compaction changed current findings that exceed the metadata budget")
	}
}
