package core

import (
	"bytes"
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
//
// Only a state directory that cannot be read stops the restore. A record file
// that cannot be read is skipped, and a worker whose records disagree is
// loaded closed and left as it is; both are reported (history_problems.go).
// A worker that a skipped record names is loaded closed too: without the
// record its history would look complete when the record was its latest.
func (s *Service) restoreHistory() error {
	unreadable, err := s.readHistoryRecords()
	if err != nil {
		return err
	}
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

	for _, run := range s.workers {
		if records := broken[run.worker.ID]; len(records) > 0 {
			s.setWorkerAside(run, brokenRecordsError(records), brokenRecordNames(records)...)
			continue
		}
		if err := s.restoreWorker(run); err != nil {
			s.setWorkerAside(run, err)
		}
	}
	for id, records := range broken {
		if w, found := s.failedStarts[id]; found && !s.setAside[id] {
			s.setFailedStartAside(w, brokenRecordsError(records), brokenRecordNames(records)...)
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

// unreadableRecord is a request record file the history skipped.
// workerIDs are the workers it names, as far as it can be read.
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

// recordWorkerIDs returns the workers a request record names: its worker's
// ID and its request's worker ID. A record cut off or otherwise not valid
// JSON is read up to where it breaks.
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

// readHistoryRecords reads the request records of the state directory. It
// fails only when the directory cannot be read.
func (s *Service) readHistoryRecords() ([]unreadableRecord, error) {
	entries, err := os.ReadDir(s.stateDir)
	if err != nil {
		return nil, err
	}

	histories := make(map[string]*workerHistory)
	var unreadable []unreadableRecord
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "request_") || !strings.HasSuffix(name, ".json") {
			continue
		}

		if workerIDs, err := s.readHistoryRecord(histories, entry); err != nil {
			unreadable = append(unreadable, unreadableRecord{name: name, err: err, workerIDs: workerIDs})
		}
	}

	// Validate the stored latest request only once all its worker's files are in.
	workers := make(map[string]*workerRun, len(histories))
	for id, history := range histories {
		history.restore()
		workers[id] = history.run
	}

	// Both the running service and the read-only archive expose old reviews as panels.
	for _, run := range s.requests {
		r := &run.request
		s.restoreLegacyReviewer(r.Review, r.Reviewer, workers)
		for i := range r.ReviewHistory {
			s.restoreLegacyReviewer(&r.ReviewHistory[i], r.Reviewer, workers)
		}
	}
	return unreadable, nil
}

// readHistoryRecord restores one request record. When it fails, it returns
// the workers the record names, as far as it can be read.
func (s *Service) readHistoryRecord(histories map[string]*workerHistory, entry os.DirEntry) ([]string, error) {
	if !entry.Type().IsRegular() {
		return nil, errors.New("not a regular history file")
	}

	name := entry.Name()
	data, err := os.ReadFile(filepath.Join(s.stateDir, name))
	if err != nil {
		return nil, err
	}

	var record historyRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return recordWorkerIDs(data), err
	}

	if err := s.restoreRequest(histories, record, name); err != nil {
		return recordWorkerIDs(data), err
	}
	return nil, nil
}

func (s *Service) restoreRequest(histories map[string]*workerHistory, record historyRecord, name string) error {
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

	s.workerRevision = max(s.workerRevision, record.WorkerRevision)
	var setAside error
	if worker.StartupPending {
		setAside = s.restoreInterruptedStart(&worker, &r)
	}
	if worker.StartupFailed {
		worker.LatestRequestID = r.RequestID
		s.failedStarts[worker.ID] = worker
		request := &requestRun{request: r, done: make(chan struct{})}
		close(request.done)
		s.indexRequestLocked(request)
		if setAside != nil {
			s.setFailedStartAside(worker, setAside)
		}
		return nil
	}

	history := histories[worker.ID]
	if history == nil {
		history = &workerHistory{run: &workerRun{wake: make(chan struct{}, 1), resumeStoredSession: true}, saves: make(map[string]workerSave)}
		histories[worker.ID] = history
		s.workers = append(s.workers, history.run)
	}
	history.add(r.RequestID, workerSave{
		worker: worker, sequence: r.Sequence, queued: record.Request.Status == queued,
		revision: record.WorkerRevision, requests: record.WorkerRequests,
	})

	request := &requestRun{request: r, done: make(chan struct{})}
	close(request.done)
	s.indexRequestLocked(request)

	return nil
}

// workerSave is the worker as one of its request records holds it.
type workerSave struct {
	worker   Worker
	sequence int
	queued   bool
	revision uint64
	requests int
}

// workerHistory collects the saves of one worker by request ID until all its
// records are read. An interrupt can have the highest sequence and still run
// before the worker's latest request.
type workerHistory struct {
	run             *workerRun
	saves           map[string]workerSave
	newest, highest string
}

func (h *workerHistory) add(id string, save workerSave) {
	h.run.worker.RequestIDs = append(h.run.worker.RequestIDs, id)
	h.run.worker.keepClosureAndSessions(save.worker)
	h.saves[id] = save
	if h.newest == "" || save.revision > h.saves[h.newest].revision {
		h.newest = id
	}
	if h.highest == "" || save.sequence > h.saves[h.highest].sequence {
		h.highest = id
	}
}

func (h *workerHistory) restore() {
	save, highest := h.saves[h.newest], h.saves[h.highest]
	if save.revision == 0 || save.requests < highest.sequence {
		// A build without revisions wrote the newest requests. The highest
		// sequence names the request that ends the queue, whose record
		// carries later changes such as a model, a name or a claim. Only
		// while that one is queued can an interrupt ahead of it have given
		// the worker to another conversation; a claim waits for its end.
		save = highest
		if last, ok := h.saves[highest.worker.LatestRequestID]; ok {
			save = last
			if owner := highest.worker.OwnerID; last.queued && owner != "" && owner != last.worker.OwnerID {
				save.worker.WorkerOwner = highest.worker.WorkerOwner
			}
		}
	}

	latest := save.worker.LatestRequestID
	if _, ok := h.saves[latest]; !ok {
		latest = h.highest
	}
	w := save.worker
	w.LatestRequestID, w.RequestIDs = latest, h.run.worker.RequestIDs
	w.keepClosureAndSessions(h.run.worker)
	h.run.worker, h.saves = w, nil
}

func (w *Worker) keepClosureAndSessions(other Worker) {
	// Closure is permanent, even if an archive read spans several request replacements.
	w.Closed = w.Closed || other.Closed
	w.CloseReason = cmp.Or(w.CloseReason, other.CloseReason)
	w.ClosedBy = cmp.Or(w.ClosedBy, other.ClosedBy)
	w.ClosedAt = cmp.Or(w.ClosedAt, other.ClosedAt)
	if other.NativeSessionRevision > w.NativeSessionRevision {
		w.NativeSessionRevision = other.NativeSessionRevision
		w.NativeSessionID = other.NativeSessionID
		w.AbandonedSessionIDs = other.AbandonedSessionIDs
	}
}

// restoreInterruptedStart records a start the service stopped during as a
// failed start, and rolls back its checkout or gives an adopted worktree back.
// A start whose records disagree is only marked failed: its checkout and its
// record stay as they are, and the returned error says why. The history
// check acts on no checkout either.
func (s *Service) restoreInterruptedStart(worker *Worker, request *Request) error {
	inconsistent := validateStartingWorker(*worker)
	worker.StartupPending, worker.StartupFailed = false, true
	worker.Status, worker.LatestActivity = interrupted, "Start interrupted"
	request.Status, request.FinishedAt = interrupted, time.Now()
	request.Error = "Startup was interrupted before the worker became available."
	if inconsistent != nil || s.historyCheck {
		return inconsistent
	}

	if worker.AdoptedFrom != "" && worker.Worktree != nil {
		// A restart was handing this worktree over; it stays the old worker's.
		if err := giveBackAdoptedWorktree(worker); err != nil {
			appendRequestError(request, fmt.Errorf("give the worktree back to worker %s: %w", worker.AdoptedFrom, err))
		}
	} else if err := s.rollBackStart(worker); err != nil {
		appendRequestError(request, fmt.Errorf("roll back interrupted checkout: %w", err))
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

func recoverOutcome(r *Request) (bool, error) {
	if err := checkRecoverableStatus(*r); err != nil {
		return false, err
	}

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
