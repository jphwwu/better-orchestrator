package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// A submission without a runtime only inspects an existing review.
type JointReviewOptions struct {
	SubmissionID string       `json:"submission_id"`
	Reviewer     ReviewerSpec `json:"reviewer"`
}

type jointEvidence struct {
	BaseRef    string                `json:"base_ref"`
	BaseCommit string                `json:"base_commit"`
	Tree       string                `json:"tree"`
	Revision   RequestRevision       `json:"revision"`
	Committed  ChangeSet             `json:"committed"`
	Writers    []jointWriterEvidence `json:"writers"`
}

type jointWriterEvidence struct {
	WorkerID  string          `json:"worker_id"`
	RequestID string          `json:"request_id"`
	Revision  RequestRevision `json:"revision"`
	ReviewID  string          `json:"review_id"`
	Snapshot  string          `json:"snapshot"`
	Checks    string          `json:"checks"`
}

const jointScopePrefix = "joint_"

// Include the patch digest so a receiving client can cross-check the
// reported selection against the snapshot without receiving the patch.
func (e jointEvidence) id() string {
	return e.scope(fmt.Sprintf("%x", sha256.Sum256([]byte(e.Committed.Patch))))
}

func (e jointEvidence) scope(patchDigest string) string {
	return jointScopePrefix + reviewDigest([]any{e.BaseRef, e.BaseCommit, e.Tree, e.Revision, e.Committed.Files, patchDigest, e.Writers})
}

// Capture the patch before any contributed code runs in the checkout.
// The combined tree, checkout bytes and ordered parents identify the work,
// independently of the timestamps of the disposable merge commits.
func (r JointCheckReport) jointEvidence(ctx context.Context, checkout string, combined RequestRevision) (jointEvidence, error) {
	e := jointEvidence{BaseRef: r.BaseRef, BaseCommit: r.BaseCommit, Tree: r.Tree, Revision: combined}
	capture := newReviewCapture()
	env, err := reviewGitEnvironment(ctx, checkout)
	if err != nil {
		return e, err
	}
	if err := capture.inspectDiff(ctx, checkout, env, []string{r.BaseCommit, combined.Head}, &e.Committed); err != nil {
		return e, err
	}
	if capture.partial != nil {
		return e, capture.partial
	}
	if len(capture.binaries) > 0 || capture.submodules || !slices.Equal(e.Committed.Files, r.Files) || e.Committed.Patch == "" {
		return e, errors.New("combined review requires a complete text patch for all changed files")
	}
	e.Revision.Head = "tree:" + e.Tree
	return e, nil
}

func (e *jointEvidence) bindWriters(writers []JointCheckWriter) {
	for _, w := range writers {
		check := CheckRun{Status: checkPassed, Revision: e.Revision, Commands: w.Results}
		pin := jointWriterEvidence{WorkerID: w.WorkerID, RequestID: w.RequestID, Revision: w.Revision, Checks: checkSources(&check, e.Revision)}
		if w.Review != nil {
			pin.ReviewID, pin.Snapshot = w.Review.ReviewerRequestID, w.Review.Snapshot
		}
		e.Writers = append(e.Writers, pin)
	}
}

// MatchesJointReview checks a successful service reply against the client's
// original selection. A short response or a different selection cannot
// silently become a decision, even if a clean status survived.
func (r JointCheckReport) MatchesJointReview(repository string, selection []RequestChanges) bool {
	review := r.CombinedReview
	if !r.ChecksPassed || r.CheckedAt.IsZero() || r.NextAction == "" || r.Blocker != "" || r.Repository != repository || r.Tree == "" || r.BaseRef == "" || r.BaseCommit == "" ||
		len(r.Files) == 0 || len(r.Writers) < 2 || len(r.Writers) != len(selection) || review == nil || review.BaseCommit != r.BaseCommit ||
		review.Snapshot == "" || review.Revision.Head != "tree:"+r.Tree || review.Revision.Tree == "" || !review.Revision.canMatch() ||
		len(review.Reviewers) != 1 || review.ReviewerWorkerID == "" || review.ReviewerRequestID == "" || review.ReviewerWorkerID != review.Reviewers[0].WorkerID ||
		review.ReviewerRequestID != review.Reviewers[0].RequestID || review.Status != review.Reviewers[0].Status {
		return false
	}
	if r.ReadyForDecision {
		if !review.cleanJointReview() {
			return false
		}
	} else if review.Status != reviewPending {
		return false
	}
	for i, w := range r.Writers {
		expected := selection[i]
		check := CheckRun{Status: checkPassed, Commands: w.Results}
		if !expected.Acceptance.Ready || expected.Worktree.BaseCommit != r.BaseCommit || w.WorkerID != expected.WorkerID || w.RequestID != expected.RequestID ||
			w.Path != expected.Worktree.Path || w.Branch != expected.Worktree.Branch || w.Revision.exactMatch(expected.Worktree.Revision) != "verified" ||
			w.WorkerID == review.ReviewerWorkerID || !reflect.DeepEqual(w.Review, expected.Review) || !slices.Equal(w.RequiredCases, expected.RequiredCases) ||
			!check.completePass(w.Commands, w.RequiredCases) || !expected.Check.completePass(w.Commands, w.RequiredCases) {
			return false
		}
	}
	e := jointEvidence{BaseRef: r.BaseRef, BaseCommit: r.BaseCommit, Tree: r.Tree, Revision: review.Revision, Committed: ChangeSet{Files: r.Files}}
	e.bindWriters(r.Writers)
	for _, source := range review.Sources {
		if source.ID == "committed.patch" && source.File == source.ID && source.Digest != "" {
			return e.scope(source.Digest) == review.WriterRequestID
		}
	}
	return false
}

func (r *Review) cleanJointReview() bool {
	return r.Status == reviewClean && r.coverageComplete() && r.Reviewers[0].Status == reviewClean && r.CaptureError == "" && len(r.Findings)+len(r.Reviewers[0].Findings) == 0
}

func (r *JointCheckReport) inspectJointReview(ctx context.Context, input JointCheckInput, e jointEvidence, base jointCheckBase) error {
	e.bindWriters(r.Writers)
	r.NextAction = "Check the submission, current requirements and review history before requesting a new joint review."
	review, err := input.review(ctx, e, func() error { return verifyJointSelection(ctx, input, base, r.Writers) })
	if err != nil {
		return err
	}
	if review == nil || review.WriterRequestID != e.id() || review.BaseCommit != r.BaseCommit || review.Revision != e.Revision ||
		review.Snapshot == "" || len(review.Reviewers) != 1 || review.ReviewerWorkerID == "" || review.ReviewerRequestID == "" ||
		review.ReviewerRequestID != review.Reviewers[0].RequestID || review.ReviewerWorkerID != review.Reviewers[0].WorkerID {
		return errors.New("combined review identity missing or stale")
	}
	r.CombinedReview = review
	r.ReviewCoverage = "combined tree " + review.Status
	switch review.Status {
	case reviewPending:
		r.NextAction = "Wait for the reviewer, then rerun joint-check with the same --submission-id and no reviewer options."
	case reviewClean:
		if !review.cleanJointReview() {
			return errors.New("combined review coverage incomplete")
		}
		r.NextAction = "Inspect coverage and the combined diff, then make a manual takeover decision. Refresh evidence if anything changed."
	default:
		r.NextAction = "Inspect the combined findings or missing sources, correct the affected writers and request a fresh joint review."
		return fmt.Errorf("combined review %s: %s", review.Status, review.Report())
	}
	return nil
}

// The service supplies the requirements and check plan from its own history.
// It never reads a checkout path, task or grant chosen by the reviewing client.
func (s *Service) jointSourcesLocked(owner string, e jointEvidence) (Worker, string, *CheckRun, error) {
	var source Worker
	var task strings.Builder
	check := &CheckRun{Status: checkPassed, Revision: e.Revision}
	seen := map[string]bool{}
	reviewed := false
	for i, pin := range e.Writers {
		w, r, err := s.changesTargetLocked(pin.RequestID)
		if err != nil {
			return Worker{}, "", nil, err
		}
		if w.ID != pin.WorkerID || seen[w.ID] || w.OwnerID != owner || w.ProjectOnly || w.Closed || w.Worktree == nil || w.Worktree.Restored ||
			w.Worktree.BaseCommit != e.BaseCommit || r.FinishedRevision != pin.Revision || w.EnvFile != "" || w.DiffBase != nil || len(w.ReadPaths)+len(w.AllowLocalhost) > 0 {
			return Worker{}, "", nil, fmt.Errorf("writer %s: owner, access or revision incompatible with combined review", pin.WorkerID)
		}
		seen[w.ID] = true
		if i == 0 {
			source = w
		}
		if !reflect.DeepEqual(source.RunBudget, w.RunBudget) || source.RunLabel != w.RunLabel || !reflect.DeepEqual(source.MCPServers, w.MCPServers) {
			return Worker{}, "", nil, fmt.Errorf("writer %s: select writers with the same run, budget and MCP selection", w.ID)
		}
		if w.LatestRequestID != pin.RequestID || w.Status != ready || r.Status != completed ||
			!r.Check.completePass(w.CheckCommands, w.RequiredCases) || checkSources(r.Check, pin.Revision) != pin.Checks {
			return Worker{}, "", nil, fmt.Errorf("writer %s, request %s: stale check or review evidence", w.ID, pin.RequestID)
		}
		if r.Review != nil {
			if !s.verifiedPanelLocked(r, r.Review) || !s.currentCoverageLocked(w, r, r.Review) || pin.ReviewID != r.Review.ReviewerRequestID || pin.Snapshot != r.Review.Snapshot {
				return Worker{}, "", nil, fmt.Errorf("writer %s: independent review changed", w.ID)
			}
			reviewed = true
		} else if pin.ReviewID != "" || pin.Snapshot != "" || s.reviewRequiredLocked(&w, &r) {
			return Worker{}, "", nil, fmt.Errorf("writer %s: independent review missing", w.ID)
		}
		instructions, _ := s.reviewTaskLocked(w, r)
		fmt.Fprintf(&task, "Writer %s, request %s at %s\n%s\n\n", w.ID, r.RequestID, pin.Revision.Head, instructions)
		check.Commands = append(check.Commands, r.Check.Commands...)
	}
	if len(seen) < 2 || !reviewed {
		return Worker{}, "", nil, errors.New("select at least two writers with an exact independent review on at least one")
	}
	return source, task.String(), check, nil
}

// CheckJointReview uses the same checkout and command runner as a plain
// inspection. Only evidence collected by this run can reach a reviewer.
func (s *Service) CheckJointReview(ctx context.Context, input JointCheckInput, owner string, opts JointReviewOptions) (JointCheckReport, error) {
	s.mu.Lock()
	if err := s.context.Err(); err != nil {
		s.mu.Unlock()
		return JointCheckReport{}, err
	}
	s.active.Add(1)
	s.mu.Unlock()
	defer s.active.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.context, cancel)
	defer stop()
	input.review = func(ctx context.Context, e jointEvidence, refresh func() error) (*Review, error) {
		return s.jointReview(ctx, owner, opts, e, refresh)
	}
	return RunJointCheck(ctx, input)
}

// jointReview never changes an individual writer's review, cost attribution
// or delivery. The read-only review request itself owns the durable result.
func (s *Service) jointReview(ctx context.Context, owner string, opts JointReviewOptions, e jointEvidence, refresh func() error) (*Review, error) {
	if owner == "" || strings.TrimSpace(opts.SubmissionID) == "" || e.Tree == "" || e.Revision.Head != "tree:"+e.Tree || e.Revision.Tree == "" ||
		e.Committed.Truncated || e.Committed.Patch == "" || len(e.Committed.Patch) > reviewBudgetBytes {
		return nil, errors.New("combined review requires a recognized owner, submission ID and complete joint evidence")
	}
	s.mu.Lock()
	writer, task, check, err := s.jointSourcesLocked(owner, e)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	snapshot := &reviewSnapshot{Changes: WorktreeChanges{BaseCommit: e.BaseCommit, Revision: e.Revision, Committed: e.Committed}}
	snapshot.captureStandards(ctx, writer.Worktree.Path, task)
	if snapshot.sourceProblem != "" {
		return nil, errors.New(snapshot.sourceProblem)
	}
	panel := &Review{WriterRequestID: e.id(), BaseCommit: e.BaseCommit, Revision: e.Revision, Status: reviewPending}
	snapshot.prepareCoverage(panel, task, check)
	key := ReviewRequestInput{SubmissionID: opts.SubmissionID, RequestID: panel.WriterRequestID, WorkerOwner: writer.WorkerOwner}
	file, scope, err := key.submissionKey()
	if err != nil {
		return nil, err
	}
	asked := ReviewerOptions{Runtime: opts.Reviewer.Runtime, Model: opts.Reviewer.Model, Effort: opts.Reviewer.Effort}
	if opts.Reviewer.Focus != "" {
		return nil, errors.New("combined review covers all selected changes")
	}
	replay := func() (*Review, bool, error) {
		receipt, found, err := s.replayReviewLocked(file, scope)
		if err != nil || !found {
			return nil, found, err
		}
		if asked.requested() && !reflect.DeepEqual(receipt.Reviewer, &asked) {
			return nil, true, errors.New("combined review submission already uses other reviewer settings")
		}
		child := s.requests[receipt.RequestID].request
		review := child.Review
		member := ReviewerResult{RequestID: receipt.RequestID, WorkerID: receipt.WorkerID}
		if s.reviewerLinkError(panel.WriterRequestID, member) != nil || review == nil || review.Snapshot != panel.Snapshot || !slices.Equal(review.Sources, panel.Sources) ||
			review.Revision != panel.Revision || review.BaseCommit != panel.BaseCommit ||
			review.Status == reviewClean && s.snapshotVerdictLocked(panel, receipt.WorkerID, receipt.RequestID) == nil {
			return nil, true, errors.New("combined review evidence missing or stale")
		}
		return review.snapshot(), true, nil
	}
	s.mu.Lock()
	result, found, err := replay()
	s.mu.Unlock()
	if found {
		return result, err
	}
	if !asked.requested() {
		return nil, errors.New("combined review submission not found. Inspect existing reviews before requesting a new one")
	}
	if err := s.validateReviewers(asked, writing); err != nil {
		return nil, err
	}
	resolved, err := asked.resolveModelFamilies(s.codexModelResolver(ctx))
	if err != nil {
		return nil, err
	}
	if err := s.validateReviewModel(ctx, resolved); err != nil {
		return nil, err
	}

	if err := refresh(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.context.Err(); err != nil {
		return nil, err
	}
	_, current, _, err := s.jointSourcesLocked(owner, e)
	if err != nil {
		return nil, err
	}
	if current != task {
		return nil, errors.New("writer instructions changed while preparing combined review")
	}
	if result, found, err := replay(); found {
		return result, err
	}
	parent := Request{Receipt: Receipt{RequestID: panel.WriterRequestID}}
	spec := resolved.panel()[0]
	spec.Focus = "general"
	writer.Name = "combined tree " + e.Tree
	run := s.prepareReviewerLocked(writer, &parent, spec, panel, "", task)
	request := run.active
	request.request.Review.sourceText = snapshot.sourceText
	receipt := request.request.Receipt.withReview(asked)
	if err := s.saveReviewSubmissionLocked(file, scope, receipt, []*workerRun{run}); err != nil {
		request.cancel()
		return nil, err
	}
	if err := s.recordStartLocked(run, request); err != nil {
		return nil, err
	}
	go s.startWorker(run, run.worker, request, nil, snapshot)
	return request.request.Review.snapshot(), nil
}
