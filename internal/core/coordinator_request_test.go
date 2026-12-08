package core

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCoordinatorResultShortensOversizedErrorBeforeDroppingReviewHistory(t *testing.T) {
	message := "Worker startup failed.\n" + strings.Repeat("<&\x00é😀", 5_000)
	status := RequestStatus{Request: Request{
		Status:        failed,
		Error:         message,
		ReviewHistory: []Review{{Status: "findings", Findings: []ReviewFinding{{Message: "Prior finding"}}}},
	}}

	compact := status.CoordinatorResult(false)
	if !compact.DetailsOmitted || compact.metadataSize() >= 20_000 {
		t.Fatalf("compact metadata is %d bytes, details_omitted = %t", compact.metadataSize(), compact.DetailsOmitted)
	}
	if !strings.HasPrefix(compact.Error, "Worker startup failed.") ||
		!strings.HasPrefix(message, compact.Error) || !utf8.ValidString(compact.Error) {
		t.Fatal("compact error lost the beginning of the original diagnostic")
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
