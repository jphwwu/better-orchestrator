package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCoordinatorResultReviewOutcome(t *testing.T) {
	t.Parallel()
	requestedReviewer := ReviewerOptions{Runtime: RuntimeCodex}
	refutedFinding := ReviewFinding{Verification: "refuted"}
	incompletePanel := &Review{
		Status:   "findings",
		Findings: []ReviewFinding{refutedFinding},
		Reviewers: []ReviewerResult{
			{Status: "findings", Findings: []ReviewFinding{refutedFinding}},
			{Status: "incomplete", Reason: "Missing test fixture."},
		},
		Verification: &FindingVerification{Status: "completed"},
	}

	tests := []struct {
		name       string
		status     string
		reviewer   ReviewerOptions
		review     *Review
		correction *CorrectionLoop
		check      *CheckRun
		loopEnd    *LoopEnd
		rootID     string
		role       string
		want       string
	}{
		{name: "without review", want: "not requested"},
		{name: "read-only worker", role: "read-only"},
		{name: "queued writer awaiting review", status: "queued", reviewer: requestedReviewer},
		{name: "working writer awaiting review", status: "working", reviewer: requestedReviewer},
		{name: "failed writer before review", status: "failed", reviewer: requestedReviewer, want: "no review"},
		{name: "canceled writer before review", status: "canceled", reviewer: requestedReviewer, want: "no review"},
		{name: "first review clean", review: &Review{Status: "clean"}, want: "clean"},
		{name: "loop clean at round zero", review: &Review{Status: "clean"},
			correction: &CorrectionLoop{StopReason: "clean"}, want: "clean"},
		{name: "all findings refuted", review: &Review{Status: "clean after verification"},
			correction: &CorrectionLoop{StopReason: "no confirmed findings"}, want: "clean"},
		{name: "manual follow-up after confirmed finding",
			review: &Review{Status: "findings", Findings: []ReviewFinding{{Verification: "confirmed"}}},
			want:   "findings, no correction requested"},
		{name: "one correction succeeded", review: &Review{Status: "findings"},
			correction: &CorrectionLoop{Round: 1, StopReason: "clean"}, want: "corrected in 1 round"},
		{name: "two corrections succeeded", review: &Review{Status: "findings"},
			correction: &CorrectionLoop{Round: 2, StopReason: "clean"}, want: "corrected in 2 rounds"},
		{name: "verification clears latest round", review: &Review{Status: "findings"},
			correction: &CorrectionLoop{Round: 2, StopReason: "no confirmed findings"}, want: "corrected in 2 rounds"},
		{name: "limit reached", review: &Review{Status: "findings"},
			correction: &CorrectionLoop{Round: 2, StopReason: "round limit reached"}, want: "stopped: round limit reached"},
		{name: "incomplete standalone review", review: &Review{Status: "incomplete"}, want: "stopped: incomplete review"},
		{name: "incomplete panel with every finding refuted", review: incompletePanel, want: "stopped: incomplete review"},
		{name: "incomplete panel with every finding refuted stops corrections", review: incompletePanel,
			correction: &CorrectionLoop{StopReason: "incomplete review"}, want: "stopped: incomplete review"},
		{name: "incomplete review with findings", review: &Review{Status: "incomplete", Reason: "Missing test fixture", Findings: []ReviewFinding{{Message: "Return 42."}}},
			want: "incomplete with findings: not verified, not corrected (Missing test fixture)"},
		{name: "incomplete review with findings stops corrections", review: &Review{Status: "incomplete", Reason: "Missing test fixture", Findings: []ReviewFinding{{Message: "Return 42."}}},
			correction: &CorrectionLoop{StopReason: "incomplete review"}, want: "incomplete with findings: not verified, not corrected (Missing test fixture)"},
		{name: "canceled before review started", correction: &CorrectionLoop{StopReason: "canceled"}, want: "stopped: canceled"},
		{name: "pending review", review: &Review{Status: "pending"}},
		{name: "pending verification", status: "completed", review: &Review{
			Status: "pending", Reviewers: []ReviewerResult{{Status: "findings"}},
			Verification: &FindingVerification{Status: "pending"},
		}},
		{name: "correction in progress", review: &Review{Status: "findings"}, correction: &CorrectionLoop{Round: 1}},
		{name: "later round ends incomplete with findings", review: &Review{Status: "findings"}, correction: &CorrectionLoop{Round: 1, StopReason: "incomplete review"},
			loopEnd: &LoopEnd{Review: &Review{Status: "incomplete", Reason: "Missing test fixture", Findings: []ReviewFinding{{Message: "Return 42."}}}},
			want:    "incomplete with findings: not verified, not corrected (Missing test fixture)"},
		{name: "later round ends incomplete without findings", review: &Review{Status: "incomplete", Reason: "Stale", Findings: []ReviewFinding{{Message: "Old."}}},
			correction: &CorrectionLoop{Round: 1, StopReason: "incomplete review"}, loopEnd: &LoopEnd{Review: &Review{Status: "incomplete"}},
			want: "stopped: incomplete review"},
		{name: "check failed on the first request", check: &CheckRun{Status: "failed"}, correction: &CorrectionLoop{StopReason: "check failed"},
			want: "stopped: check failed, the review did not run"},
		{name: "unchanged code after a failed check", check: &CheckRun{Status: "failed"}, correction: &CorrectionLoop{StopReason: "unchanged code"},
			want: "stopped: unchanged code; the check failed, the review did not run"},
		{name: "writer unavailable after a failed check in a later round", review: &Review{Status: "findings"},
			correction: &CorrectionLoop{Round: 1, StopReason: "writer unavailable", Rounds: []CorrectionRound{{ReviewerRequestID: "reviewer"}, {}}},
			loopEnd:    &LoopEnd{Check: &CheckRun{Status: "failed"}},
			want:       "stopped: writer unavailable; the check failed, the review of the latest change did not run"},
		{name: "interrupted after a failed check", check: &CheckRun{Status: "failed"}, correction: &CorrectionLoop{StopReason: "interrupted"},
			want: "stopped: interrupted; the check failed, the review did not run"},
		{name: "ownership changed after a check that passed", check: &CheckRun{Status: "passed"}, correction: &CorrectionLoop{StopReason: "ownership changed"},
			want: "stopped: ownership changed"},
		{name: "reviewer", review: &Review{WriterRequestID: "original", Status: "clean"}},
		{name: "correction request", rootID: "original", correction: &CorrectionLoop{Round: 1, StopReason: "clean"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := RequestStatus{RequestWorkerStatus: RequestWorkerStatus{Role: tt.role}, Request: Request{
				Receipt: Receipt{RequestID: "requested"}, Status: tt.status, Reviewer: tt.reviewer, Review: tt.review,
				Correction: tt.correction, CorrectionRootID: tt.rootID, Check: tt.check, LoopEnd: tt.loopEnd,
			}}

			data, err := json.Marshal(status.CoordinatorResult(false))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}

			got, present := fields["review_outcome"]
			if tt.want == "" {
				if present {
					t.Fatalf("unexpected review_outcome = %s", got)
				}
				return
			}
			if string(got) != fmt.Sprintf("%q", tt.want) {
				t.Errorf("review_outcome = %s, want %q", got, tt.want)
			}
		})
	}
}

func TestCoordinatorResultSerializesCurrentFindingsOnceByDefault(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	findings := []ReviewFinding{{Message: strings.Repeat("x", 21_000)}}
	status := RequestStatus{Request: Request{
		Review: &Review{Status: "findings", Findings: findings},
	}}

	compact := status.CoordinatorResult(false)
	if !slices.Equal(compact.Review.Findings, findings) {
		t.Fatal("compaction changed current findings that exceed the metadata budget")
	}
}

func TestOpenCodeDollarFigureIsEstimatedAndTheStateBelongsToTheTokens(t *testing.T) {
	t.Parallel()
	usd := 1.97
	record := CostRecord{State: CostMeasured, Tokens: &TokenCounts{InputTokens: 10, OutputTokens: 2}, RuntimeCostUSD: &usd}
	got := record.summary()
	if !strings.Contains(got, "tokens (measured): ") || !strings.Contains(got, "$1.9700 estimated by OpenCode") || strings.Contains(got, "not measured") {
		t.Errorf("summary = %q", got)
	}
}

func TestBriefLineLeavesOutTheQuietReviewOutcomes(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"not requested", "no review"} {
		if line := (RunEntry{ReviewOutcome: outcome}).briefLine(); strings.Contains(line, outcome) {
			t.Errorf("brief line %q shows %q", line, outcome)
		}
	}
}
