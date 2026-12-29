package core

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// RequestChanges combines history ending at a finished request with a fresh
// inspection of its worker's assigned checkout.
type RequestChanges struct {
	Transfer         TransferEvidence   `json:"transfer"`
	Quarantined      []QuarantinedEntry `json:"quarantined,omitempty"`
	RequiredCases    []RequiredCase     `json:"required_cases,omitempty"`
	RequestStatus    string             `json:"request_status"`
	Check            *CheckRun          `json:"check,omitempty"`
	Acceptance       Acceptance         `json:"acceptance"`
	Correction       *CorrectionLoop    `json:"correction,omitempty"`
	Review           *Review            `json:"review,omitempty"`
	ReviewMatch      string             `json:"review_match"`
	ReviewHistory    []Review           `json:"review_history,omitempty"`
	WorkerID         string             `json:"worker_id"`
	RequestID        string             `json:"request_id"`
	Worktree         WorktreeChanges    `json:"worktree"`
	FinishedRevision RequestRevision    `json:"finished_revision,omitzero"`
	FinishMatch      string             `json:"finish_match"`
	Test             *TestEvidence      `json:"test,omitempty"`
}

type QuarantinedEntry struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type TestEvidence struct {
	RequestID        string          `json:"request_id"`
	TurnID           string          `json:"turn_id"`
	ItemID           string          `json:"item_id"`
	Command          string          `json:"command"`
	StartedAt        time.Time       `json:"started_at,omitzero"`
	RequestStartedAt time.Time       `json:"request_started_at,omitzero"`
	Result           string          `json:"result"`
	ExitCode         *int            `json:"exit_code,omitempty"`
	Revision         RequestRevision `json:"revision,omitzero"`
	Match            string          `json:"match"`
}

func (s *Service) InspectRequestChanges(ctx context.Context, requestID string, patch bool) (RequestChanges, error) {
	s.mu.Lock()
	worker, _, err := s.changesTargetLocked(requestID)
	before := s.worktreeHoldLocked(worker)
	s.mu.Unlock()
	if err != nil {
		return RequestChanges{}, err
	}

	var transfer TransferEvidence
	worktree := inspectWorktree(ctx, worker, inspectionOptions{patch: patch, transfer: &transfer, revision: true, recovery: true})
	if !patch {
		worktree.Staged = ChangeSet{Files: worktree.Staged.Files}
		worktree.Unstaged = ChangeSet{Files: worktree.Unstaged.Files}
	}
	// A replacement panel or a follow-up may have started during Git I/O.
	// Take the history and its reviewer links together after inspection.
	s.mu.Lock()
	defer s.mu.Unlock()
	latest, r, err := s.changesTargetLocked(requestID)
	if err != nil {
		return RequestChanges{}, err
	}
	result := s.changesHistoryLocked(latest, r)
	if recovery := worktree.Recovery; recovery != nil {
		s.completeRecoveryLocked(recovery, worker, r, before)
	}
	result.Worktree = worktree
	current := worktree.evidenceRevision()
	switch {
	case !current.canMatch() || current.Tree == "" || transfer.Tree == "":
		transfer.Match = "unverified"
	case current.Tree == transfer.Tree:
		transfer.Match = "verified"
	default:
		transfer.Match = "mismatch"
	}
	result.Transfer = transfer
	if result.Correction != nil {
		for i := range result.Correction.Rounds {
			if test := result.Correction.Rounds[i].Test; test != nil {
				test.Match = test.MatchRevision(current)
			}
		}
	}
	result.FinishMatch = current.match(result.FinishedRevision)
	result.ReviewMatch = result.Review.MatchRevision(current)
	if result.Test != nil {
		result.Test.Match = result.Test.MatchRevision(current)
	}
	result.Acceptance = s.acceptanceLocked(latest, r, result)
	return result, nil
}

func (s *Service) changesTargetLocked(requestID string) (Worker, Request, error) {
	run := s.requests[requestID]
	if run == nil {
		return Worker{}, Request{}, ErrRequestNotFound
	}
	r := run.request
	if !r.finished() {
		return Worker{}, Request{}, errors.New("request has not finished")
	}

	worker := s.failedStarts[r.WorkerID]
	if w, err := s.workerLocked(r.WorkerID); err == nil {
		worker = w.worker
	} else if worker.ID == "" {
		return Worker{}, Request{}, err
	}
	return worker, r, nil
}

func (s *Service) changesHistoryLocked(worker Worker, r Request) RequestChanges {
	requestID := r.RequestID
	ids := []string{requestID}
	if index := slices.Index(worker.RequestIDs, requestID); index >= 0 {
		ids = worker.RequestIDs[:index+1]
	}
	reviewed := LatestReviewedRequest(ids, func(id string) Request {
		if prior := s.requests[id]; prior != nil {
			return prior.request
		}
		return Request{}
	})
	result := RequestChanges{RequiredCases: slices.Clone(worker.RequiredCases), RequestID: requestID, WorkerID: r.WorkerID, FinishedRevision: r.FinishedRevision,
		RequestStatus: r.Status, Check: r.Check.withoutPassedOutput(),
		Correction: s.correctionResultLocked(r), Review: s.reviewPanelLocked(reviewed).snapshot(), ReviewHistory: snapshotReviews(reviewed.ReviewHistory)}
	// Only expose the filtered relative name from a recorded quarantine,
	// never the operation's working directory or a link's destination.
	for _, a := range r.Approvals {
		if a.ItemID == "nested-repository" && a.Kind == "nested repository" && a.State == "denied" && filepath.IsLocal(a.Command) {
			result.Quarantined = append(result.Quarantined, QuarantinedEntry{Path: a.Command, Reason: a.Reason})
		}
	}
	for _, id := range slices.Backward(ids) {
		if prior := s.requests[id]; prior != nil {
			result.Test = prior.request.LatestTest()
			if result.Test != nil {
				break
			}
		}
	}
	return result
}

// LatestReviewedRequest selects the most recent request with a review within the supplied history.
func LatestReviewedRequest(ids []string, lookup func(string) Request) Request {
	for _, id := range slices.Backward(ids) {
		if request := lookup(id); request.Review != nil {
			return request
		}
	}
	return Request{}
}

// MatchRevision compares a recorded test result against an inspected checkout.
func (t TestEvidence) MatchRevision(current RequestRevision) string {
	if t.Result != "passed" && t.Result != "failed" {
		return "unverified"
	}
	if !identifyTestCommand(t.Command).canVerifyCheckout {
		return "unverified"
	}

	return current.match(t.Revision)
}

// LatestTest derives evidence only from a shell tool group. Its exit code
// describes the test itself only for a standalone invocation.
func (r Request) LatestTest() *TestEvidence {
	for i := len(r.ToolGroups) - 1; i >= 0; i-- {
		g := r.ToolGroups[i]
		cmd := g.shellCommand()
		invocation := identifyTestCommand(cmd)
		if !invocation.identified {
			continue
		}

		test := &TestEvidence{RequestID: r.RequestID, TurnID: g.TurnID, ItemID: g.ItemID, Command: cmd,
			StartedAt: g.StartedAt, Result: "unavailable", Revision: g.TestedRevision, Match: "unverified"}
		if test.StartedAt.IsZero() {
			test.RequestStartedAt = r.StartedAt
		}

		diagnostic, _ := r.StepDiagnostic(g)
		if diagnostic.HidesInvocation() {
			test.Command = diagnostic.Command
			if !invocation.canVerifyCheckout {
				test.Revision = RequestRevision{}
			}
		}
		if diagnostic.TestStart != "" {
			test.Revision = RequestRevision{}
			test.StartedAt, test.RequestStartedAt = time.Time{}, r.StartedAt
			return test
		}
		if invocation.standalone && !g.Background && g.ExitCode != nil && (g.Status == completed || g.Status == failed) {
			if *g.ExitCode == 0 && g.Status == completed {
				test.ExitCode = g.ExitCode
				test.Result = "passed"
			} else if *g.ExitCode != 0 {
				test.ExitCode = g.ExitCode
				test.Result = "failed"
			}
		}
		return test
	}
	return nil
}

func shellCommand(kind, call string) string {
	switch kind {
	case "exec":
		return call
	case "bash":
		return strings.TrimPrefix(call, "Bash ")
	default:
		return ""
	}
}

func (r RequestRevision) match(other RequestRevision) string {
	if !r.canMatch() || !other.canMatch() {
		return "unverified"
	}
	if r.Tree != "" && other.Tree != "" {
		if r.Tree == other.Tree {
			return "verified"
		}
		return "stale"
	}

	// Records saved before content trees used HEAD and the changes digest.
	if r.Head != other.Head || r.Changes != other.Changes || r.Unborn != other.Unborn {
		return "stale"
	}
	return "verified"
}

// A snapshot includes the staged and unstaged diffs separately. Moving changes
// between them during capture can invalidate the snapshot even with equal trees.
func (r RequestRevision) sameCapture(other RequestRevision) bool {
	return r == other && r.canMatch()
}

func (r RequestRevision) canMatch() bool {
	return r.Head != "" && !r.Unavailable && !r.TreeUnavailable
}
