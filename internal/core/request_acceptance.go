package core

import (
	"fmt"
	"slices"
)

// Acceptance describes the evidence at inspection time. Ready still leaves
// test coverage and the decision to take the change to the coordinator.
type Acceptance struct {
	ExecutionScope string   `json:"execution_scope,omitempty"`
	RequiredCases  string   `json:"required_cases"`
	Ready          bool     `json:"ready"`
	CheckMatch     string   `json:"check_match"`
	ReviewRequired bool     `json:"review_required"`
	ReviewVerified bool     `json:"review_verified"`
	Blockers       []string `json:"blockers,omitempty"`
	NextAction     string   `json:"next_action"`
}

// Unlike match, acceptance needs the exact HEAD, index and working files.
// Neither the legacy digest alone nor the content tree alone proves this.
func (r RequestRevision) exactMatch(other RequestRevision) string {
	if !r.canMatch() || !other.canMatch() || r.Unborn || other.Unborn || r.Tree == "" || other.Tree == "" {
		return "unverified"
	}
	if r != other {
		return "stale"
	}
	return "verified"
}

func (a *Acceptance) block(reason, action string) {
	a.Blockers = append(a.Blockers, reason)
	if a.NextAction == "" {
		a.NextAction = action
	}
}

const inspectUntracked = "Inspect locally without following symlinks. Stage only intended files, refresh and verify transfer."

// BlockUntracked also lets newer clients explain a names-only list returned
// by an older service. Keep any earlier recovery instruction in force.
func (a *Acceptance) BlockUntracked() {
	const reason = "Untracked files appear by name only. The patches omit their contents."
	if a.Ready {
		a.Ready = false
		a.NextAction = ""
	}
	if !slices.Contains(a.Blockers, reason) {
		a.block(reason, inspectUntracked)
	}
}

func (r *Request) requiresReview() bool {
	return r.Reviewer.requested() || r.Review != nil || len(r.ReviewHistory) > 0 ||
		len(reviewDocuments(r.Task)) > 0 || slices.ContainsFunc(r.SentNow, func(m SentNowMessage) bool { return len(reviewDocuments(m.Text)) > 0 })
}

// A failed check or writer turn can prevent a panel from starting. The
// work remains in the diff even if a follow-up or retry omits the reviewer.
func (s *Service) reviewRequiredLocked(w *Worker, r *Request) bool {
	if r.requiresReview() {
		return true
	}
	ids, complete := s.reviewRequestIDsLocked(*w)
	if !complete {
		return true
	}
	for _, id := range ids {
		// An interrupt can run before the latest request despite being
		// submitted after it. Only truncate history for older inspections.
		if id == r.RequestID && id != w.LatestRequestID {
			break
		}
		prior := s.requests[id]
		if prior == nil || prior.request.Status == canceled && !prior.request.ranForReview() {
			continue
		}
		if prior.request.requiresReview() {
			return true
		}
	}
	return false
}

func (s *Service) acceptanceLocked(w Worker, r Request, c RequestChanges) Acceptance {
	a := Acceptance{CheckMatch: "unverified"}
	if w.Role == readOnly {
		a.RequiredCases = "not configured"
		a.block("read-only request: no writer worktree is assigned",
			fmt.Sprintf("Use reply %[1]s or status %[1]s to read the answer. In MCP, call request_status with request_id %[1]s.", r.RequestID))
		return a
	}
	if w.Role != writing {
		a.RequiredCases = "unverified"
		a.block("worker role unavailable", "Inspect status "+r.RequestID+" or MCP request_status for this request.")
		return a
	}
	a.ReviewRequired = c.Review != nil || s.reviewRequiredLocked(&w, &r)
	tree := c.Worktree
	current := tree.evidenceRevision()
	if recovery := tree.Recovery; recovery != nil {
		if recovery.Hold != "" {
			a.block("worktree held: "+recovery.Hold, recovery.NextAction)
		}
		if recovery.GitOperation != "" {
			a.block(recovery.GitOperation, recovery.NextAction)
		}
		if recovery.Unavailable != "" && tree.Unavailable == "" {
			a.block(recovery.Unavailable, recovery.NextAction)
		}
	}
	if r.Status != completed || r.Error != "" {
		a.block("request "+r.Status+" without successful completion", "Inspect request status and resolve the failure.")
	}
	if w.LatestRequestID != r.RequestID || w.Status != ready {
		a.block("not the latest idle request", "Inspect the latest request after the writer finishes.")
	}
	if w.Worktree == nil || w.WorktreeRemoved || w.WorktreeHandedTo != "" || s.setAside[w.ID] ||
		tree.Unavailable != "" || s.removing[w.Worktree.Path] || w.Worktree.Path != tree.Path || w.Worktree.BaseCommit != tree.BaseCommit {
		a.block("writing worktree unavailable", "Locate the assigned worktree and inspect again.")
		current = RequestRevision{}
	} else if tree.Branch == "" || tree.CurrentBranch != tree.Branch || tree.Branch != w.Worktree.Branch {
		a.block("unexpected branch", "Inspect the assigned branch and refresh.")
	}
	if len(tree.Untracked) != 0 {
		a.BlockUntracked()
	}
	switch c.Transfer.Match {
	case "verified":
	case "mismatch":
		a.block("checkout differs from HEAD and patches", "Keep the worktree. Compare bytes and executable bits, commit intended changes and rerun checks.")
	default:
		reason := "transfer unverified"
		if current.TreeError != "" {
			reason += ": " + current.TreeError
		}
		a.block(reason, "Keep the worktree. Compare path names, files and modes with Git, then recheck the final commit.")
	}
	if current.Changes != "" || len(tree.Staged.Files)+len(tree.Unstaged.Files)+len(tree.Untracked) != 0 {
		a.block("uncommitted changes", "Inspect pending files and recheck the final commit.")
	}
	if match := current.exactMatch(c.FinishedRevision); match != "verified" {
		a.block("finished revision "+match, "Check the current revision in a new writer request.")
	}

	check := c.Check
	if check != nil {
		a.CheckMatch = current.exactMatch(check.Revision)
	}
	const rerun = "Inspect check details in status and run a new checked writer request."
	a.RequiredCases = check.caseStatus(w.RequiredCases, len(w.CheckCommands), current)
	a.ExecutionScope = a.executionScope(len(w.CheckCommands) > 0)
	if a.RequiredCases != "not configured" && a.RequiredCases != "verified" {
		a.block("required cases "+a.RequiredCases, rerun)
	}
	switch {
	case len(w.CheckCommands)+len(w.RequiredCases) == 0:
		a.block("no check configured", "Start a writer with --check or check_commands on the final revision.")
	case check == nil:
		a.block("check missing", rerun)
	case check.Status != checkPassed:
		a.block("check "+check.Status, rerun)
	case !check.completePass(w.CheckCommands, w.RequiredCases):
		a.block("check evidence incomplete", rerun)
	case a.CheckMatch != "verified":
		a.block("check revision "+a.CheckMatch, rerun)
	}

	// A check can be a build or a linter. A recorded test has its own
	// outcome and source, even if the configured check succeeded.
	if test := c.Test; test != nil {
		const retest = "Inspect the test step and rerun the test on the final revision."
		switch {
		case test.Result != "passed":
			a.block("test "+test.Result, retest)
		case test.Match != "verified" || current.exactMatch(test.Revision) != "verified":
			a.block("test revision stale or unverified", retest)
		}
	}

	if a.ReviewRequired {
		const reviewAgain = "Inspect the findings and run review or review_request on the final revision."
		panel := c.Review
		switch {
		case panel == nil:
			a.block("review missing", reviewAgain)
		case panel.Status == reviewPending:
			a.block("review pending", "Wait for the independent review and inspect again.")
		case panel.CaptureError != "":
			a.block("review incomplete: "+panel.CaptureError, "Supply the missing source and request review of this revision.")
		case panel.Status == reviewIncomplete && panel.Reason != "":
			a.block("review incomplete: "+panel.Reason, reviewAgain)
		case panel.Status != reviewClean && panel.Status != cleanAfterVerification:
			a.block("review "+panel.Status, reviewAgain)
		case current.exactMatch(panel.Revision) != "verified" || panel.Revision != c.FinishedRevision ||
			panel.BaseCommit == "" || panel.BaseCommit != tree.BaseCommit:
			a.block("review revision stale or unverified", reviewAgain)
		case !s.currentCoverageLocked(w, r, panel):
			a.block("review coverage missing or stale", "Check the latest requirements and request an independent review on this revision.")
		case !s.verifiedPanelLocked(r, panel):
			a.block("reviewer evidence unverified", reviewAgain)
		default:
			a.ReviewVerified = true
		}
	}
	a.Ready = len(a.Blockers) == 0
	if a.Ready {
		a.NextAction = "Confirm test coverage and inspect the diff before accepting."
	}
	return a
}

// Describe the limits of each piece of evidence, even when the writer is
// ready. Only the coordinator's required cases run in disposable checkouts.
func (a Acceptance) executionScope(local bool) string {
	scope := "Git transfer checks content only.\n"
	if local {
		scope = "Local checks may use ignored files.\n" + scope
	}
	if a.RequiredCases == "not configured" {
		return scope + "No fresh checkout evidence."
	}
	return scope + "Fresh checkout: required cases only (" + a.RequiredCases + ")."
}

// An older service can report a case verdict without the scope description.
// Check the actual case records before displaying a verified fresh checkout.
func (c *RequestChanges) VerifyExecutionScope() {
	a := &c.Acceptance
	if c.Worktree.Path == "" && !a.Ready && a.RequiredCases != "verified" {
		return
	}
	count := 0
	if c.Check != nil {
		count = len(c.Check.Commands) - len(c.RequiredCases)
	}
	invalid := false
	if a.RequiredCases == "verified" || a.Ready {
		invalid = (a.RequiredCases != "verified" && a.RequiredCases != "not configured") ||
			c.Worktree.Path == "" || c.Check == nil || a.CheckMatch != "verified" ||
			c.Check.Status != checkPassed || len(c.Check.Commands) == 0 ||
			count < 0 || c.Check.caseStatus(c.RequiredCases, count, c.Worktree.evidenceRevision()) != a.RequiredCases
	}
	if invalid {
		a.RequiredCases = "unverified"
		a.Ready = false
		a.Blockers = append(a.Blockers, "required cases unverified")
		a.NextAction = "Update the service and inspect again."
		if len(c.Worktree.Untracked) != 0 {
			a.NextAction += " " + inspectUntracked
		}
	}
	if invalid || (a.ExecutionScope == "" && a.RequiredCases != "") {
		a.ExecutionScope = a.executionScope(count > 0)
	}
}

func (check *CheckRun) completePass(commands []string, cases []RequiredCase) bool {
	if check == nil || check.Status != checkPassed || check.Error != "" || len(check.ChangedPaths) != 0 ||
		len(commands)+len(cases) == 0 || len(check.Commands) != len(commands)+len(cases) {
		return false
	}
	for i, c := range cases {
		if !check.Commands[len(commands)+i].confirms(c) {
			return false
		}
	}
	for i, result := range check.Commands[:len(commands)] {
		if result.Case != nil || result.Command != commands[i] || result.Failed() {
			return false
		}
	}
	return true
}

// Only the service's independent review records bind a reviewer to the
// writer's captured snapshot. Never infer a link from kind, text or HEAD.
func (s *Service) verifiedPanelLocked(writer Request, panel *Review) bool {
	if writer.Review == nil || panel.WriterRequestID != writer.RequestID || panel.CaptureError != "" ||
		len(panel.Reviewers) == 0 || panel.ReviewerRequestID != panel.Reviewers[0].RequestID ||
		panel.ReviewerWorkerID != panel.Reviewers[0].WorkerID {
		return false
	}
	seen := map[string]bool{writer.WorkerID: true}
	for _, member := range panel.Reviewers {
		if seen[member.WorkerID] || s.reviewerLinkError(writer.RequestID, member) != nil {
			return false
		}
		seen[member.WorkerID] = true
		child := s.snapshotVerdictLocked(panel, member.WorkerID, member.RequestID)
		if child == nil || child.Status != member.Status || len(child.Reviewers) != 1 || child.Reviewers[0].Status != member.Status {
			return false
		}
		switch member.Status {
		case reviewClean:
			if len(child.Findings)+len(member.Findings) != 0 {
				return false
			}
		case reviewFindings:
			if panel.Status != cleanAfterVerification || len(member.Findings) == 0 {
				return false
			}
		default:
			return false
		}
	}
	if panel.Status == reviewClean {
		return len(panel.Findings) == 0 && panel.Verification == nil
	}
	v := panel.Verification
	if v == nil || v.Status != completed || seen[v.WorkerID] || !panel.allFindingsRefuted() {
		return false
	}
	child := s.snapshotVerdictLocked(panel, v.WorkerID, v.RequestID)
	return child != nil && child.verifies(v.RequestID) && child.Verification.WorkerID == v.WorkerID &&
		child.Verification.Status == completed && child.Status == cleanAfterVerification && child.allFindingsRefuted()
}

func (s *Service) snapshotVerdictLocked(panel *Review, workerID, requestID string) *Review {
	child := s.requests[requestID]
	if workerID == "" || requestID == "" || child == nil || s.setAside[workerID] {
		return nil
	}
	w, err := s.workerLocked(workerID)
	if err != nil || w.worker.Role != readOnly || w.worker.ReviewOf != panel.WriterRequestID || w.worker.LatestRequestID != requestID {
		return nil
	}
	r := child.request
	if r.WorkerID != workerID || r.RequestID != requestID || r.Status != completed || r.Error != "" ||
		r.Revision != panel.Revision || r.Review == nil || r.Review.WriterRequestID != panel.WriterRequestID ||
		r.Review.CaptureError != "" || r.Review.Revision != panel.Revision || r.Review.BaseCommit != panel.BaseCommit {
		return nil
	}
	if r.Review.Snapshot != panel.Snapshot || !slices.Equal(r.Review.Sources, panel.Sources) || !r.Review.coverageComplete() {
		return nil
	}
	return r.Review
}

func (s *Service) currentCoverageLocked(w Worker, r Request, panel *Review) bool {
	if !panel.coverageComplete() {
		return false
	}
	if _, complete := s.reviewRequestIDsLocked(w); !complete {
		return false
	}
	task, _ := s.reviewTaskLocked(w, r)
	return panel.Snapshot == panel.scopeID(task, r.Check)
}
