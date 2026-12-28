package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type ReviewRequestInput struct {
	guideRun      string
	BudgetOwnerID string          `json:"-"`
	SubmissionID  string          `json:"submission_id,omitempty" jsonschema:"Unique ID for this review. Reuse it to recover the original receipt without another paid review."`
	WorkerOwner   WorkerOwner     `json:"-"`
	RequestID     string          `json:"request_id" jsonschema:"ID of the finished writing request whose task to review"`
	Profile       string          `json:"profile,omitempty" jsonschema:"Use a user-local worker profile's review defaults"`
	Reviewer      ReviewerOptions `json:"reviewer,omitzero" jsonschema:"Independent review panel or single reviewer settings"`
}

// StartIndependentReview captures the current checkout for an existing task
// without sending another request to the writer or taking over its worker.
func (s *Service) StartIndependentReview(ctx context.Context, input ReviewRequestInput) (Receipt, error) {
	if input.RequestID == "" {
		return Receipt{}, errors.New("review requires a request_id")
	}
	if input.SubmissionID != "" && strings.TrimSpace(input.SubmissionID) == "" {
		return Receipt{}, errors.New("review submission_id must not be blank")
	}
	file, scope, err := input.submissionKey()
	if err != nil {
		return Receipt{}, err
	}
	if input.Profile != "" {
		// A retry must survive a changed or removed profile. Check the
		// project's boundary before loading any reviewer settings, but keep
		// profile diagnostics available even if the request ID is unknown.
		s.mu.Lock()
		if receipt, found, err := s.replayReviewLocked(file, scope); found {
			s.mu.Unlock()
			return receipt, err
		}
		if r := s.requests[input.RequestID]; r != nil && s.requestWorkerLocked(r.request).ProjectOnly {
			s.mu.Unlock()
			return Receipt{}, errProjectReview
		}
		s.mu.Unlock()
		profile, err := s.WorkerProfile(input.Profile)
		if err != nil {
			return Receipt{}, err
		}
		if !input.Reviewer.hasReviewerSettings() && !profile.Reviewer.hasReviewerSettings() {
			return Receipt{}, fmt.Errorf("worker profile %q has no review settings: save a reviewer in it or pass reviewer options", input.Profile)
		}
		input.Reviewer = input.Reviewer.withDefaults(profile.Reviewer)
	}
	if !input.Reviewer.requested() {
		return Receipt{}, errors.New("reviewer runtime is required")
	}
	if err := s.validateReviewers(input.Reviewer, writing); err != nil {
		return Receipt{}, err
	}

	s.mu.Lock()
	if receipt, found, err := s.replayReviewLocked(file, scope); found {
		s.mu.Unlock()
		return receipt, err
	}
	parent, writer, err := s.reviewTargetLocked(input)
	if err != nil {
		s.mu.Unlock()
		return Receipt{}, err
	}
	if writer.worker.RunBudget != nil {
		input.WorkerOwner.OwnerID = writer.worker.OwnerID
	}
	checkout, latest := writer.worker, writer.worker.LatestRequestID
	prior := parent.request.Review
	task, _ := s.reviewTaskLocked(checkout, parent.request)
	s.mu.Unlock()

	input.Reviewer, err = input.Reviewer.resolveModelFamilies(s.codexModelResolver(ctx))
	if err != nil {
		return Receipt{}, err
	}
	if err := s.validateReviewModel(ctx, input.Reviewer); err != nil {
		return Receipt{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.settleWorktree(ctx, writer, nil); err != nil {
		return Receipt{}, err
	}
	revision := worktreeRevision(ctx, checkout.Worktree, checkout.ID)
	snapshot := captureReviewSnapshot(ctx, checkout, revision, input.Reviewer, task)
	if snapshot.Changes.Revision.match(revision) != "verified" {
		return Receipt{}, fmt.Errorf("cannot capture current worktree: %s", snapshot.Incomplete)
	}
	if !snapshot.hasChanges() {
		if snapshot.Incomplete != "" {
			return Receipt{}, errors.New(snapshot.Incomplete)
		}
		return Receipt{}, errors.New("worktree has no changes to review")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}
	if receipt, found, err := s.replayReviewLocked(file, scope); found {
		return receipt, err
	}
	if _, _, err := s.reviewTargetLocked(input); err != nil {
		return Receipt{}, err
	}
	currentTask, _ := s.reviewTaskLocked(writer.worker, parent.request)
	if writer.worker.LatestRequestID != latest || parent.request.Review != prior || task != currentTask {
		return Receipt{}, errors.New("writer request or review changed during capture. Request a new review again")
	}

	next := parent.request
	if input.Reviewer.CorrectionRounds > 0 {
		if writer.worker.OwnerID != input.WorkerOwner.OwnerID {
			return Receipt{}, errors.New("only the current writer owner can enable corrections")
		}
		if latest != input.RequestID || writer.worker.Closed {
			return Receipt{}, errors.New("corrections require the latest request of an open writer")
		}
		if s.correctionRootLocked(next) != nil {
			return Receipt{}, errors.New("this writing request already belongs to a correction loop; use a new writing request")
		}
		next.enableCorrection(input.Reviewer)
	}
	if prior != nil {
		next.ReviewHistory = append(slices.Clip(next.ReviewHistory), *prior)
	}
	reviewers := s.preparePanelLocked(writer.worker, &next, input.Reviewer, snapshot)
	receipt := next.Receipt
	if len(reviewers) > 0 {
		receipt = reviewers[0].active.request.Receipt.withReview(input.Reviewer)
		err = s.saveReviewSubmissionLocked(file, scope, receipt, reviewers)
	}
	if err == nil {
		err = s.saveRequest(&parent.request, next)
	}
	if err != nil {
		for _, reviewer := range reviewers {
			reviewer.active.cancel()
		}
		return Receipt{}, fmt.Errorf("record requested review: %w", err)
	}
	if input.Reviewer.CorrectionRounds > 0 {
		parent.correctionOwner = writer.worker.OwnerID
	}
	if err := s.launchPanelLocked(writer.worker, parent, reviewers, snapshot); err != nil {
		return Receipt{}, err
	}

	if len(reviewers) == 0 {
		return receipt, s.saveReviewSubmissionLocked(file, scope, receipt, nil)
	}

	return receipt, nil
}

func (s *Service) reviewTargetLocked(input ReviewRequestInput) (*requestRun, *workerRun, error) {
	if err := s.context.Err(); err != nil {
		return nil, nil, err
	}
	parent := s.requests[input.RequestID]
	if parent == nil {
		return nil, nil, ErrRequestNotFound
	}
	writer, err := s.workerLocked(parent.request.WorkerID)
	if err != nil {
		return nil, nil, err
	}

	w := writer.worker
	switch {
	case input.guideRun != "" && (w.OwnerID != input.WorkerOwner.OwnerID || w.RunLabel != input.guideRun || w.LatestRequestID != input.RequestID || w.Closed):
		return nil, nil, errors.New("guided review requires the current request of your open writer")
	case w.ProjectOnly:
		return nil, nil, errProjectReview
	case w.RunBudget != nil && (input.SubmissionID == "" || w.OwnerID != cmp.Or(input.WorkerOwner.OwnerID, input.BudgetOwnerID)):
		return nil, nil, errors.New("budgeted review requires the current owner and a submission_id")
	case w.Role != writing || w.Worktree == nil || w.WorktreeRemoved || s.removing[w.Worktree.Path]:
		return nil, nil, errors.New("review requires an available writing worktree")
	case !parent.request.finished():
		return nil, nil, errors.New("review requires a finished writing request")
	case writer.active != nil || len(writer.queue) > 0:
		return nil, nil, errors.New("wait for the writer to finish before requesting a review")
	case parent.request.Review != nil && parent.request.Review.Status == "pending":
		return nil, nil, errors.New("an independent review is already pending for this request")
	default:
		return parent, writer, nil
	}
}
