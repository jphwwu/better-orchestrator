package core

import "fmt"

const cleanAfterVerification = "clean after verification"

type VerifierSpec struct {
	Runtime Runtime `json:"runtime" jsonschema:"Verifier runtime: codex, opencode, claude-code or copilot"`
	Model   string  `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version"`
	Effort  string  `json:"effort,omitempty"`
}

func (v VerifierSpec) reviewerSpec() ReviewerSpec {
	return ReviewerSpec{Runtime: v.Runtime, Model: v.Model, Effort: v.Effort}
}

type FindingVerification struct {
	VerifierSpec
	RequestID string `json:"request_id,omitempty"`
	WorkerID  string `json:"worker_id,omitempty"`
	// MalformedReplies are the verifier's replies without readable decisions,
	// as for a reviewer (ReviewerResult).
	MalformedReplies []string `json:"malformed_replies,omitempty"`
	Status           string   `json:"status"`
	Reason           string   `json:"reason,omitempty"`
}

func (r *Review) verifies(requestID string) bool {
	return r != nil && r.Verification != nil && requestID != "" && r.Verification.RequestID == requestID
}

func (s *Service) startVerificationLocked(writer Worker, parent *requestRun, root *requestRun) error {
	panel := parent.request.Review
	snapshot := parent.verificationSnapshot
	parent.verificationSnapshot = nil
	v := panel.Verification
	reviewTask, _ := s.reviewTaskLocked(writer, parent.request)
	task, err := panel.verificationTask(reviewTask)
	if err != nil {
		return err
	}
	run := s.newReviewWorker(writer, parent.request.RequestID, v.reviewerSpec(), "verifier", "Verification of ")
	run.worker.LatestActivity = "Starting finding verification"
	request := s.newRequest(run.worker, reviewReadPathsPrompt(run.worker)+task, Coordinator, submission{}, ReviewerOptions{})
	v.WorkerID, v.RequestID, v.Status = run.worker.ID, request.request.RequestID, reviewPending
	panel.Status = reviewPending
	request.request.Review = panel.snapshot()
	if root != nil {
		request.request.CorrectionRootID = root.request.RequestID
	}

	// Record the link first so recovery never schedules a second verifier.
	if err := s.checkpoint(&parent.request); err != nil {
		request.cancel()
		panel.verificationIncomplete(err.Error())
		return err
	}
	if err := s.recordStartLocked(run, request); err != nil {
		v.WorkerID, v.RequestID = "", ""
		panel.verificationIncomplete(err.Error())
		return s.checkpoint(&parent.request)
	}
	go s.startWorker(run, run.worker, request, nil, snapshot)
	return nil
}

func (r *Review) verificationIncomplete(reason string) {
	r.Status = reviewFindings
	r.Verification.Status, r.Verification.Reason = reviewIncomplete, reason
}

// Reviewer records retain their original findings. The verifier's record
// carries the annotated panel, including if the writer update was interrupted.
func (s *Service) restoreVerification(panel *Review) error {
	v := panel.Verification
	if v == nil {
		return nil
	}
	if panel.Status != reviewFindings {
		panel.Verification = nil
		return nil
	}
	child := s.requests[v.RequestID]
	if child == nil {
		if v.Status != reviewIncomplete {
			panel.verificationIncomplete("Finding verification was interrupted before startup.")
		}
		return nil
	}

	r := &child.request
	if !r.Review.verifies(r.RequestID) || r.Review.WriterRequestID != panel.WriterRequestID || r.WorkerID != v.WorkerID ||
		r.Review.Verification.WorkerID != r.WorkerID || r.Review.ReviewerRequestID != panel.ReviewerRequestID || r.Review.Revision != panel.Revision {
		return fmt.Errorf("invalid verifier link for %s", panel.WriterRequestID)
	}
	w := s.failedStarts[v.WorkerID]
	run, err := s.workerLocked(v.WorkerID)
	if err == nil {
		w = run.worker
	}
	if w.ReviewOf != panel.WriterRequestID || w.Role != readOnly {
		return fmt.Errorf("invalid verifier for %s", panel.WriterRequestID)
	}
	if s.setAside[w.ID] {
		return nil
	}
	if !s.historyCheck {
		s.removeReviewSnapshot(w)
	}
	if r.Review.Verification.Status == reviewPending {
		r.Review.verificationIncomplete("Finding verification was interrupted.")
		// The snapshot is gone, so the verifier is closed even when the
		// write below fails.
		s.closeRecoveredWorker(&w)
		if run != nil {
			run.worker = w
		} else {
			s.failedStarts[w.ID] = w
		}
		if err := s.writeRecord(w, *r); err != nil {
			return err
		}
	}
	dismissals := panel.Dismissals
	*panel = *r.Review.snapshot()
	panel.Dismissals = dismissals
	return nil
}
