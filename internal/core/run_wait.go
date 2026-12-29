package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// RunBundleBudget bounds the JSON of the entries of one bundle a wait for a
// run returns, so an MCP client takes the whole answer. Entries beyond it
// stay for the next bundle.
const RunBundleBudget = 16000

// runBundleStorageBudget leaves room for the bundle's metadata in its file.
// Tests lower it to exercise the stored JSON budget with small tool outputs.
var runBundleStorageBudget = bundleFileLimit / 2

// runReplyExcerpt is the length in characters of the reply a run bundle's
// entry carries; request_status has the whole text.
const runReplyExcerpt = 2000

// MaxRunDebounceSeconds bounds the debounce of a wait.
const MaxRunDebounceSeconds = 600

// MaxRunWaitTimeoutSeconds bounds the timeout of a wait for a run: one day.
const MaxRunWaitTimeoutSeconds = 86400

var (
	// ErrNoRunWorkers refuses a wait for a run label that no worker of the
	// conversation has, closed workers included.
	ErrNoRunWorkers = errors.New("no worker of this conversation has the run label")
	// ErrNoSessionWorkers refuses a private session's wait before it started
	// any worker.
	ErrNoSessionWorkers = errors.New("this session has no workers")
	// ErrRunWaitInput refuses a wait for a run whose debounce or timeout is
	// out of range.
	ErrRunWaitInput = errors.New("invalid wait for a run")
)

// RunWaitInput is a wait for a run as clients send it. Without RunLabel it
// covers all of the caller's workers. The service's default debounce is 0,
// so a client that sends none does not wait for it.
type RunWaitInput struct {
	RunLabel        string `json:"run_label,omitempty"`
	UntilQuiescent  bool   `json:"until_quiescent,omitempty"`
	DebounceSeconds int    `json:"debounce_seconds,omitempty"`
	TimeoutSeconds  int    `json:"timeout_seconds,omitempty"`
	Ack             string `json:"ack,omitempty"`
	// Brief budgets for one-line output and includes the step counts it needs.
	Brief bool `json:"brief,omitempty"`
	// ProgressChecks opts the calling build into tool inactivity notices.
	ProgressChecks bool `json:"progress_checks,omitempty"`
}

// validate checks the debounce and the timeout. WaitRun calls it, the one
// boundary every client's wait passes.
func (input RunWaitInput) validate() error {
	if input.DebounceSeconds < 0 || input.DebounceSeconds > MaxRunDebounceSeconds {
		return fmt.Errorf("%w: debounce_seconds must be between 0 and %d", ErrRunWaitInput, MaxRunDebounceSeconds)
	}
	if input.TimeoutSeconds < 0 || input.TimeoutSeconds > MaxRunWaitTimeoutSeconds {
		return fmt.Errorf("%w: timeout_seconds must be between 0 and %d", ErrRunWaitInput, MaxRunWaitTimeoutSeconds)
	}
	return nil
}

// RunBundle is what a wait for a run returns: a delivery bundle of compact
// entries. A return without entries has no bundle ID and needs no ack.
type RunBundle struct {
	BundleID string `json:"bundle_id,omitempty"`
	// Repeat marks a bundle sent before; its entries are those of the first
	// send.
	Repeat bool `json:"repeat,omitempty"`
	// More says that entries beyond the byte budget wait for the next call.
	More bool `json:"more,omitempty"`
	// Quiescent says the calling wait's scope has no busy workers at return.
	Quiescent bool       `json:"quiescent"`
	WokeFor   string     `json:"woke_for"`
	RunLabel  string     `json:"run_label,omitempty"`
	Entries   []RunEntry `json:"entries"`
	// Busy names the workers that keep the calling wait's scope busy at return.
	Busy []RunBusy `json:"busy,omitempty"`
}

// RunEntry is the compact form of a finished request, a question or a stall
// in a run bundle; request_status has everything else. A reviewer's or
// verifier's request is listed in its writer's entry (Reviews), or, when it
// ends after the writer's entry went out, as an update entry of its own
// (UpdateOf names the writer's request).
type RunEntry struct {
	RequestWorktreeOutcome
	RequestID  string `json:"request_id"`
	WorkerID   string `json:"worker_id"`
	WorkerName string `json:"worker_name,omitempty"`
	RunLabel   string `json:"run_label,omitempty"`
	// UpdateOf and Kind (review or verification) mark an update entry.
	UpdateOf       string         `json:"update_of,omitempty"`
	Kind           string         `json:"kind,omitempty"`
	Status         string         `json:"status"`
	Reply          string         `json:"reply,omitempty"`
	ReplyTruncated bool           `json:"reply_truncated,omitempty"`
	Error          string         `json:"error,omitempty"`
	Incomplete     bool           `json:"incomplete,omitempty"`
	WIPCommit      string         `json:"wip_commit,omitempty"`
	WIPMessage     string         `json:"wip_message,omitempty"`
	Check          string         `json:"check,omitempty"`
	Review         *RunReview     `json:"review,omitempty"`
	ReviewOutcome  string         `json:"review_outcome,omitempty"`
	Reviews        []string       `json:"reviews,omitempty"`
	AwaitingAnswer bool           `json:"awaiting_answer,omitempty"`
	Questions      []Question     `json:"questions,omitempty"`
	Stalled        *Stall         `json:"stalled,omitempty"`
	ProgressCheck  *ProgressCheck `json:"progress_check,omitempty"`
	// Cost is the one-line cost summary of the request: its sum with the
	// reviews, verifiers and correction rounds that roll up into it, else
	// its own record. "not reported" when the runtime reported nothing;
	// request_status has the record and the sum.
	Cost string `json:"cost,omitempty"`
	// StepSummary is present when the request has failure details, and
	// always in a brief wait, whose line shows the step counts.
	StepSummary *StepSummary `json:"step_summary,omitempty"`
}

// RunReview is the compact verdict of a review or verification.
type RunReview struct {
	Status   string `json:"status"`
	Findings int    `json:"findings,omitempty"`
}

// runScope selects the workers a wait covers: the owner's (in a private
// session all of the session's), with the run label or with any.
type runScope struct {
	owner   string
	private bool
	label   string
}

// A private service has one session. Shared results require an identified
// conversation that still owns the worker, including at confirmation time.
func (scope runScope) owns(w Worker) bool {
	return scope.owner != "" && (scope.private || w.OwnerID == scope.owner)
}

// deliveryWait is one wait for any reply or for a run.
type deliveryWait struct {
	scope runScope
	// run marks a wait for a run: it returns when the run is quiescent and
	// its entries are compact and bounded by the byte budget.
	run            bool
	brief          bool
	untilQuiescent bool
	debounce       time.Duration
	timeout        time.Duration
	ack            string
	progressChecks bool
}

// deliveryReturn is what a wait returns before its form for the client.
type deliveryReturn struct {
	id        string
	repeat    bool
	brief     bool
	statuses  []RequestStatus
	more      bool
	quiescent bool
	wokeFor   string
	busy      []RunBusy
}

// bundleUnit is one entry of a bundle: a finished request with the reviewer
// and verifier requests folded into it, a question or a stall.
type bundleUnit struct {
	key      string
	kind     string
	statuses []RequestStatus
	entries  ackEntries
	// finishedAt is when a finished request ended; it starts the debounce.
	finishedAt time.Time
}

// WaitRun waits for a run (glossary: Quiescent run). It applies the ack,
// returns an unconfirmed bundle the run covers again, and otherwise returns
// the run's new finished requests, questions and stalls once the run is
// quiescent, at once on a question, stall, rate limit or failure, and
// without until_quiescent on any event after the debounce. A private
// session's owner is its session ID and the wait covers all of its workers.
func (s *Service) WaitRun(ctx context.Context, owner string, private bool, input RunWaitInput) (RunBundle, error) {
	if err := input.validate(); err != nil {
		return RunBundle{}, err
	}
	if owner == "" {
		return RunBundle{}, ErrNoConversation
	}
	label := workerLabel(input.RunLabel)
	if input.RunLabel != "" && label == "" {
		return RunBundle{}, fmt.Errorf("%w: run_label must have visible text", ErrRunWaitInput)
	}
	input.RunLabel = label

	s.mu.Lock()
	defer s.mu.Unlock()
	returned, err := s.waitDeliveryLocked(ctx, deliveryWait{
		scope: runScope{owner: owner, private: private, label: input.RunLabel}, run: true, brief: input.Brief, untilQuiescent: input.UntilQuiescent,
		debounce: time.Duration(input.DebounceSeconds) * time.Second, timeout: time.Duration(input.TimeoutSeconds) * time.Second, ack: input.Ack,
		progressChecks: input.ProgressChecks,
	})
	if err != nil {
		return RunBundle{}, err
	}

	entries := compactEntries(returned.statuses, input.Brief || returned.brief)
	if input.Brief {
		for i := range entries {
			entries[i].WorkerName = shortRunLine(entries[i].WorkerName)
			entries[i].Error = shortRunLine(entries[i].Error)
			reply := shortRunLine(entries[i].Reply)
			entries[i].ReplyTruncated = entries[i].ReplyTruncated || reply != entries[i].Reply
			entries[i].Reply = reply
		}
	} else if returned.brief {
		fitFullRepeat(entries)
	}
	return RunBundle{BundleID: returned.id, Repeat: returned.repeat, More: returned.more, Quiescent: returned.quiescent,
		WokeFor: returned.wokeFor, RunLabel: input.RunLabel, Entries: entries, Busy: returned.busy}, nil
}

// waitDeliveryLocked is the order of every wait for any reply or for a run:
// apply the ack, return an unconfirmed bundle in scope, collect new entries,
// and only then refuse a wait that covers no worker.
func (s *Service) waitDeliveryLocked(ctx context.Context, wait deliveryWait) (deliveryReturn, error) {
	owner := wait.scope.owner
	if err := s.confirmAckLocked(wait.scope, wait.ack); err != nil {
		return deliveryReturn{}, err
	}
	var deadline time.Time
	if wait.timeout > 0 {
		deadline = s.currentTime().Add(wait.timeout)
		s.afterFunc(wait.timeout, s.notifyDelivery)
	}

	var debounceScheduled time.Time
	for {
		if err := s.waitContextError(ctx); err != nil {
			return deliveryReturn{}, err
		}
		if bundle := s.unconfirmedBundleLocked(owner, wait.scope.label); bundle != nil {
			if !wait.progressChecks && slices.ContainsFunc(bundle.Content, func(status RequestStatus) bool { return status.ProgressCheck != nil }) {
				return deliveryReturn{}, ErrProgressCheckClient
			}
			returned := deliveryReturn{id: bundle.ID, repeat: true, brief: bundle.Brief, statuses: slices.Clone(bundle.Content), more: bundle.More, wokeFor: WokeForRepeat}
			for i := range returned.statuses {
				status := &returned.statuses[i]
				status.RequestWorktreeOutcome = status.displayWorktreeOutcome()
			}
			s.markResolvedProgressChecksLocked(returned.statuses)
			if wait.run {
				verdict := quiescence(s.runStateLocked(wait.scope, nil))
				returned.quiescent, returned.busy = verdict.Quiet, verdict.Busy
			}
			return returned, nil
		}

		found := s.collectUnitsLocked(wait.scope, wait.progressChecks)
		units := found.units
		var verdict runVerdict
		if wait.run {
			verdict = quiescence(s.runStateLocked(wait.scope, units))
		} else {
			verdict.Wake = quiescence(runState{Events: unitKinds(units)}).Wake
		}

		var woke string
		switch {
		case verdict.Wake != "":
			woke = verdict.Wake
		case wait.run && verdict.Quiet && (wait.untilQuiescent || !found.open):
			// Without until_quiescent a quiescent run is no event: the wait
			// blocks like wait --any, unless no open worker is left to end one.
			woke = WokeForQuiescent
		case wait.run && !deadline.IsZero() && !s.currentTime().Before(deadline):
			woke = WokeForTimeout
		case len(units) != 0 && !wait.untilQuiescent:
			due := s.debounceEndLocked(units, wait.debounce)
			if !s.currentTime().Before(due) {
				woke = WokeForEvent
			} else if !due.Equal(debounceScheduled) {
				debounceScheduled = due
				s.afterFunc(due.Sub(s.currentTime()), s.notifyDelivery)
			}
		}

		if err := refusal(wait, found); err != nil {
			return deliveryReturn{}, err
		}
		if woke != "" {
			return s.issueDeliveryLocked(wait, units, woke, verdict)
		}

		s.waitForDeliveryChangeOrLocked(ctx, found.wake)
	}
}

// refusal refuses a wait that covers no worker: a wait for any reply with
// nothing to return and no open worker, a wait for a run label no worker of
// the caller has (closed ones count).
func refusal(wait deliveryWait, found collectedUnits) error {
	switch {
	case !wait.run:
		if len(found.units) == 0 && !found.open {
			return ErrNoOwnedWorkers
		}
	case found.covered:
	case wait.scope.label != "":
		return fmt.Errorf("%w: %s", ErrNoRunWorkers, wait.scope.label)
	case wait.scope.private:
		return ErrNoSessionWorkers
	default:
		return ErrNoOwnedWorkers
	}
	return nil
}

// notifyDelivery wakes the waits, for a timer of a debounce or a timeout.
func (s *Service) notifyDelivery() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifyDeliveryLocked()
}

// debounceEndLocked is when a return of finished requests is due: the
// debounce after the first of them ended. A leftover of the byte budget and
// a request without an end time are due at once.
func (s *Service) debounceEndLocked(units []bundleUnit, debounce time.Duration) time.Time {
	if debounce <= 0 {
		return time.Time{}
	}
	var first time.Time
	for _, unit := range units {
		if s.bundleLeftovers[unit.key] || unit.finishedAt.IsZero() {
			return time.Time{}
		}
		if first.IsZero() || unit.finishedAt.Before(first) {
			first = unit.finishedAt
		}
	}
	return first.Add(debounce)
}

func unitKinds(units []bundleUnit) []string {
	kinds := make([]string, 0, len(units))
	for _, unit := range units {
		kinds = append(kinds, unit.kind)
	}
	return kinds
}

// issueDeliveryLocked returns the units as a new bundle. A wait for a run
// takes the most urgent units first, up to the byte budget; the others stay
// for the next wait, which returns them without debounce. A return without
// entries gets no ID and is not recorded.
func (s *Service) issueDeliveryLocked(wait deliveryWait, units []bundleUnit, woke string, verdict runVerdict) (deliveryReturn, error) {
	returned := deliveryReturn{wokeFor: woke}
	if wait.run {
		returned.quiescent = verdict.Quiet
		if !verdict.Quiet {
			returned.busy = verdict.Busy
		}
		slices.SortStableFunc(units, func(a, b bundleUnit) int { return urgency(a.kind) - urgency(b.kind) })
		var leftover []bundleUnit
		units, leftover = withinBudget(units, wait.brief)
		returned.more = len(leftover) != 0
		if s.bundleLeftovers == nil {
			s.bundleLeftovers = make(map[string]bool)
		}
		for _, unit := range leftover {
			s.bundleLeftovers[unit.key] = true
		}
	}

	var entries ackEntries
	for _, unit := range units {
		returned.statuses = append(returned.statuses, unit.statuses...)
		entries.Results = append(entries.Results, unit.entries.Results...)
		entries.Questions = append(entries.Questions, unit.entries.Questions...)
		entries.Stalls = append(entries.Stalls, unit.entries.Stalls...)
		entries.ProgressChecks = append(entries.ProgressChecks, unit.entries.ProgressChecks...)
		delete(s.bundleLeftovers, unit.key)
	}
	if entries.empty() {
		return returned, nil
	}

	bundle, err := s.issueBundleLocked(wait, entries, returned)
	if err != nil {
		return deliveryReturn{}, err
	}
	returned.id = bundle.ID
	return returned, nil
}

// urgency orders the units of a run bundle: what woke the wait first.
func urgency(kind string) int {
	if index := slices.Index(wakeNow, kind); index >= 0 {
		return index
	}
	return len(wakeNow)
}

// withinBudget splits the units at the byte budgets for the stored bundle
// and the response. Brief waits budget both the rendered lines and the
// entries with optional details removed, so a full repeat is possible.
// The first unit always goes.
func withinBudget(units []bundleUnit, brief bool) ([]bundleUnit, []bundleUnit) {
	size, lineSize, storedSize := 0, 0, 0
	for i, unit := range units {
		// Count the JSON of the full statuses and ack entries as they
		// appear in the bundle file. Encoding units separately overcounts
		// the shared JSON structure, leaving room for the bundle metadata.
		storedSize += runJSONSize(deliveryBundle{Content: unit.statuses, ackEntries: unit.entries})
		if i > 0 && storedSize > runBundleStorageBudget {
			return units[:i], units[i:]
		}
		for _, entry := range compactEntries(unit.statuses, brief) {
			if brief {
				lineSize += runJSONSize(entry.briefLine())
				entry = omitRunFailures(omitRunReply(entry))
			}
			size += runJSONSize(entry)
		}
		if i > 0 && (size > RunBundleBudget || lineSize > RunBundleBudget) {
			return units[:i], units[i:]
		}
	}
	return units, nil
}

func runJSONSize(value any) int {
	data, _ := json.Marshal(value)
	return len(data)
}

// fitFullRepeat shortens all reply excerpts to the same limit, then omits
// failure details from the end if needed. The bundle keeps every entry,
// so a single oversized unit may still exceed the budget.
func fitFullRepeat(entries []RunEntry) {
	size := 0
	for _, entry := range entries {
		size += runJSONSize(entry)
	}
	for _, limit := range []int{1000, 500, 200, 100, 0} {
		if size <= RunBundleBudget {
			return
		}
		for i, entry := range entries {
			reply, cut := replyExcerpt(entry.Reply, limit)
			if cut {
				entries[i].Reply, entries[i].ReplyTruncated = reply, true
				size += runJSONSize(entries[i]) - runJSONSize(entry)
			}
		}
	}
	for i := len(entries) - 1; i >= 0 && size > RunBundleBudget; i-- {
		trimmed := omitRunFailures(entries[i])
		size += runJSONSize(trimmed) - runJSONSize(entries[i])
		entries[i] = trimmed
	}
}

func omitRunReply(entry RunEntry) RunEntry {
	if entry.Reply != "" {
		entry.Reply, entry.ReplyTruncated = "", true
	}
	return entry
}

func omitRunFailures(entry RunEntry) RunEntry {
	if entry.StepSummary != nil && len(entry.StepSummary.Failures) != 0 {
		summary := *entry.StepSummary
		summary.FailuresOmitted += len(summary.Failures)
		summary.Failures = nil
		entry.StepSummary = &summary
	}
	return entry
}

// inRunScopeLocked reports whether a wait of scope covers the worker. A
// reviewer or verifier belongs to its writer's run.
func (s *Service) inRunScopeLocked(w Worker, scope runScope) bool {
	if !scope.owns(w) {
		return false
	}
	return scope.label == "" || s.runLabelLocked(w) == scope.label
}

// runLabelLocked is the run a worker belongs to: its own label, or for a
// reviewer or verifier the current label of its writer.
func (s *Service) runLabelLocked(w Worker) string {
	if w.ReviewOf != "" {
		if reviewed := s.requests[w.ReviewOf]; reviewed != nil {
			if writer, err := s.workerLocked(reviewed.request.WorkerID); err == nil {
				return writer.worker.RunLabel
			}
		}
	}
	return w.RunLabel
}

// collectedUnits is what a wait finds in its scope.
type collectedUnits struct {
	// units are the entries of a new bundle.
	units []bundleUnit
	// wake is when inactivity can end the wait next; zero when none can.
	wake time.Duration
	// open says the scope has an open worker, covered that it has any
	// worker, closed workers and failed starts included.
	open, covered bool
}

// collectUnitsLocked gathers what a new bundle of the scope holds: the
// finished, undelivered requests of its workers, their pending questions
// and their stalls that the owner has not confirmed and no unconfirmed
// bundle of the owner holds.
func (s *Service) collectUnitsLocked(scope runScope, progressChecks bool) collectedUnits {
	owner := scope.owner
	in := func(w Worker) bool { return s.inRunScopeLocked(w, scope) }
	var found collectedUnits
	var pending []pendingDelivery
	pending, found.open, found.covered = s.pendingDeliveriesInLocked(in)
	pending = slices.DeleteFunc(pending, func(delivery pendingDelivery) bool {
		return s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return e.hasResult(delivery.request.RequestID) })
	})
	sortDeliveries(pending)
	units := resultUnits(pending, s.deliveryStatusLocked)

	for _, run := range s.workers {
		if run.active == nil || !in(run.worker) {
			continue
		}
		status, asking := s.questionStatusLocked(run, run.active, func(id string, pending pendingQuestion) bool {
			return !pending.confirmedBy[owner] && !s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return e.hasQuestion(id) })
		})
		if asking {
			units = append(units, bundleUnit{key: "question:" + status.RequestID, kind: WokeForQuestion, statuses: []RequestStatus{status},
				entries: ackEntries{Questions: questionIDs(status.Questions)}})
		}
	}

	for _, run := range s.workers {
		request := run.active
		if request == nil || !in(run.worker) {
			continue
		}
		stall, due := s.waitStallLocked(run, request, request.stallConfirmed[owner], WaitOptions{Stalls: true})
		episode := request.quietEpisode
		switch {
		case stall != nil && !s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return e.hasStall(request.request.RequestID, episode) }):
			units = append(units, bundleUnit{key: fmt.Sprintf("stall:%s:%d", request.request.RequestID, episode), kind: WokeForStall,
				statuses: []RequestStatus{s.stallStatusLocked(run, request, stall)}, entries: ackEntries{Stalls: []stallEntry{{request.request.RequestID, episode}}}})
		case stall == nil:
			found.wake = earlierWake(found.wake, due)
		}
		if progressChecks {
			check, due := s.waitProgressCheckLocked(run, request, owner)
			found.wake = earlierWake(found.wake, due)
			if check == nil {
				continue
			}
			entry := progressEntry{request.request.RequestID, check.Episode}
			if !s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return slices.Contains(e.ProgressChecks, entry) }) {
				units = append(units, bundleUnit{key: fmt.Sprintf("progress:%s:%d", entry.RequestID, entry.Episode), kind: WokeForProgressCheck,
					statuses: []RequestStatus{s.progressCheckStatusLocked(run, request, check)}, entries: ackEntries{ProgressChecks: []progressEntry{entry}}})
			}
		}
	}

	found.units = units
	return found
}

// resultUnits makes one unit per finished request. A reviewer's or
// verifier's request goes into its writer's unit when the writer's request
// is among them, and is a unit of its own (an update) otherwise.
func resultUnits(pending []pendingDelivery, status func(pendingDelivery) RequestStatus) []bundleUnit {
	var units []bundleUnit
	writers := make(map[string]int)
	var reviews []RequestStatus
	for _, delivery := range pending {
		result := status(delivery)
		if reviewedRequestID(result.Request) != "" {
			reviews = append(reviews, result)
			continue
		}
		writers[result.RequestID] = len(units)
		units = append(units, resultUnit(result))
	}
	for _, review := range reviews {
		if index, found := writers[reviewedRequestID(review.Request)]; found {
			unit := &units[index]
			unit.statuses = append(unit.statuses, review)
			unit.entries.Results = append(unit.entries.Results, review.RequestID)
			continue
		}
		units = append(units, resultUnit(review))
	}
	return units
}

func resultUnit(status RequestStatus) bundleUnit {
	kind := runEventFinished
	// A failed reviewer or verifier is an incomplete review, which wakes
	// nothing; a failed check is no failed request.
	if status.Status == failed && reviewedRequestID(status.Request) == "" {
		kind = WokeForFailure
	}
	return bundleUnit{key: "result:" + status.RequestID, kind: kind, statuses: []RequestStatus{status},
		entries: ackEntries{Results: []string{status.RequestID}}, finishedAt: status.FinishedAt}
}

// reviewedRequestID names the writer's request a reviewer's or verifier's
// request reviews; it is empty for every other request.
func reviewedRequestID(r Request) string {
	if r.Review == nil || r.Review.WriterRequestID == r.RequestID {
		return ""
	}
	return r.Review.WriterRequestID
}

// runStateLocked reads the scope's workers and new units for the
// quiescence function.
func (s *Service) runStateLocked(scope runScope, units []bundleUnit) runState {
	asking := make(map[*requestRun]bool)
	for _, pending := range s.pendingQuestions {
		asking[pending.request] = true
	}
	approving := make(map[*requestRun]bool)
	for _, pending := range s.pendingApprovals {
		approving[pending.request] = true
	}

	state := runState{Events: unitKinds(units)}
	for _, run := range s.workers {
		if !s.inRunScopeLocked(run.worker, scope) {
			continue
		}
		worker := runWorkerState{WorkerID: run.worker.ID, WorkerName: run.worker.DisplayName(), Closed: run.worker.Closed,
			Working: run.active != nil || run.worker.StartupPending || run.restarting != nil, Queued: len(run.queue) != 0,
			Correction: s.inCorrectionLoopLocked(run), ReviewPending: s.reviewPendingLocked(run)}
		// Nothing reports a rate-limited request yet: copilot-runtime 07
		// sets RateLimited and its wake from the request's rate limit.
		if request := run.active; request != nil {
			worker.RequestID = request.request.RequestID
			worker.Question, worker.Approval = asking[request], approving[request]
			// Check live silence even when a wait detects it before the
			// stall timer, or the owner already confirmed the episode.
			stall, _ := s.waitStallLocked(run, request, 0, WaitOptions{})
			worker.Stalled = stall != nil
			progress, _ := s.progressCheckLocked(run, request)
			worker.ProgressCheck = progress != nil
		}
		state.Workers = append(state.Workers, worker)
	}
	return state
}

// reviewPendingLocked reports that the review or verification of the
// worker's latest request has not ended.
func (s *Service) reviewPendingLocked(run *workerRun) bool {
	latest := s.requests[run.worker.LatestRequestID]
	if latest == nil || latest.request.Review == nil || run.worker.ReviewOf != "" {
		return false
	}
	review := latest.request.Review
	return review.Status == reviewPending || review.Verification != nil && review.Verification.Status == reviewPending
}

// compactEntries is the compact form of a bundle's content: one entry per
// finished request, question or stall, with each reviewer's and verifier's
// request inside its writer's entry when that is in the bundle too.
func compactEntries(statuses []RequestStatus, brief bool) []RunEntry {
	entries := []RunEntry{}
	writers := make(map[string]int)
	for _, status := range statuses {
		if writer := reviewedRequestID(status.Request); writer != "" && status.finished() {
			if index, found := writers[writer]; found {
				entries[index].Reviews = append(entries[index].Reviews, status.RequestID)
				continue
			}
		}
		if status.finished() && reviewedRequestID(status.Request) == "" {
			writers[status.RequestID] = len(entries)
		}
		entry := compactEntry(status)
		if brief && entry.StepSummary == nil {
			failed, denied := status.StepCounts()
			entry.StepSummary = &StepSummary{Steps: len(status.ToolGroups), Failed: failed, Denied: denied}
		}
		entries = append(entries, entry)
	}
	return entries
}

func compactEntry(status RequestStatus) RunEntry {
	result := status.CoordinatorBundleResult(false)
	diagnostic, _, _ := strings.Cut(result.Error, "\n")
	entry := RunEntry{RequestID: result.RequestID, WorkerID: result.WorkerID, WorkerName: result.Name, RunLabel: result.RunLabel,
		Status: result.Status, Error: diagnostic, Incomplete: result.Incomplete, ReviewOutcome: result.ReviewOutcome,
		AwaitingAnswer: result.AwaitingAnswer, Questions: result.Questions, Stalled: result.Stalled, ProgressCheck: result.ProgressCheck,
		WIPCommit: result.WIPCommit, WIPMessage: shortRunLine(result.WIPMessage), RequestWorktreeOutcome: result.RequestWorktreeOutcome}
	entry.Reply, entry.ReplyTruncated = replyExcerpt(result.Reply, runReplyExcerpt)
	entry.Cost = costLine(result.Cost, result.CostTotal)
	if len(result.StepSummary.Failures) > 0 {
		entry.StepSummary = &result.StepSummary
	}
	if result.Check != nil {
		entry.Check = result.Check.Status
	}

	review := status.Review
	if writer := reviewedRequestID(status.Request); writer != "" {
		entry.UpdateOf, entry.Kind = writer, "review"
		if review.verifies(status.RequestID) {
			entry.Kind = "verification"
			entry.Review = &RunReview{Status: review.Verification.Status}
			return entry
		}
	}
	if review != nil {
		entry.Review = &RunReview{Status: review.Status, Findings: len(review.Findings)}
	}
	return entry
}

// replyExcerpt returns the first limit characters of text, and whether it cut.
func replyExcerpt(text string, limit int) (string, bool) {
	if utf8.RuneCountInString(text) <= limit {
		return text, false
	}
	runes := []rune(text)
	return string(runes[:limit]), true
}
