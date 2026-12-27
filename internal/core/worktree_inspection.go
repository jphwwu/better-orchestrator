package core

import (
	"context"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// WorktreeRecovery is a read-only observation of the assigned checkout. The
// request's revision and commit count describe its recorded outcome, while
// Head and CurrentBranch describe the checkout at inspection time.
type WorktreeRecovery struct {
	Path              string `json:"path,omitempty"`
	Branch            string `json:"branch,omitempty"`
	CurrentBranch     string `json:"current_branch,omitempty"`
	Head              string `json:"head,omitempty"`
	Hold              string `json:"hold,omitempty"`
	GitOperation      string `json:"git_operation,omitempty"`
	Unavailable       string `json:"unavailable,omitempty"`
	WIPCommit         string `json:"wip_commit,omitempty"`
	WIPState          string `json:"wip_state,omitempty"`
	WIPEvidence       string `json:"wip_evidence,omitempty"`
	WIPMessage        string `json:"wip_message,omitempty"`
	CommitCountReason string `json:"commit_count_reason,omitempty"`
	NextAction        string `json:"next_action"`

	// wip is what the checkout's broker record proves, and wipRecoveryReset the
	// reset to offer for it. assignWIP decides whether it is the request's.
	wip              sandbox.WIPEvidence
	wipRecoveryReset string
}

const inspectHeldWorktree = "Inspect the worktree and establish that the earlier process or Git step is settled. Refresh the evidence afterwards."

func (c WorktreeChanges) evidenceRevision() RequestRevision {
	if r := c.Recovery; r != nil && (r.Hold != "" || r.GitOperation != "" || r.Unavailable != "") {
		return RequestRevision{Unavailable: true}
	}
	return c.Revision
}

// worktreeHoldLocked only observes the service's knowledge of the runtime.
// In particular, a failed process sweep or a pending recovery check remains
// a hold until settlement confirms the end. Inspection never calls it.
func (s *Service) worktreeHoldLocked(w Worker) string {
	run, _ := s.workerLocked(w.ID)
	return s.workerHoldLocked(w, run)
}

func (s *Service) workerHoldLocked(w Worker, run *workerRun) string {
	if w.Role != writing || w.Worktree == nil || w.WorktreeRemoved || w.WorktreeHandedTo != "" {
		return ""
	}
	if s.setAside[w.ID] {
		return "worker history was set aside and its process state is unverified"
	}
	if s.removing[w.Worktree.Path] {
		return "a worktree removal is in progress"
	}
	if run == nil {
		return "the retained checkout's process state is unverified"
	}
	switch {
	case run.unconfirmed:
		return "the end of an earlier worker process is unconfirmed"
	case run.leftovers != nil:
		return "processes from an earlier runtime attempt have not been settled"
	case run.holder != nil && !run.holder.Reusable():
		return "an ended runtime's processes have not been settled"
	default:
		return ""
	}
}

// InspectRequestStatus enriches the explicit status command without adding
// Git reads to the internal status, delivery, or snapshot paths.
func (s *Service) InspectRequestStatus(ctx context.Context, requestID string) (RequestStatus, error) {
	s.mu.Lock()
	var w Worker
	if request := s.requests[requestID]; request != nil {
		w = s.recoveryWorkerLocked(request.request.WorkerID)
	}
	if w.Role != writing {
		defer s.mu.Unlock()
		return s.inspectedStatusLocked(requestID)
	}
	before := s.worktreeHoldLocked(w)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	recovery := inspectRecoveryHead(ctx, w)
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := s.inspectedStatusLocked(requestID)
	if err == nil {
		s.completeRecoveryLocked(recovery, w, result.Request, before)
		result.WorktreeRecovery = recovery
	}
	return result, err
}

func (s *Service) recoveryWorkerLocked(id string) Worker {
	if run, err := s.workerLocked(id); err == nil {
		return run.worker
	}
	return s.failedStarts[id]
}

func newWorktreeRecovery(w Worker) *WorktreeRecovery {
	r := &WorktreeRecovery{}
	if tree := w.Worktree; tree != nil {
		r.Path, r.Branch = tree.Path, tree.Branch
	}
	switch {
	case w.WorktreeRemoved:
		r.Unavailable = "Worktree has been removed"
	case w.WorktreeHandedTo != "":
		r.Unavailable = "Worktree belongs to worker " + w.WorktreeHandedTo
	case w.Worktree == nil:
		r.Unavailable = "No assigned worktree"
	}
	return r
}

func inspectRecoveryHead(ctx context.Context, w Worker) *WorktreeRecovery {
	r := newWorktreeRecovery(w)
	if r.Unavailable != "" {
		return r
	}
	tree := w.Worktree
	if err := verifyWorktree(ctx, tree, w.ID); err != nil {
		r.Unavailable = err.Error()
		return r
	}
	r.observeGit(tree.GitDir)
	var err error
	if r.CurrentBranch, err = currentWorktreeBranch(ctx, tree.Path); err != nil {
		r.Unavailable = err.Error()
		return r
	}
	head, err := reviewGit(ctx, tree.Path, []string{"GIT_NO_LAZY_FETCH=1"}, "rev-parse", "--verify", "HEAD")
	if err != nil {
		r.Unavailable = err.Error()
	}
	r.Head = strings.TrimSpace(head)
	r.readWIP(tree.GitDir)
	r.observeGit(tree.GitDir)
	return r
}

func (r *WorktreeRecovery) observeGit(gitDir string) {
	operation, err := sandbox.InspectGitOperation(gitDir)
	if err != nil {
		r.GitOperation = "Git operation state unavailable: " + err.Error()
	} else if operation != "" {
		r.GitOperation = operation
	}
}

func (r *WorktreeRecovery) readWIP(gitDir string) {
	wip, err := sandbox.InspectWIPEvidence(gitDir, r.Branch)
	if err != nil {
		r.WIPMessage = "Could not inspect WIP evidence: " + err.Error()
	}
	r.wip, r.wipRecoveryReset = wip, ""
	r.WIPCommit, r.WIPEvidence = wip.Commit, wip.State
	if wip.Recovered {
		r.wipRecoveryReset = wip.RecoveryReset
	}
}

const recoveredWIPMessage = "The request ended before the service recorded this WIP commit; the Git broker's record assigns it to this request."

// assignWIP keeps only the WIP commit that is the request's. The broker keeps
// one record per checkout, so it can name a commit of another request. A
// request's own record says what it saved. Where it says nothing, the broker's
// record stands in if it names this request, as after a service that stopped
// between the branch update and the request record. Whatever the request's
// status, a record that does not name it proves nothing about it. It reports
// whether the record is another request's, which leaves nothing to show for
// this one.
func (r *WorktreeRecovery) assignWIP(request Request) (others bool) {
	stopped := stoppedRequest(request)
	named := r.wip.Request != "" && r.wip.Request == request.RequestID
	saved := r.wip.State == "verified" || r.wip.State == "consumed"
	switch {
	case request.WIPCommit != "":
		r.WIPCommit = request.WIPCommit
		if r.wip.Commit != request.WIPCommit && saved {
			r.WIPEvidence, r.wipRecoveryReset = "unproven", ""
		}
	case named && stopped:
		r.WIPCommit = ""
		// Before the branch moved, the intended commit is not a saved one.
		if r.wip.State != "pending" || r.Head == r.wip.Commit {
			r.WIPCommit, r.WIPMessage = r.wip.Commit, recoveredWIPMessage
			r.wipRecoveryReset = r.wip.RecoveryReset
		}
	case named:
		// The request did not stop: it runs, and its save may still be under
		// way, or it completed, which leaves no WIP commit to show.
	case r.wip.Request != "":
		r.WIPCommit, r.WIPEvidence, r.wipRecoveryReset = "", "", ""
		return true
	default:
		// A record that names no request proves no assignment. An interrupted
		// request does not even claim its commit as a candidate.
		if request.Status == interrupted {
			r.WIPCommit = ""
		}
		if saved {
			r.WIPEvidence, r.wipRecoveryReset = "unproven", ""
		}
	}
	return false
}

// stoppedRequest reports whether the request ended without completing: it was
// interrupted, canceled or failed.
func stoppedRequest(request Request) bool {
	return request.Status == interrupted || request.Status == canceled || request.Status == failed
}

func (s *Service) completeRecoveryLocked(r *WorktreeRecovery, inspected Worker, request Request, before string) {
	w := s.recoveryWorkerLocked(inspected.ID)
	r.Hold = s.worktreeHoldLocked(w)
	if r.Hold == "" && before != "" {
		r.Hold = before + " at the start of inspection"
	}
	if w.Worktree != inspected.Worktree || w.WorktreeRemoved != inspected.WorktreeRemoved ||
		w.WorktreeHandedTo != inspected.WorktreeHandedTo || w.LatestRequestID != inspected.LatestRequestID {
		r.Unavailable = "Worker or checkout changed during inspection"
	}
	others := r.assignWIP(request)
	if r.WIPMessage == "" {
		r.WIPMessage = request.WIPMessage
	}
	if r.WIPCommit == "" && r.WIPMessage == "" {
		switch request.Status {
		case interrupted:
			r.WIPMessage = "No WIP outcome was recorded before the interruption."
		case canceled, failed:
			if w.Commit.NoCommit() {
				r.WIPMessage = "This writer is configured to leave changes uncommitted."
			} else {
				r.WIPMessage = "No WIP commit was recorded for this request."
			}
		}
	}
	if r.WIPEvidence == "" && !others {
		switch {
		case r.WIPCommit != "":
			r.WIPEvidence = "unproven"
		case !w.Commit.NoCommit() && stoppedRequest(request):
			r.WIPEvidence = "unproven"
		}
	}
	if r.WIPCommit != "" && r.Head != "" {
		r.WIPState = "not_at_head"
		if r.WIPCommit == r.Head {
			r.WIPState = "at_head"
		}
	}
	if request.Commits == nil {
		switch {
		case request.Status == interrupted:
			r.CommitCountReason = "Unknown: the request was interrupted before a commit count was recorded."
		case !request.finished():
			r.CommitCountReason = "Unknown: the request has not finished."
		default:
			r.CommitCountReason = "Unknown: the request has no verified commit count."
		}
	}
	switch {
	case r.Hold != "" || r.GitOperation != "":
		r.NextAction = inspectHeldWorktree
	case r.Unavailable != "" || r.CurrentBranch != r.Branch:
		r.NextAction = "Inspect the assigned checkout and branch, then refresh."
	case request.RequestID != "" && !request.finished():
		r.NextAction = "Inspect the worktree again after the writer stops."
	case r.WIPEvidence == "verified" && r.WIPState == "at_head" && r.wipRecoveryReset != "" && !w.Commit.NoCommit():
		r.NextAction = "Inspect the saved WIP commit and its changes. To continue with the changes staged, run " + r.wipRecoveryReset + " through the Git broker."
	case r.WIPEvidence == "verified" && r.WIPState == "at_head":
		r.NextAction = "Inspect the saved WIP commit and its changes before continuing."
	case r.WIPEvidence == "pending":
		r.NextAction = inspectHeldWorktree
	case r.WIPEvidence == "unproven" || r.WIPEvidence == "consumed":
		r.NextAction = "Inspect git log and git status. Keep the existing branch history and continue on top of it."
	default:
		r.NextAction = "Inspect the worktree changes and history before continuing."
	}
}
