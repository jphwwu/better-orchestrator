package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"
)

const correctionNoConfirmedFindings = "no confirmed findings"

// correctionCommitNote asks the writer for a commit of its own, so the log
// does not show the first commit's message twice.
const correctionCommitNote = "If you commit, make the commit of this correction its own commit: its message says that it fixes %s, " +
	"follows your commit message convention (see your instructions; the ticket key is in the original task), and does not repeat the message of an earlier commit. "

// DefaultCorrectionHold gives the coordinating agent time to dismiss findings
// that a later instruction made obsolete before the writer receives them.
const DefaultCorrectionHold = 60 * time.Second

// Zero is the Go default for manual follow-up. At the input boundary a
// supplied round limit must be a positive integer.
type RoundLimit int

func (limit *RoundLimit) UnmarshalJSON(data []byte) error {
	var value int
	if err := json.Unmarshal(data, &value); err != nil || value < 1 {
		return errors.New("correction rounds must be a positive integer")
	}
	*limit = RoundLimit(value)
	return nil
}

// The original writing request owns the durable record. Round zero is its
// initial review. Later requests carry only its ID on disk.
type CorrectionLoop struct {
	Round      int               `json:"round"`
	Limit      RoundLimit        `json:"limit"`
	Rounds     []CorrectionRound `json:"rounds"`
	StopReason string            `json:"stop_reason,omitempty"`
	// StartsAt is set while a correction waits so findings can be dismissed.
	StartsAt time.Time `json:"starts_at,omitzero"`
}

type CorrectionRound struct {
	WriterRequestID   string `json:"writer_request_id"`
	ReviewerRequestID string `json:"reviewer_request_id,omitempty"`
	// Evidence and the writer's account of skipped tests are filled on read.
	Test       *TestEvidence `json:"test,omitempty"`
	TestReport string        `json:"test_report,omitempty"`
}

// HoldNotice tells the coordinating agent when a held correction starts.
func (loop CorrectionLoop) HoldNotice() string {
	return "Correction starts at " + loop.StartsAt.Local().Format("15:04:05") + "; dismiss findings before then that later instructions made obsolete."
}

func (loop *CorrectionLoop) current() *CorrectionRound { return &loop.Rounds[loop.Round] }

func (loop *CorrectionLoop) snapshot() *CorrectionLoop {
	if loop == nil {
		return nil
	}
	copy := *loop
	copy.Rounds = slices.Clone(loop.Rounds)
	return &copy
}

func (r *Request) enableCorrection(options ReviewerOptions) {
	r.Correction = &CorrectionLoop{Limit: options.CorrectionRounds, Rounds: []CorrectionRound{{WriterRequestID: r.RequestID}}}
	r.Reviewer = options.snapshot()
}

func (s *Service) correctionRootLocked(r Request) *requestRun {
	if r.Correction != nil {
		return s.requests[r.RequestID]
	}
	return s.requests[r.CorrectionRootID]
}

func (s *Service) activeCorrectionLocked(r Request) *requestRun {
	root := s.correctionRootLocked(r)
	if root == nil {
		return nil
	}
	// A newly requested review can propose a loop on the existing writer
	// request before the panel and loop are saved together.
	loop := r.Correction
	if loop == nil {
		loop = root.request.Correction
	}
	if loop == nil || loop.StopReason != "" {
		return nil
	}
	step := loop.current()
	if step.WriterRequestID == r.RequestID || step.ReviewerRequestID == r.RequestID {
		return root
	}
	if r.Review != nil && r.Review.WriterRequestID == step.WriterRequestID {
		return root
	}
	return nil
}

// Results on every linked receipt include the current loop, even if a writer
// reply was already delivered before its independent review finished.
func (s *Service) resultLocked(r Request) Request {
	result := r.snapshot()
	result.messages = r.workerMessages()
	result.thinking = nil
	result.Cost, result.CostTotal = costView(r.Cost), s.costTotalLocked(r.RequestID)
	if r.Review != nil && r.RequestID != r.Review.WriterRequestID {
		result.Review = s.reviewPanelLocked(r).snapshot()
		if r.finished() {
			result.Reply = s.reviewReplyLocked(result)
		}
	}
	result.Correction = s.correctionResultLocked(r)
	result.LoopEnd = s.loopEndLocked(r)
	return result
}

// LoopEnd is the check and the review panel of the round that ended a
// correction loop. For a round after the first they sit on the correction
// request that carried the round, not on the root request.
type LoopEnd struct {
	Check  *CheckRun `json:"check,omitempty"`
	Review *Review   `json:"review,omitempty"`
}

func (e *LoopEnd) snapshot() *LoopEnd {
	if e == nil {
		return nil
	}
	return &LoopEnd{Check: e.Check.snapshot(), Review: e.Review.snapshot()}
}

// loopEndLocked is the end of the stopped loop of the root request r, when
// the loop ran past its first round.
func (s *Service) loopEndLocked(r Request) *LoopEnd {
	loop := r.Correction
	if loop == nil || loop.StopReason == "" || loop.Round == 0 || loop.Round >= len(loop.Rounds) {
		return nil
	}
	writer := s.requests[loop.Rounds[loop.Round].WriterRequestID]
	if writer == nil {
		return nil
	}
	return (&LoopEnd{Check: writer.request.Check, Review: writer.request.Review}).snapshot()
}

func (s *Service) correctionResultLocked(r Request) *CorrectionLoop {
	root := s.correctionRootLocked(r)
	if root == nil || root.request.Correction == nil {
		return nil
	}
	loop := root.request.Correction.snapshot()
	for i := 1; i < len(loop.Rounds); i++ {
		step := &loop.Rounds[i]
		writer := s.requests[step.WriterRequestID]
		if writer == nil || !writer.request.finished() {
			continue
		}
		step.Test = writer.request.LatestTest()
		step.TestReport = correctionTestReport(writer.request)
	}
	return loop
}

// Keep test limitations visible even in CLI wait --reply, which strips all
// structured fields and prints just the independent reviewer's reply.
func (s *Service) reviewReplyLocked(child Request) string {
	report := child.Review.Report()
	if root := s.activeCorrectionLocked(child); root != nil && !root.request.Correction.StartsAt.IsZero() {
		report += "\n\n" + root.request.Correction.HoldNotice()
	}
	if child.CorrectionRootID == "" || child.CorrectionRootID == child.Review.WriterRequestID {
		return report
	}
	writer := s.requests[child.Review.WriterRequestID]
	if writer == nil {
		return report
	}

	evidence := "No observed test in this correction."
	if test := writer.request.LatestTest(); test != nil {
		evidence = fmt.Sprintf("%s · %s (%s at writer finish)", test.Command, test.Result, test.MatchRevision(writer.request.FinishedRevision))
	}
	return report + "\n\nCorrection test evidence · " + evidence + "\nWriter test report · " + correctionTestReport(writer.request)
}

func correctionTestReport(r Request) string {
	// Keep an unstructured reply visible if the writer didn't use the requested
	// format. Its account is separate from tests actually observed by the service.
	if _, limitations, found := strings.Cut(r.Reply, "Test limitations:"); found {
		return "Test limitations:" + limitations
	}
	if r.Reply != "" {
		return r.Reply
	}
	return "No test report from the writer."
}

// A stop must prevent dispatch even when the save fails. In particular a
// hold timer may still fire after the user canceled the loop.
func (s *Service) stopCorrectionLocked(root *requestRun, reason string) error {
	if root == nil || root.request.Correction.StopReason != "" {
		return nil
	}
	root.request.Correction.StopReason = reason
	root.request.Correction.StartsAt = time.Time{}
	if err := s.checkpoint(&root.request); err != nil {
		log.Printf("record stopped correction loop: %v", err)
		return err
	}
	return nil
}

// Called with the reviewer's persisted outcome and a live revision captured
// outside the service mutex. Recheck at dispatch before the writer sees it.
func (s *Service) advanceCorrectionLocked(child Request, current RequestRevision) {
	root := s.activeCorrectionLocked(child)
	if root == nil {
		return
	}
	writer, err := s.workerLocked(root.request.WorkerID)
	if err != nil {
		s.stopCorrectionLocked(root, err.Error())
		return
	}

	review := s.reviewPanelLocked(child)
	loop := root.request.Correction
	var reason string
	switch {
	case s.context.Err() != nil:
		reason = interrupted
	case len(review.Reviewers) == 1 && !review.verifies(child.RequestID) && child.Status != completed:
		reason = child.Status
	case writer.worker.Closed || writer.worker.WorktreeRemoved || writer.worker.Worktree == nil || s.removing[writer.worker.Worktree.Path]:
		reason = "writer unavailable"
	case writer.worker.OwnerID != root.correctionOwner:
		reason = "ownership changed"
	case writer.worker.LatestRequestID != review.WriterRequestID || writer.active != nil || len(writer.queue) > 0:
		reason = "intervening request"
	case !review.hasVerdict():
		reason = "incomplete review"
	case review.MatchRevision(current) != "verified":
		reason = "stale or unverified review"
	case review.Status == reviewClean:
		reason = reviewClean
	case review.Status == cleanAfterVerification:
		reason = correctionNoConfirmedFindings
	case review.allFindingsRefuted():
		reason = "incomplete review"
	case len(review.correctableFindings()) == 0:
		reason = correctionDismissed
	case loop.Round >= int(loop.Limit):
		reason = "round limit reached"
	}
	if reason != "" {
		s.stopCorrectionLocked(root, reason)
		return
	}
	if s.holdCorrectionLocked(root, writer, review, child.RequestID) {
		return
	}

	loop.StartsAt = time.Time{}
	if err := s.startCorrectionLocked(root, writer, review); err != nil {
		s.stopCorrectionLocked(root, "correction failed: "+err.Error())
	}
}

// holdCorrectionLocked delays a correction whose reviewed change carries later
// instructions, the case where a finding can contradict a changed requirement.
// It reports whether it started the hold. When the hold ends, the correction
// takes the usual path again, with every check repeated.
func (s *Service) holdCorrectionLocked(root *requestRun, writer *workerRun, review *Review, childID string) bool {
	loop := root.request.Correction
	reviewed := s.requests[review.WriterRequestID]
	if !loop.StartsAt.IsZero() || s.correctionHold <= 0 || reviewed == nil {
		return false
	}
	if _, later := s.reviewTaskLocked(writer.worker, reviewed.request); !later {
		return false
	}

	next := root.request
	next.Correction = loop.snapshot()
	next.Correction.StartsAt = s.currentTime().Add(s.correctionHold)
	if err := s.saveRequest(&root.request, next); err != nil {
		s.stopCorrectionLocked(root, "could not record the correction hold: "+err.Error())
		return true
	}
	s.afterFunc(s.correctionHold, func() { s.resumeHeldCorrection(childID) })
	return true
}

// resumeHeldCorrection inspects the checkout outside the service mutex, like
// a finishing review, then rechecks the loop before sending the correction.
func (s *Service) resumeHeldCorrection(childID string) {
	s.mu.Lock()
	child := s.requests[childID]
	s.mu.Unlock()
	if child == nil {
		return
	}

	current := s.reviewCheckout(child)
	s.mu.Lock()
	defer s.mu.Unlock()
	root := s.activeCorrectionLocked(child.request)
	if root == nil || root.request.Correction.StartsAt.IsZero() {
		return
	}
	s.advanceCorrectionLocked(child.request, current)
}

func (s *Service) startCorrectionLocked(root *requestRun, writer *workerRun, review *Review) error {
	findings, err := json.Marshal(review.correctableFindings())
	if err != nil {
		return err
	}
	originalTask := root.request.Task
	if reviewed := s.requests[review.WriterRequestID]; reviewed != nil {
		originalTask, _ = s.reviewTaskLocked(writer.worker, reviewed.request)
	}
	task := "Correct the following independent review findings for the original task. Rerun relevant tests. " +
		fmt.Sprintf(correctionCommitNote, "review findings") +
		"Report skipped or blocked tests and the reason on a line beginning with \"Test limitations:\" (or say none).\n\nOriginal task:\n" + originalTask + "\n\nFindings:\n" + string(findings)
	return s.dispatchCorrectionLocked(root, writer, task)
}

// dispatchCorrectionLocked sends task to the writer as the next round of the
// loop, after a review's findings or a failed check.
func (s *Service) dispatchCorrectionLocked(root *requestRun, writer *workerRun, task string) error {
	request := s.newRequest(writer.worker, task, Coordinator, submission{}, ReviewerOptions{})
	request.request.CorrectionRootID = root.request.RequestID
	request.request.Reviewer = root.request.Reviewer

	// Reserve this round before the writer can receive it. Recovery stops all
	// unfinished loops and never replays an uncertain admission.
	loop := root.request.Correction
	loop.Rounds = append(loop.Rounds, CorrectionRound{WriterRequestID: request.request.RequestID})
	loop.Round++
	err := s.checkpoint(&root.request)
	if err == nil {
		_, err = s.acceptLocked(writer, writer.worker, request, deliveryPlan{})
	}
	if err != nil {
		request.cancel()
		loop.Rounds = loop.Rounds[:loop.Round]
		loop.Round--
	}
	return err
}

// Compare the source visible to the writer independently of how changes are
// divided between HEAD, the index and untracked files. A commit or git add
// of the already reviewed contents cannot earn another correction round.
func correctionCodeDigest(ctx context.Context, root *os.Root, w Worker, untracked []string) (string, error) {
	env, err := reviewGitEnvironment(ctx, w.Worktree.Path)
	if err != nil {
		return "", err
	}
	var tracked ChangeSet
	if err := tracked.inspect(ctx, w.Worktree.Path, env, []string{w.Worktree.BaseCommit}, false); err != nil {
		return "", err
	}
	paths := append(tracked.Files, untracked...)
	slices.Sort(paths)
	digest := sha256.New()
	for _, path := range slices.Compact(paths) {
		writeRevisionField(digest, path)
		if err := hashRevisionFile(ctx, root, digest, path); errors.Is(err, os.ErrNotExist) {
			writeRevisionField(digest, "deleted")
		} else if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func correctionRoundsError(loop *CorrectionLoop, requestID string) error {
	if loop.Round < 0 || loop.Round != len(loop.Rounds)-1 || loop.Round > int(loop.Limit) || loop.Limit <= 0 {
		return fmt.Errorf("invalid correction rounds on %s", requestID)
	}
	return nil
}

// interruptCorrectionLoops ends the correction loops the service stopped
// during. A worker whose loop cannot be ended is set aside.
func (s *Service) interruptCorrectionLoops() {
	for _, root := range s.requests {
		loop := root.request.Correction
		if loop == nil || s.setAside[root.request.WorkerID] {
			continue
		}
		if err := correctionRoundsError(loop, root.request.RequestID); err != nil {
			s.setWorkerIDAside(root.request.WorkerID, err)
			continue
		}
		if loop.StopReason != "" {
			continue
		}
		if loop.Round > 0 && s.requests[loop.current().WriterRequestID] == nil {
			loop.Rounds = loop.Rounds[:loop.Round]
			loop.Round--
		}
		// The writer's finished record can reach disk before its new
		// review link reaches the root record. Keep the link for inspection.
		step := loop.current()
		if writer := s.requests[step.WriterRequestID]; step.ReviewerRequestID == "" && writer != nil && writer.request.Review != nil {
			step.ReviewerRequestID = writer.request.Review.ReviewerRequestID
		}
		loop.StopReason, loop.StartsAt = interrupted, time.Time{}
		if err := s.checkpoint(&root.request); err != nil {
			log.Printf("record the interrupted correction loop of %s: %v", root.request.RequestID, err)
		}
	}
}
