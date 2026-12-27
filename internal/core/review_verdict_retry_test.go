package core

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// liveReviewRuntime answers each turn of a reviewer in a session that stays
// open, as a real runtime does, and reports credits per turn.
type liveReviewRuntime struct{ scriptedReviewRuntime }

func (r liveReviewRuntime) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	_, reply, err := r.scriptedReviewRuntime.Run(nil, req)
	tokens := worker.TokenCounts{InputTokens: 10, TotalTokens: 10}
	req.ObserveRequestUsage(worker.RequestUsage{HasTokens: true, Tokens: tokens, Final: true})
	amount := int64(worker.NanoAIUPerCredit)
	credits := worker.Credits{NanoAIU: &amount, State: worker.CreditsExact, Measured: true}
	if err := req.RecordCopilotCredits("session", worker.SessionCredits{}, worker.RequestUsage{Credits: &credits}); err != nil {
		return shutdownSession{reusable: true}, "", err
	}
	if req.Cancel.Err() != nil {
		return shutdownSession{reusable: true}, "", nil
	}
	return shutdownSession{reusable: true}, reply, err
}

// endedReviewRuntime ends its session with the turn.
type endedReviewRuntime struct{ liveReviewRuntime }

func (r endedReviewRuntime) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	_, reply, err := r.liveReviewRuntime.Run(session, req)
	return shutdownSession{}, reply, err
}

func TestReviewerWhoseSessionEndedIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer, reviewer := reviewRuntime(), endedReviewRuntime{liveReviewRuntime{reviewRuntime()}}
	s.backends.Register(worker.Codex, writer)
	s.backends.Register(worker.ClaudeCode, reviewer)
	receipt, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Write source.",
		Reviewer: ReviewerOptions{Runtime: RuntimeClaudeCode}})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, waitScriptedTurn(t, writer).Checkout, "new.go", "package fixture\n")
	writer.reply <- "done"
	first := waitScriptedTurn(t, reviewer.scriptedReviewRuntime)
	reviewer.reply <- "Looks good to me."
	member, _ := reviewerOf(t, s, receipt, first)
	if member.Status != reviewIncomplete || !slices.Equal(member.MalformedReplies, []string{"Looks good to me."}) {
		t.Fatalf("reviewer = %+v; want an incomplete review with its reply", member)
	}
}

// startMalformedReview runs a writer and hands its reviewer's first turn a
// reply without a verdict. It returns the request of the second turn.
func startMalformedReview(t *testing.T, prose string) (*Service, liveReviewRuntime, Receipt, worker.Request) {
	t.Helper()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer, reviewer := reviewRuntime(), liveReviewRuntime{reviewRuntime()}
	s.backends.Register(worker.Codex, writer)
	s.backends.Register(worker.ClaudeCode, reviewer)
	receipt, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Write source.",
		Reviewer: ReviewerOptions{Runtime: RuntimeClaudeCode}})
	if err != nil {
		t.Fatal(err)
	}
	write := waitScriptedTurn(t, writer)
	writeTestFile(t, write.Checkout, "new.go", "package fixture\n")
	writer.reply <- "done"
	first := waitScriptedTurn(t, reviewer.scriptedReviewRuntime)
	reviewer.reply <- prose
	second := waitScriptedTurn(t, reviewer.scriptedReviewRuntime)
	if second.RequestID != first.RequestID || !strings.HasSuffix(second.Task, first.Task) || !strings.Contains(second.Task, "exactly one JSON object") {
		t.Fatalf("second turn = %s %q; want the same request asked for the verdict, with its task", second.RequestID, second.Task)
	}
	return s, reviewer, receipt, second
}

func reviewerOf(t *testing.T, s *Service, receipt Receipt, second worker.Request) (ReviewerResult, Request) {
	t.Helper()
	child, err := s.Wait(t.Context(), second.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(receipt.RequestID)
	if err != nil || len(status.Review.Reviewers) != 1 {
		t.Fatalf("writer's review = %+v, %v", status.Review, err)
	}
	return status.Review.Reviewers[0], child
}

func TestReviewerThatWritesProseIsAskedOnceForItsVerdict(t *testing.T) {
	t.Parallel()
	s, reviewer, receipt, second := startMalformedReview(t, "Looks good to me.")
	reviewer.reply <- withCoverage + `{"verdict":"findings","findings":[{"file":"new.go","line":1,"message":"broken"}]}`
	member, child := reviewerOf(t, s, receipt, second)
	if member.Status != reviewFindings || len(member.Findings) != 1 || len(member.MalformedReplies) != 0 {
		t.Fatalf("reviewer = %+v; want the verdict of the second turn", member)
	}
	if child.Cost == nil || child.Cost.Tokens == nil || child.Cost.Tokens.InputTokens != 20 ||
		child.Cost.Credits == nil || *child.Cost.Credits.NanoAIU != 2*worker.NanoAIUPerCredit {
		t.Errorf("cost = %+v; want both turns", child.Cost)
	}
}

func TestReviewerThatStaysMalformedKeepsBothReplies(t *testing.T) {
	t.Parallel()
	s, reviewer, receipt, second := startMalformedReview(t, "Looks good to me.")
	reviewer.reply <- strings.Repeat("ä", malformedReplyLimit)
	member, child := reviewerOf(t, s, receipt, second)
	if member.Status != reviewIncomplete || !isMalformedVerdict(member.Reason) || len(member.MalformedReplies) != 2 ||
		member.MalformedReplies[0] != "Looks good to me." || len(member.MalformedReplies[1]) > malformedReplyLimit+len("\n[cut]") {
		t.Fatalf("reviewer = %q, %q", member.Reason, member.MalformedReplies)
	}
	if !strings.Contains(child.Reply, "The reviewer wrote:\nLooks good to me.") {
		t.Errorf("report = %.300q; want the reviewer's text", child.Reply)
	}
	restored := newStartupTestService(t, s.stateDir, startupTestBackend{})
	status, err := restored.Status(receipt.RequestID)
	if err != nil || !slices.Equal(status.Review.Reviewers[0].MalformedReplies, member.MalformedReplies) {
		t.Errorf("after a restart = %+v, %v", status.Review, err)
	}
}

func TestReviewerThatFailsOrIsCanceledWhenAskedAgainKeepsItsFirstReply(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*testing.T, *Service, liveReviewRuntime, string){
		"failed": func(_ *testing.T, _ *Service, r liveReviewRuntime, _ string) {
			r.failure <- errors.New("the runtime ended")
		},
		"canceled": func(t *testing.T, s *Service, _ liveReviewRuntime, workerID string) {
			if _, err := s.Cancel(workerID, CancelOptions{}); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, reviewer, receipt, second := startMalformedReview(t, "Looks good to me.")
			end(t, s, reviewer, second.WorkerID)
			member, child := reviewerOf(t, s, receipt, second)
			if child.Status != name || member.Status != reviewIncomplete || !slices.Equal(member.MalformedReplies, []string{"Looks good to me."}) {
				t.Fatalf("child %s, reviewer = %+v; want the first reply kept", child.Status, member)
			}
		})
	}
}

func TestVerifierThatStaysMalformedKeepsBothReplies(t *testing.T) {
	t.Parallel()
	review := Review{Status: reviewPending, Findings: []ReviewFinding{{ID: "one", Message: "broken"}},
		Verification: &FindingVerification{RequestID: "verifier", Status: reviewPending}}
	request := Request{Status: completed, Reply: "Still prose.", Review: &review}
	request.RequestID = "verifier"
	if !request.lacksVerdict("Confirmed, I think.") || request.lacksVerdict(`{"findings":[{"id":"one","status":"confirmed","reason":"yes"}]}`) {
		t.Fatal("the verifier's decisions are not told from prose")
	}
	request.recordReviewerOutcome(Worker{}, t.Context(), "Confirmed, I think.")
	if v := request.Review.Verification; v.Status != reviewIncomplete || !slices.Equal(v.MalformedReplies, []string{"Confirmed, I think.", "Still prose."}) {
		t.Fatalf("verification = %+v; want both replies", v)
	}
}
