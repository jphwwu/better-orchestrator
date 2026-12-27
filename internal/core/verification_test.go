package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const mixedFindings = withCoverage + `{"verdict":"findings","findings":[{"message":"Return 42.","file":"answer","line":1},{"message":"Remove the trailing newline.","file":"answer","line":1}]}`

func TestVerificationSendsOnlyConfirmedFindingsToWriter(t *testing.T) {
	t.Parallel()
	options := ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeOpenCode, Model: "test/reviewer"}, {Runtime: RuntimeCodex}}, VerifyFindings: profilePointer(true), CorrectionRounds: 1}
	f := startCorrectionWithOptions(t, options)
	f.turn(f.writer)
	f.reviewer.reply <- actionableVerdict
	f.wait(f.original.Review.ReviewerRequestID)
	f.writer.reply <- withCoverage + `{"verdict":"findings","findings":[{"message":"Remove the trailing newline.","file":"answer","line":1}]}`
	panel := f.wait(f.original.Review.Reviewers[1].RequestID)
	if panel.Correction.Round != 0 {
		t.Fatalf("writer received correction before verification: %+v", panel.Correction)
	}
	turn := f.turn(f.reviewer)
	v := panel.Review.Verification
	if v == nil || turn.Checkout == f.review.Checkout || turn.Checkout == f.checkout || turn.Descriptor.Role != worker.ReadOnly || turn.Descriptor.AskApprovals || turn.Descriptor.Model != "" {
		t.Fatalf("unexpected verifier: %+v in %s", v, turn.Checkout)
	}
	requireSnapshotOwner(t, f.Service, v.WorkerID, f.input.WorkerOwner.OwnerID, f.input.WorkerOwner.OwnerLabel)
	if _, err := os.Stat(filepath.Join(turn.Checkout, ".owned-by-"+v.WorkerID)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{f.input.Task, panel.Review.Revision.Changes, panel.Review.ReviewerRequestID, panel.RequestID, `"line":1`, `"file":"answer"`} {
		if !strings.Contains(turn.Task, want) {
			t.Errorf("missing %q in verifier task: %s", want, turn.Task)
		}
	}
	_, input, ok := strings.Cut(turn.Task, "\nFindings:\n")
	var findings []struct {
		ID string
	}
	if !ok || json.Unmarshal([]byte(input), &findings) != nil || len(findings) != 2 || findings[0].ID == findings[1].ID {
		t.Fatalf("missing finding IDs in verifier task: %s", turn.Task)
	}
	f.reviewer.reply <- `{"findings":[{"id":"` + findings[1].ID + `","status":"refuted","reason":"There is no newline."},{"id":"` + findings[0].ID + `","status":"confirmed","reason":"The file contains 41."}]}`
	fix := f.turn(f.writer)
	if !strings.Contains(fix.Task, "Return 42.") || strings.Contains(fix.Task, "newline") {
		t.Fatalf("unexpected correction task: %s", fix.Task)
	}
	result := f.wait(panel.RequestID)
	for _, want := range []string{"confirmed", "refuted", "There is no newline.", "The file contains 41."} {
		if !strings.Contains(result.Reply, want) {
			t.Errorf("missing %q in review: %s", want, result.Reply)
		}
	}

	f.edit("42")
	f.writer.reply <- "Corrected the answer."
	next := f.wait(result.Correction.current().WriterRequestID)
	f.turn(f.reviewer)
	f.turn(f.writer)
	f.reviewer.reply <- actionableVerdict
	f.writer.reply <- coveredClean
	for _, member := range next.Review.Reviewers {
		f.wait(member.RequestID)
	}
	read := f.turn(f.reviewer)
	if !strings.Contains(read.Task, f.input.Task) || strings.Contains(read.Task, "Correct the following independent review findings") {
		t.Fatalf("verifier lost original task: %s", read.Task)
	}
	panel = f.wait(next.RequestID)
	f.reviewer.reply <- singleDecision(panel.Review.Findings[0].ID, "refuted")
	final := f.wait(panel.Review.Verification.RequestID)
	if final.Review.Status != "clean after verification" || final.Correction.StopReason != "no confirmed findings" || len(final.Review.Findings) != 1 {
		t.Fatalf("all findings refuted: %s, %+v", final.Reply, final.Correction)
	}
	restored := restartService(t, copyReviewRecords(t, f.stateDir))
	after, err := restored.Status(final.RequestID)
	if err != nil || after.Review.Status != final.Review.Status || after.Review.Findings[0].Verification != "refuted" {
		t.Fatalf("restored verification: %+v, %v", after.Review, err)
	}
}

func singleDecision(id, status string) string {
	return fmt.Sprintf(`{"findings":[{"id":%q,"status":%q,"reason":"Checked the captured answer."}]}`, id, status)
}

func TestInvalidVerifierSettingsRejectAdmission(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	s.backends.Register(worker.OpenCode, reviewRuntime().withOpenCodeModelChecks())
	repository := initStartupTestRepository(t)
	for _, options := range []ReviewerOptions{
		{VerifyFindings: profilePointer(true)},
		{Runtime: RuntimeCodex, Verifier: &VerifierSpec{Runtime: RuntimeCodex}},
		{Runtime: RuntimeCodex, VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{}},
		{Runtime: RuntimeCodex, VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{Runtime: "none"}},
		{Runtime: RuntimeCodex, VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{Runtime: RuntimeClaudeCode, Model: "custom"}},
		{Runtime: RuntimeCodex, VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{Runtime: RuntimeCodex, Effort: "unknown"}},
		{Runtime: RuntimeCodex, VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{Runtime: RuntimeOpenCode, Model: "local/unknown"}},
	} {
		if _, err := s.Start(StartInput{Repository: repository, Role: writing, Task: "Write", Reviewer: options}); err == nil || len(s.List().Workers) != 0 {
			t.Fatalf("scheduled invalid verifier: %+v, %v", options, err)
		}
	}
}

func TestWriterEditDuringVerificationMakesVerdictStale(t *testing.T) {
	t.Parallel()
	f := startCorrectionWithOptions(t, ReviewerOptions{Runtime: RuntimeOpenCode, VerifyFindings: profilePointer(true), CorrectionRounds: 1})
	f.edit("42")
	f.reviewer.reply <- actionableVerdict
	panel := f.wait(f.original.Review.ReviewerRequestID)
	turn := f.turn(f.reviewer)
	f.edit("43")
	if data, err := os.ReadFile(filepath.Join(turn.Checkout, "untracked-1")); err != nil || string(data) != "41" {
		t.Fatalf("verifier saw %q, %v", data, err)
	}
	f.reviewer.reply <- singleDecision(panel.Review.Findings[0].ID, "refuted")
	result := f.wait(panel.Review.Verification.RequestID)
	changes := inspectChanges(t, f.Service, f.original.RequestID, false)
	if result.Review.Status != "clean after verification" || result.Correction.StopReason != "stale or unverified review" || changes.ReviewMatch != "stale" {
		t.Fatalf("changed checkout: %s, %s, %+v", changes.ReviewMatch, result.Reply, result.Correction)
	}
}

func TestManualReviewVerifiesFindingsAndKeepsThemInHistory(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 0)
	useCodexCatalog(f.Service, func(context.Context) ([]CatalogModel, error) {
		return []CatalogModel{
			{Model: "gpt-6.2-astra"}, {Model: "gpt-6.3-astra"},
			{Model: "gpt-6.2-judge"}, {Model: "gpt-6.3-judge", Efforts: []string{"high"}},
		}, nil
	})
	f.reviewer.reply <- coveredClean
	f.wait(f.original.Review.ReviewerRequestID)
	options := ReviewerOptions{Runtime: RuntimeCodex, Model: "astra", VerifyFindings: profilePointer(true),
		Verifier: &VerifierSpec{Runtime: RuntimeCodex, Model: "judge", Effort: "high"}}
	input := ReviewRequestInput{RequestID: f.original.RequestID, Reviewer: options, WorkerOwner: WorkerOwner{OwnerID: "different-owner"}}
	first, err := f.StartIndependentReview(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	review := f.turn(f.writer)
	if review.Descriptor.Model != "gpt-6.3-astra" {
		t.Fatalf("reviewer settings: %+v", review.Descriptor)
	}
	f.writer.reply <- actionableVerdict
	panel := f.wait(first.RequestID)
	verify := f.turn(f.writer)
	requireSnapshotOwner(t, f.Service, f.original.WorkerID, f.input.WorkerOwner.OwnerID, f.input.WorkerOwner.OwnerLabel)
	if verify.Descriptor.Model != "gpt-6.3-judge" || verify.Descriptor.Effort != "high" {
		t.Fatalf("verifier settings: %+v", verify.Descriptor)
	}
	if _, err := f.StartIndependentReview(t.Context(), input); err == nil {
		t.Fatal("replaced a review during verification")
	}
	f.writer.reply <- "```json\n" + singleDecision(panel.Review.Findings[0].ID, "confirmed") + "\n```"
	v := f.wait(panel.Review.Verification.RequestID)
	if v.Correction != nil || v.Review.Findings[0].Verification != "confirmed" || v.Review.Findings[0].VerificationReason == "" {
		t.Fatalf("manual verification: %+v", v)
	}
	if _, err := f.StartIndependentReview(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	result := f.wait(f.original.RequestID)
	if len(result.ReviewHistory) != 2 || result.ReviewHistory[1].Findings[0].Verification != "confirmed" || f.wait(v.RequestID).Review.Status != "findings" {
		t.Fatalf("lost historical verification: %+v", result.ReviewHistory)
	}
}

func TestIncompleteVerificationFallsBackToAllFindings(t *testing.T) {
	for _, failure := range []string{"startup", "timeout", "malformed", "missing", "unknown", "duplicate", "multiline"} {
		t.Run(failure, func(t *testing.T) {
			spec := &VerifierSpec{Runtime: RuntimeOpenCode}
			if failure == "startup" {
				spec.Runtime = RuntimeClaudeCode
			}
			f := startCorrectionWithOptions(t, ReviewerOptions{Runtime: RuntimeOpenCode, VerifyFindings: profilePointer(true), Verifier: spec, CorrectionRounds: 1})
			if failure == "timeout" {
				f.mu.Lock()
				f.reviewTimeout = time.Second
				f.mu.Unlock()
			}
			if failure == "startup" {
				f.backends.Register(worker.ClaudeCode, startupTestBackend{err: errors.New("verifier unavailable")})
			}
			f.reviewer.reply <- mixedFindings
			panel := f.wait(f.original.Review.ReviewerRequestID)
			if failure != "startup" {
				f.turn(f.reviewer)
			}
			findings := panel.Review.Findings
			first := fmt.Sprintf(`{"id":%q,"status":"refuted","reason":"Checked."}`, findings[0].ID)
			second := strings.Replace(first, findings[0].ID, findings[1].ID, 1)
			switch failure {
			case "malformed":
				f.reviewer.reply <- "Not JSON"
			case "missing":
				f.reviewer.reply <- `{"findings":[` + first + `]}`
			case "unknown":
				f.reviewer.reply <- `{"findings":[` + first + "," + second + "," + strings.Replace(first, findings[0].ID, "other", 1) + `]}`
			case "duplicate":
				f.reviewer.reply <- `{"findings":[` + first + "," + second + "," + first + `]}`
			case "multiline":
				f.reviewer.reply <- `{"findings":[` + first + "," + strings.Replace(second, "Checked.", `Two\nlines`, 1) + `]}`
			}
			outcome := f.wait(panel.Review.Verification.RequestID)
			v := outcome.Review.Verification
			if outcome.Review.Status != "findings" || v.Status != "incomplete" || v.Reason == "" || outcome.Review.Findings[0].Verification != "" {
				t.Fatalf("partial verdict escaped: %+v, %+v", outcome.Review.Findings, v)
			}
			if failure == "timeout" && !strings.Contains(v.Reason, "timed out") {
				t.Fatalf("timeout reason: %s", v.Reason)
			}
			fix := f.turn(f.writer)
			for _, finding := range findings {
				if !strings.Contains(fix.Task, finding.Message) {
					t.Errorf("missing finding in fallback: %s", fix.Task)
				}
			}
		})
	}
}

func TestCancelingVerifierSendsAllFindingsToWriter(t *testing.T) {
	t.Parallel()
	f := startCorrectionWithOptions(t, ReviewerOptions{Runtime: RuntimeOpenCode, VerifyFindings: profilePointer(true), CorrectionRounds: 1})
	f.reviewer.reply <- mixedFindings
	v := f.wait(f.original.Review.ReviewerRequestID).Review.Verification
	f.turn(f.reviewer)
	if _, err := f.Cancel(v.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	result := f.wait(v.RequestID)
	if result.Review.Status != "findings" || result.Review.Verification.Status != "incomplete" || result.Correction.Round != 1 {
		t.Fatalf("canceled verification: %+v, %+v", result.Review, result.Correction)
	}
	fix := f.turn(f.writer)
	if !strings.Contains(fix.Task, "Return 42.") || !strings.Contains(fix.Task, "trailing newline") {
		t.Fatalf("incomplete verification dropped a finding: %s", fix.Task)
	}
}

func TestRestartDuringVerificationKeepsFindingsAndStopsCorrection(t *testing.T) {
	t.Parallel()
	f := startCorrectionWithOptions(t, ReviewerOptions{Runtime: RuntimeOpenCode, VerifyFindings: profilePointer(true), CorrectionRounds: 1})
	f.reviewer.reply <- actionableVerdict
	v := f.wait(f.original.Review.ReviewerRequestID).Review.Verification
	f.turn(f.reviewer)
	dir := copyReviewRecords(t, f.stateDir)
	snapshot := filepath.Join(dir, ".review-"+v.WorkerID)
	if err := os.Mkdir(snapshot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, ".owned-by-"+v.WorkerID), nil, 0600); err != nil {
		t.Fatal(err)
	}

	restored := restartService(t, dir)
	result, err := restored.Status(v.RequestID)
	if err != nil || result.Status != interrupted || result.Review.Status != "findings" || result.Review.Verification.Status != "incomplete" ||
		result.Correction.StopReason != interrupted || !result.WorkerClosed || len(result.Review.Findings) != 1 {
		t.Fatalf("recovered verification: %+v, %+v, %v", result.Review, result.Correction, err)
	}
	if _, err := os.Stat(snapshot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verifier snapshot after restart: %v", err)
	}
}

func TestRecoveredVerifierHasAStableCloseTime(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		closedAt time.Time
	}{
		{name: "missing close time"},
		{name: "existing close time", closedAt: time.Unix(100, 0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writerTree := t.TempDir()
			link := &Review{
				WriterRequestID: "request_write", Status: reviewPending,
				Reviewers:    []ReviewerResult{{RequestID: "request_review", Status: reviewFindings}},
				Verification: &FindingVerification{RequestID: "request_verify", WorkerID: "worker_verify", Status: reviewPending},
			}
			writer := Worker{ID: "worker_write", Role: writing, Worktree: &Worktree{Path: writerTree}}
			parent := Request{Receipt: Receipt{RequestID: link.WriterRequestID, WorkerID: writer.ID}, Status: completed, Review: link}
			verifier := Worker{ID: link.Verification.WorkerID, Role: readOnly, ReviewOf: parent.RequestID,
				Repository: writerTree, Closed: !test.closedAt.IsZero(), ClosedAt: test.closedAt}
			child := Request{Receipt: Receipt{RequestID: link.Verification.RequestID, WorkerID: verifier.ID}, Status: working, Review: link}
			writeArchiveFixture(t, filepath.Join(dir, parent.RequestID+".json"), historyRecord{Worker: writer, Request: parent})
			writeArchiveFixture(t, filepath.Join(dir, child.RequestID+".json"), historyRecord{Worker: verifier, Request: child})

			snapshot := filepath.Join(dir, ".review-"+verifier.ID)
			if err := os.Mkdir(snapshot, 0700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(snapshot, ".owned-by-"+verifier.ID)
			if err := os.WriteFile(marker, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if problems, err := CheckHistory(dir); err != nil || len(problems) != 0 {
				t.Fatalf("check = %v, %v", problems, err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("check removed verifier snapshot: %v", err)
			}

			closed := restartService(t, dir).ListClosedWorkers("", true, "").Workers
			if len(closed) != 1 || closed[0].ID != verifier.ID || closed[0].ClosedAt.IsZero() {
				t.Fatalf("closed list = %+v, want the recovered verifier with a close time", closed)
			}
			if !test.closedAt.IsZero() && !closed[0].ClosedAt.Equal(test.closedAt) {
				t.Fatalf("close time = %s, want the original time %s", closed[0].ClosedAt, test.closedAt)
			}
			again := restartService(t, dir).ListClosedWorkers("", true, "").Workers
			if len(again) != 1 || !again[0].ClosedAt.Equal(closed[0].ClosedAt) {
				t.Fatalf("closed list after another restart = %+v, want the original close time %s", again, closed[0].ClosedAt)
			}
		})
	}
}

func TestRefutingAllFindingsCannotClearAnIncompletePanel(t *testing.T) {
	t.Parallel()
	f := startCorrectionWithOptions(t, ReviewerOptions{
		Reviewers:      []ReviewerSpec{{Runtime: RuntimeOpenCode}, {Runtime: RuntimeCodex}},
		VerifyFindings: profilePointer(true), CorrectionRounds: 1,
	})
	f.turn(f.writer)
	f.reviewer.reply <- actionableVerdict
	f.wait(f.original.Review.ReviewerRequestID)
	f.writer.reply <- `{"verdict":"incomplete","reason":"Missing test fixture."}`
	panel := f.wait(f.original.Review.Reviewers[1].RequestID)
	f.turn(f.reviewer)
	f.reviewer.reply <- singleDecision(panel.Review.Findings[0].ID, "refuted")
	result := f.wait(panel.Review.Verification.RequestID)
	if result.Review.Status != "findings" || result.Correction.StopReason != "incomplete review" || result.Correction.Round != 0 ||
		result.Review.Reviewers[0].Findings[0].Verification != "refuted" || result.Review.Reviewers[1].Reason != "Missing test fixture." {
		t.Fatalf("panel after verification: %s, correction %+v", result.Reply, result.Correction)
	}
}
