package core

import (
	"errors"
	"time"
)

// A failed check and an independent review with findings both ask for the
// next correction round of a loop. Both go through nextCorrectionRoundLocked:
// the same stop reasons in the same order, the reservation of the round
// before the writer can receive it, and one more look at the checkout right
// before the prompt (confirmCorrectionLocked). A hold comes back through it.

// correctionTrigger is the outcome that asks for the next round, as its
// trigger sees it.
type correctionTrigger struct {
	// writerRequestID is the writer request the outcome belongs to. The
	// writer must have taken no request since.
	writerRequestID string
	// outcome ends the loop before the writer is looked at, such as a check
	// that could not run or a reviewer that failed.
	outcome string
	// verdict ends the loop once the writer could take the round, such as a
	// review without a usable verdict or with nothing left to correct.
	verdict string
	// limit is the stop reason when no round is left.
	limit string
	// basis is the checkout the round corrects.
	basis correctionBasis
	// hold, when set, may delay the round and reports whether it did. When
	// the hold ends, the round comes back through every rule.
	hold func() bool
	// task writes the round's prompt.
	task func() (string, error)
}

// correctionBasis is the state of the writer's checkout that a round
// corrects. Its prompt goes out only while the checkout still has it.
type correctionBasis struct {
	revision RequestRevision
	// stale is the stop reason when the checkout changed.
	stale string
}

// nextCorrectionRoundLocked starts the next round of the loop of root on
// writer, or stops the loop with the first reason against it.
func (s *Service) nextCorrectionRoundLocked(root *requestRun, writer *workerRun, trigger correctionTrigger) {
	if reason := s.correctionStopLocked(root, writer, trigger); reason != "" {
		s.stopCorrectionLocked(root, reason)
		return
	}
	if trigger.hold != nil && trigger.hold() {
		return
	}

	root.request.Correction.StartsAt = time.Time{}
	task, err := trigger.task()
	if err == nil {
		err = s.dispatchCorrectionLocked(root, writer, task, trigger.basis)
	}
	if err != nil {
		s.stopCorrectionLocked(root, "correction failed: "+err.Error())
	}
}

// correctionStopLocked returns why the loop must not start the next round,
// or "" when it may. The order of the cases is the precedence of the reasons
// when several apply.
func (s *Service) correctionStopLocked(root *requestRun, writer *workerRun, trigger correctionTrigger) string {
	w, loop := writer.worker, root.request.Correction
	switch {
	case s.context.Err() != nil:
		return interrupted
	case trigger.outcome != "":
		return trigger.outcome
	case w.Closed || w.WorktreeRemoved || w.Worktree == nil || s.removing[w.Worktree.Path]:
		return "writer unavailable"
	case w.OwnerID != root.correctionOwner:
		return "ownership changed"
	case w.LatestRequestID != trigger.writerRequestID || writer.active != nil || len(writer.queue) > 0:
		return "intervening request"
	case trigger.verdict != "":
		return trigger.verdict
	case loop.Round >= int(loop.Limit):
		return trigger.limit
	}
	return ""
}

// dispatchCorrectionLocked sends task to the writer as the next round of the
// loop, to be prompted only on basis.
func (s *Service) dispatchCorrectionLocked(root *requestRun, writer *workerRun, task string, basis correctionBasis) error {
	request := s.newRequest(writer.worker, task, Coordinator, submission{}, ReviewerOptions{})
	request.request.CorrectionRootID = root.request.RequestID
	request.request.Reviewer = root.request.Reviewer
	request.correctionBasis = &basis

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

// confirmCorrectionLocked is the last look at a round before its prompt:
// the loop still runs this round, and current, the writer's checkout now,
// is still the one the round corrects. Otherwise the loop stops and the
// round gets no prompt.
func (s *Service) confirmCorrectionLocked(request *requestRun, current RequestRevision) error {
	root := s.activeCorrectionLocked(request.request)
	if root == nil {
		return errors.New("correction stopped before dispatch")
	}
	basis := request.correctionBasis
	if basis == nil || current.match(basis.revision) != "verified" {
		reason := "stale or unverified review"
		if basis != nil {
			reason = basis.stale
		}
		s.stopCorrectionLocked(root, reason)
		return errors.New("worktree changed before correction dispatch")
	}
	return nil
}
