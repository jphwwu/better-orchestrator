package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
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
//
// A directory or migration failure stops the restore. A record file
// that cannot be read is skipped, and a worker whose records disagree is
// loaded closed and left as it is; both are reported (history_problems.go).
// A worker that a skipped record names is loaded closed too: without the
// record its history would look complete when the record was its latest.
func (s *Service) restoreHistory() error {
	if !s.historyCheck {
		if err := s.discardHistoryStages(); err != nil {
			return err
		}
		if err := s.finishHistoryWrite(); err != nil {
			return err
		}
	}
	unreadable, err := s.readHistoryRecords()
	if err != nil {
		return err
	}
	excluded, err := s.migrateHistory()
	if err != nil {
		return err
	}
	// Read every file before saving anything. The archive only reads
	// committed files and never reaches this recovery step.
	// Keep the directory's record order when resuming interrupted starts.
	starts := slices.SortedFunc(maps.Keys(s.failedStarts), func(a, b string) int {
		return cmp.Compare(s.failedStarts[a].LatestRequestID, s.failedStarts[b].LatestRequestID)
	})
	broken := make(map[string][]unreadableRecord)
	for _, record := range unreadable {
		owners := 0
		for _, id := range record.workerIDs {
			if s.hasWorkerLocked(id) {
				broken[id] = append(broken[id], record)
				owners++
			}
		}
		if owners == 0 {
			s.reportHistoryProblem(HistoryProblem{Files: []string{record.name}, Reason: record.err.Error()})
		}
	}

	for _, id := range starts {
		w := s.failedStarts[id]
		if records := broken[id]; len(records) > 0 {
			s.setFailedStartAside(w, brokenRecordsError(records), brokenRecordNames(records)...)
		} else if w.StartupPending {
			s.restoreInterruptedStart(w, excluded[id])
		} else if err := excluded[id]; err != nil {
			s.setFailedStartAside(w, err)
		}
	}
	for _, run := range s.workers {
		if records := broken[run.worker.ID]; len(records) > 0 {
			s.setWorkerAside(run, brokenRecordsError(records), brokenRecordNames(records)...)
			continue
		}
		if err := excluded[run.worker.ID]; err != nil {
			s.setWorkerAside(run, err)
			continue
		}
		if err := s.restoreWorker(run); err != nil {
			s.setWorkerAside(run, err)
		}
	}

	s.restoreReviews()
	if err := s.reconcileConversationLabelsLocked(); err != nil {
		log.Printf("Reconcile conversation labels: %v", err)
	}
	s.interruptCorrectionLoops()
	return nil
}

// readHistory reads every record for the archive and the archive cleanup,
// which report unreadable records as errors.
func (s *Service) readHistory() error {
	unreadable, err := s.readHistoryRecords()
	if err != nil {
		return err
	}

	historyErrors := make([]error, 0, len(unreadable))
	for _, record := range unreadable {
		historyErrors = append(historyErrors, fmt.Errorf("%s: %w", record.name, record.err))
	}
	return errors.Join(historyErrors...)
}

// unreadableRecord describes a skipped worker, request or combined record.
// workerIDs come from the filename, the worker's request list or the
// readable part of the record.
type unreadableRecord struct {
	name      string
	err       error
	workerIDs []string
}

func brokenRecordsError(records []unreadableRecord) error {
	reasons := make([]string, 0, len(records))
	for _, record := range records {
		reasons = append(reasons, fmt.Sprintf("record %s cannot be read: %v", record.name, record.err))
	}
	return errors.New(strings.Join(reasons, "; "))
}

func brokenRecordNames(records []unreadableRecord) []string {
	names := make([]string, 0, len(records))
	for _, record := range records {
		names = append(names, record.name)
	}
	return names
}

func (s *Service) hasWorkerLocked(id string) bool {
	if _, found := s.failedStarts[id]; found {
		return true
	}
	return slices.ContainsFunc(s.workers, func(run *workerRun) bool { return run.worker.ID == id })
}

// recordWorkerIDs reads request.worker_id and, in combined records,
// worker.id. It stops at the first invalid or incomplete JSON token.
func recordWorkerIDs(data []byte) []string {
	var ids []string
	add := func(id string) {
		if id != "" && filepath.Base(id) == id && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	// Each open object or array is a frame: name is the key it has in its
	// parent object, key the key of the value being read in it.
	type frame struct {
		object    bool
		name, key string
		awaitsKey bool
	}
	var stack []frame
	valueRead := func() {
		if n := len(stack); n > 0 && stack[n-1].object {
			stack[n-1].awaitsKey = true
		}
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		token, err := decoder.Token()
		if err != nil {
			return ids
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{', '[':
				var name string
				if n := len(stack); n > 0 && stack[n-1].object {
					name = stack[n-1].key
				}
				stack = append(stack, frame{object: delim == '{', name: name, awaitsKey: true})
			default:
				stack = stack[:len(stack)-1]
				valueRead()
			}
			continue
		}
		if len(stack) == 0 {
			return ids
		}

		top := &stack[len(stack)-1]
		text, isString := token.(string)
		if top.object && top.awaitsKey {
			top.key, top.awaitsKey = text, false
			continue
		}
		if isString && len(stack) == 2 && stack[0].object && top.object &&
			(top.name == "worker" && top.key == "id" || top.name == "request" && top.key == "worker_id") {
			add(text)
		}
		valueRead()
	}
}

// restoreInterruptedStart records a start the service stopped during as a
// failed start, and rolls back its checkout or gives an adopted worktree back.
// A start whose records disagree is only marked failed: its checkout and its
// record stay as they are, and a history problem says why. The history
// check acts on no checkout either.
func (s *Service) restoreInterruptedStart(w Worker, excluded error) {
	request := s.requests[w.LatestRequestID]
	run := &workerRun{worker: w, active: request}
	end := run.ending(request, interrupted, nil)
	end.request.Error = "Startup was interrupted before the worker became available."
	// No turn ran, so this time adds no downtime to a duration.
	end.request.FinishedAt = time.Now()
	// The migration probe checks more than startup itself, including
	// correction loops. Respect its decision before touching a checkout.
	err := excluded
	if err == nil {
		err = validateStartingWorker(w)
	}
	if err == nil && !s.historyCheck {
		if w.AdoptedFrom != "" && w.Worktree != nil {
			// A restart was handing this worktree over; it stays the old worker's.
			if rollback := giveBackAdoptedWorktree(&end.worker); rollback != nil {
				appendRequestError(&end.request, fmt.Errorf("give the worktree back to worker %s: %w", w.AdoptedFrom, rollback))
			}
		} else if rollback := s.rollBackStart(&end.worker); rollback != nil {
			appendRequestError(&end.request, fmt.Errorf("roll back interrupted checkout: %w", rollback))
		}
		err = s.endRequest(run, request, end)
		if err == nil {
			return
		}
	}

	// A read-only probe and a start set aside both need the in-memory
	// outcome, without changing the original file.
	s.publishEnd(run, request, end)
	if err != nil {
		s.setFailedStartAside(end.worker, err)
	}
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
	w.worktreeReturned = true
	return nil
}

// closeRecoveredWorker records a closure made during recovery and reports
// whether the worker's record changed. A worker closed before keeps its record:
// one from a build that stored no close time has an unknown one, not now.
func (s *Service) closeRecoveredWorker(w *Worker) bool {
	if w.Closed {
		return false
	}
	w.Closed, w.ClosedAt = true, s.currentTime()
	return true
}

// restoreWorker checks every record of the worker before it changes or
// records anything, so a worker it refuses keeps its records as they are.
func (s *Service) restoreWorker(run *workerRun) error {
	worker := &run.worker
	if err := s.validateWorkerHistory(worker); err != nil {
		return err
	}
	if err := s.validateWorkerRequests(*worker); err != nil {
		return err
	}

	worker.AccountQuota = nil
	if err := s.restoreWorkerUsage(worker); err != nil {
		return fmt.Errorf("restore usage: %w", err)
	}

	worker.Status = ready
	for _, id := range worker.RequestIDs {
		request := s.requests[id]
		for _, approval := range request.request.Approvals {
			s.approvalSequence = max(s.approvalSequence, approval.Sequence)
		}

		end, changed, err := run.recoverOutcome(request)
		if err != nil {
			return err
		}
		if changed {
			if err := s.endRequest(run, request, end); err != nil {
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
	// A restart hands a writer's worktree to its new worker and keeps only
	// that worker's ID (finishRestartLocked).
	handedOver := worker.WorktreeHandedTo != "" && worker.Worktree == nil
	if (worker.Role == writing) != (worker.Worktree != nil || handedOver) {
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

// validateStartingWorker checks the record of a start the service stopped
// during, before recovery rolls back its checkout or gives a worktree back.
func validateStartingWorker(worker Worker) error {
	switch {
	case worker.Role != readOnly && worker.Role != writing:
		return fmt.Errorf("unknown role %q", worker.Role)
	case worker.Role == readOnly && (worker.Worktree != nil || worker.AdoptedFrom != ""):
		return errors.New("worker role and checkout disagree")
	}
	return nil
}

// validateWorkerRequests checks what recovery would otherwise refuse halfway:
// request statuses, correction rounds and review links.
func (s *Service) validateWorkerRequests(worker Worker) error {
	for _, id := range worker.RequestIDs {
		r := s.requests[id].request
		if err := checkRecoverableStatus(r); err != nil {
			return err
		}
		if loop := r.Correction; loop != nil {
			if err := correctionRoundsError(loop, r.RequestID); err != nil {
				return err
			}
		}
		for _, review := range append(slices.Clone(r.ReviewHistory), derefReview(r.Review)...) {
			if review.WriterRequestID != r.RequestID {
				continue
			}
			for _, member := range review.Reviewers {
				if err := s.reviewerLinkError(r.RequestID, member); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func derefReview(review *Review) []Review {
	if review == nil {
		return nil
	}
	return []Review{*review}
}

func checkRecoverableStatus(r Request) error {
	switch r.Status {
	case queued, working, "awaiting approval", "awaiting answer", canceling, completed, failed, canceled, interrupted:
		return nil
	}
	return fmt.Errorf("unknown status %q for request %s", r.Status, r.RequestID)
}

// The archive and set-aside workers use the same proposed end as a
// service restart, without saving it.
func (run *workerRun) recoverOutcome(request *requestRun) (requestEnd, bool, error) {
	end := requestEnd{worker: run.worker, request: request.request}
	if err := checkRecoverableStatus(end.request); err != nil {
		return end, false, err
	}

	changed := !end.request.finished()
	if changed {
		end = run.ending(request, interrupted, nil)
	}

	// Even a finished request can still have pending activity in an old
	// record. Avoid copying the steps of every completed request.
	r := &end.request
	if !slices.ContainsFunc(r.ToolGroups, func(g ToolGroup) bool { return g.Status == toolRunning }) &&
		!slices.ContainsFunc(r.Approvals, func(a Approval) bool { return a.State == "pending" }) &&
		!slices.ContainsFunc(r.Questions, func(q Question) bool { return q.State == "pending" }) &&
		(r.Check == nil || r.Check.Status != checkRunning) {
		return end, changed, nil
	}
	r.ToolGroups = slices.Clone(r.ToolGroups)
	r.Approvals = slices.Clone(r.Approvals)
	r.Questions = slices.Clone(r.Questions)
	recoverStepLimit(r)
	for i := range r.ToolGroups {
		g := &r.ToolGroups[i]
		if g.Status == toolRunning {
			g.Status = interrupted
		}
	}

	if r.Check != nil && r.Check.Status == checkRunning {
		r.Check = r.Check.snapshot()
		r.Check.Status = interrupted
	}

	for i := range r.Approvals {
		a := &r.Approvals[i]
		if a.State == "pending" {
			a.State = "expired"
		}
	}

	for i := range r.Questions {
		if r.Questions[i].State == "pending" {
			r.Questions[i].State = "expired"
			r.Questions[i].EndReason = questionRequestEnded
		}
	}

	return end, true, nil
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
