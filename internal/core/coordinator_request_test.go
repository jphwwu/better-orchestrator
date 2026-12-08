package core

import (
	"strings"
	"testing"
)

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
