package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const interrupted = "interrupted"

// Restore only committed records. A crash during atomic replacement can leave
// a temporary state file beside the previous complete request.
func (s *Service) restoreHistory() error {
	if err := s.readHistory(); err != nil {
		return err
	}

	for _, run := range s.workers {
		if err := s.restoreWorker(run); err != nil {
			return fmt.Errorf("worker %s: %w", run.worker.ID, err)
		}
	}

	if err := s.restoreReviews(); err != nil {
		return err
	}
	if err := s.reconcileConversationLabelsLocked(); err != nil {
		log.Printf("Reconcile conversation labels: %v", err)
	}
	return s.interruptCorrectionLoops()
}

func (s *Service) readHistory() error {
	entries, err := os.ReadDir(s.stateDir)
	if err != nil {
		return err
	}

	workers := make(map[string]*workerRun)
	var historyErrors []error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "request_") || !strings.HasSuffix(name, ".json") {
			continue
		}

		if err := s.readHistoryRecord(workers, entry); err != nil {
			historyErrors = append(historyErrors, fmt.Errorf("%s: %w", name, err))
		}
	}

	// Both the running service and the read-only archive expose old reviews as panels.
	for _, run := range s.requests {
		r := &run.request
		s.restoreLegacyReviewer(r.Review, r.Reviewer, workers)
		for i := range r.ReviewHistory {
			s.restoreLegacyReviewer(&r.ReviewHistory[i], r.Reviewer, workers)
		}
	}
	return errors.Join(historyErrors...)
}

func (s *Service) readHistoryRecord(workers map[string]*workerRun, entry os.DirEntry) error {
	if !entry.Type().IsRegular() {
		return errors.New("not a regular history file")
	}

	name := entry.Name()
	data, err := os.ReadFile(filepath.Join(s.stateDir, name))
	if err != nil {
		return err
	}

	var record historyRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return err
	}

	return s.restoreRequest(workers, record, name)
}

func (s *Service) restoreRequest(workers map[string]*workerRun, record historyRecord, name string) error {
	r, worker := record.Request, record.Worker
	r.thinking = record.Thinking
	worker.RunLabel = workerLabel(worker.RunLabel)
	worker.WorkerOwner = WorkerOwner(record.recordedWorkerOwner).normalized()
	// Records from before delivery existed stay delivered even if recovery interrupts them.
	r.finishedSince = record.FinishedSince
	r.delivered = record.Delivered == nil || *record.Delivered

	worker.Runtime = worker.Runtime.orDefault()
	// Requests recorded before the runtime field carry the runtime of their worker.
	if r.Runtime == "" {
		r.Runtime = worker.Runtime
	}
	if r.RequestID+".json" != name || worker.ID == "" || worker.ID != r.WorkerID || filepath.Base(worker.ID) != worker.ID {
		return errors.New("request and worker identities do not match")
	}

	// Records from the single-request implementation predate sender and sequence fields.
	if r.Sequence == 0 && r.Sender == "" {
		r.Sequence, r.Sender = 1, Coordinator
	}

	if r.Sequence < 1 || (r.Sender != Coordinator && r.Sender != User) {
		return errors.New("invalid request sequence or sender")
	}

	if record.Submission != nil {
		if record.Submission.ID == "" || s.submissions[record.Submission.ID] != nil {
			return errors.New("invalid or duplicate submission ID")
		}

		if record.Submission.Role != "" && record.Submission.Profile == "" {
			record.Submission.Runtime = record.Submission.Runtime.orDefault()
		}
		r.submission = record.Submission
	}

	// Archive reads include only provisioned conversations and never recover a start.
	if s.failedStarts == nil && (worker.StartupPending || worker.StartupFailed) {
		return nil
	}

	if worker.StartupPending {
		if err := s.restoreInterruptedStart(&worker, &r); err != nil {
			return err
		}
	}
	if worker.StartupFailed {
		worker.LatestRequestID = r.RequestID
		s.failedStarts[worker.ID] = worker
		request := &requestRun{request: r, done: make(chan struct{})}
		close(request.done)
		s.indexRequestLocked(request)
		return nil
	}

	run := workers[worker.ID]
	if run == nil {
		run = &workerRun{wake: make(chan struct{}, 1), resumeStoredSession: true}
		workers[worker.ID] = run
		s.workers = append(s.workers, run)
	}

	ids := append(run.worker.RequestIDs, r.RequestID)
	// Closure is permanent, even if an archive read spans several request replacements.
	closed := run.worker.Closed || worker.Closed
	closeReason := cmp.Or(run.worker.CloseReason, worker.CloseReason)
	closedBy := cmp.Or(run.worker.ClosedBy, worker.ClosedBy)
	latest := s.requests[run.worker.LatestRequestID]
	if latest == nil || latest.request.Sequence < r.Sequence {
		worker.keepNewerNativeSessions(run.worker)
		run.worker = worker
		run.worker.LatestRequestID = r.RequestID
	} else {
		run.worker.keepNewerNativeSessions(worker)
	}

	run.worker.RequestIDs = ids
	run.worker.Closed, run.worker.ClosedBy, run.worker.CloseReason = closed, closedBy, closeReason

	request := &requestRun{request: r, done: make(chan struct{})}
	close(request.done)
	s.indexRequestLocked(request)

	return nil
}

func (w *Worker) keepNewerNativeSessions(other Worker) {
	if other.NativeSessionRevision > w.NativeSessionRevision {
		w.NativeSessionRevision = other.NativeSessionRevision
		w.NativeSessionID = other.NativeSessionID
		w.AbandonedSessionIDs = other.AbandonedSessionIDs
	}
}

func (s *Service) restoreInterruptedStart(worker *Worker, request *Request) error {
	worker.StartupPending, worker.StartupFailed = false, true
	worker.Status, worker.LatestActivity = interrupted, "Start interrupted"
	request.Status, request.FinishedAt = interrupted, time.Now()
	request.Error = "Startup was interrupted before the worker became available."

	if worker.AdoptedFrom != "" && worker.Worktree != nil {
		// A restart was handing this worktree over; it stays the old worker's.
		if err := giveBackAdoptedWorktree(worker); err != nil {
			appendStartupError(request, fmt.Errorf("give the worktree back to worker %s: %w", worker.AdoptedFrom, err))
		}
	} else if err := s.rollBackStart(worker); err != nil {
		appendStartupError(request, fmt.Errorf("roll back interrupted checkout: %w", err))
	}

	return s.persist(*worker, *request)
}

// giveBackAdoptedWorktree returns the worktree an interrupted restart start
// adopted to the worker it came from, and clears it from the failed start.
// It only rewrites an owner file that names the failed start or its source.
func giveBackAdoptedWorktree(w *Worker) error {
	owner, err := os.ReadFile(filepath.Join(w.Worktree.GitDir, worktreeOwnerFile))
	if err != nil {
		return err
	}
	switch string(owner) {
	case w.AdoptedFrom:
	case w.ID:
		if err := adoptWorktree(*w.Worktree, w.AdoptedFrom); err != nil {
			return err
		}
	default:
		return fmt.Errorf("the worktree belongs to worker %s", owner)
	}

	w.Worktree = nil
	return nil
}

func (s *Service) restoreWorker(run *workerRun) error {
	worker := &run.worker
	if err := s.validateWorkerHistory(worker); err != nil {
		return err
	}

	worker.AccountQuota = nil
	if err := s.restoreWorkerUsage(worker); err != nil {
		return fmt.Errorf("restore usage: %w", err)
	}

	worker.Status = ready
	for _, id := range worker.RequestIDs {
		r := &s.requests[id].request
		for _, approval := range r.Approvals {
			s.approvalSequence = max(s.approvalSequence, approval.Sequence)
		}

		changed, err := recoverOutcome(r)
		if err != nil {
			return err
		}
		if changed {
			if err := s.persist(*worker, *r); err != nil {
				return err
			}
		}
	}

	worker.LatestActivity = finishedRequestActivity(s.requests[worker.LatestRequestID].request.Status)

	return nil
}

func (s *Service) validateWorkerHistory(worker *Worker) error {
	if worker.Role != readOnly && worker.Role != writing {
		return fmt.Errorf("unknown role %q", worker.Role)
	}
	if (worker.Role == writing) != (worker.Worktree != nil) {
		return errors.New("worker role and checkout disagree")
	}

	ids := worker.RequestIDs
	slices.SortFunc(ids, func(a, b string) int {
		return s.requests[a].request.Sequence - s.requests[b].request.Sequence
	})
	for i, id := range ids {
		if s.requests[id].request.Sequence != i+1 {
			return fmt.Errorf("missing or duplicate sequence at request %s", id)
		}
	}

	return nil
}

func recoverOutcome(r *Request) (bool, error) {
	changed := false
	switch r.Status {
	case queued:
		r.Error = "No start or outcome was recorded for this queued request."
		r.Status = interrupted
		changed = true
	case working, "awaiting approval", "awaiting answer", canceling:
		r.Error = "No final outcome was recorded. Inspect partial changes before retrying."
		r.Status = interrupted
		changed = true
	case completed, failed, canceled, interrupted:
	default:
		return false, fmt.Errorf("unknown status %q for request %s", r.Status, r.RequestID)
	}

	for i := range r.ToolGroups {
		g := &r.ToolGroups[i]
		if g.Status == toolRunning {
			g.Status = interrupted
			changed = true
		}
	}

	if r.Check != nil && r.Check.Status == checkRunning {
		r.Check.Status = interrupted
		changed = true
	}

	for i := range r.Approvals {
		a := &r.Approvals[i]
		if a.State == "pending" {
			a.State = "expired"
			changed = true
		}
	}

	for i := range r.Questions {
		if r.Questions[i].State == "pending" {
			r.Questions[i].State = "expired"
			r.Questions[i].EndReason = questionRequestEnded
			changed = true
		}
	}

	return changed, nil
}

// A new ephemeral thread receives prior outcomes as a historical message.
// Tool calls in that message are plain text and never submitted for execution.
func (s *Service) conversationBefore(run *workerRun, sequence int) string {
	if sequence <= 1 {
		return ""
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	const recentRequests = 8
	const recentGroups = 2
	// The requests that ran before this one: the earlier ones, and the later
	// ones a message with delivery interrupt ran ahead of the queue. A queued
	// request has not run.
	var ids []string
	for _, id := range run.worker.RequestIDs {
		r := s.requests[id].request
		if r.Sequence < sequence && r.Status != queued || r.Sequence > sequence && r.finished() && !r.StartedAt.IsZero() {
			ids = append(ids, id)
		}
	}
	ids = ids[max(0, len(ids)-recentRequests):]
	var history strings.Builder
	history.WriteString("Excerpts from this worker's prior conversation for reference. Only act on the new request. An interrupted operation may already have changed files.\n")
	for _, id := range ids {
		r := s.requests[id].request
		fmt.Fprintf(&history, "\n%s [%s] %s\n", r.Sender, r.Status, excerpt(r.Task))
		for _, message := range r.SentNow {
			fmt.Fprintf(&history, "Message from the %s during the work: %s\n", message.Sender, excerpt(message.Text))
		}
		for _, g := range r.ToolGroups[max(0, len(r.ToolGroups)-recentGroups):] {
			fmt.Fprintf(&history, "Tool [%s] %s\nOutput: %s\n", g.Status, excerpt(g.Call), excerpt(g.Output))
		}

		if r.Reply != "" {
			fmt.Fprintf(&history, "Worker reply: %s\n", excerpt(r.Reply))
		}

		if r.Error != "" {
			fmt.Fprintf(&history, "Outcome: %s\n", excerpt(r.Error))
		}
	}

	return history.String()
}

func excerpt(value string) string {
	const limit = 512
	if len(value) <= limit {
		return value
	}

	start := len(value) - limit
	for !utf8.RuneStart(value[start]) {
		start++
	}

	return "…" + value[start:]
}
