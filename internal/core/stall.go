package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
)

// DefaultStallLimit is how long a working request's runtime can send nothing,
// with no command running and nobody to wait for, before the request is
// stalled.
const DefaultStallLimit = 10 * time.Minute

// MaxStallLimit bounds a stall limit: one day, like a wait's timeout.
const MaxStallLimit = 24 * time.Hour

// AttentionStalled is the attention event of a request that stalled. A TUI
// gets it only once it announced that it knows the kind.
const AttentionStalled AttentionKind = "stalled"

// Stall reports that a working request's runtime has been silent longer than
// its stall limit. The request stays working: the service never fails or
// restarts it on its own (docs/connection-loss.md). The owner decides to
// wait on, cancel, send a follow-up or restart it with another model.
type Stall struct {
	// Since is when the silence passed the limit.
	Since time.Time `json:"since"`
	// Seconds is the time since the runtime's last event.
	Seconds int `json:"seconds"`
	// LimitSeconds is the limit the silence passed.
	LimitSeconds int `json:"limit_seconds"`
}

// StalledRequest names a stalled request that a wait on several reports next
// to its main result.
type StalledRequest struct {
	RequestID string `json:"request_id"`
	WorkerID  string `json:"worker_id"`
	Stall
}

// ErrStallLimit refuses a stall limit outside 0 to one day.
var ErrStallLimit = errors.New("stall limit must be between 0 (off) and 86400 seconds")

// ValidateStallSeconds checks a stall limit given in seconds.
func ValidateStallSeconds(seconds int) error {
	if seconds < 0 || time.Duration(seconds)*time.Second > MaxStallLimit {
		return ErrStallLimit
	}

	return nil
}

// SetStallLimit changes the stall limit of workers started without their
// own. A limit of zero or less turns stalls off for them.
func (s *Service) SetStallLimit(limit time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stallLimit = max(limit, 0)
}

// stallLimitLocked is the worker's own stall limit, or the service's.
func (s *Service) stallLimitLocked(run *workerRun) time.Duration {
	if seconds := run.worker.StallAfterSeconds; seconds != nil {
		return time.Duration(*seconds) * time.Second
	}

	return s.stallLimit
}

// markStalledLocked starts a stall episode: waits that block on the request
// return it, and the user is notified once.
func (s *Service) markStalledLocked(run *workerRun, request *requestRun) {
	request.stalled = true
	request.stalledAt = time.Now()
	log.Printf("request %s (worker %s) stalled: its runtime sent nothing for %s", request.request.RequestID, run.worker.ID, s.stallLimitLocked(run))
	s.announceAttentionLocked(run.worker, AttentionStalled)
	s.notifyDeliveryLocked()
}

// stallLocked returns the stall of an active request, or nil.
func (s *Service) stallLocked(run *workerRun, request *requestRun) *Stall {
	if !request.stalled {
		return nil
	}
	quiet, counts := s.quietLocked(run, request)
	if !counts {
		return nil
	}

	return &Stall{Since: request.stalledAt, Seconds: int(quiet / time.Second), LimitSeconds: int(s.stallLimitLocked(run) / time.Second)}
}

// WaitOptions shape a coordinating agent's wait.
type WaitOptions struct {
	// Stalls makes the wait return a waited request that stalls. A caller
	// that does not know stalls leaves it off and waits as before.
	Stalls bool
	// Stall overrides the requests' stall limit for this wait; zero waits
	// without stall returns. Nil keeps each worker's limit.
	Stall *time.Duration
	// IgnoreQuestions keeps a pending question from ending the wait, as
	// wait --reply does: it waits for the reply or a stall.
	IgnoreQuestions bool
	// Confirm is set by a client that confirms what it received: a stall or
	// question it gets comes back on its owner's next wait until an ack
	// with the returned AckID confirms it. Without Confirm each is returned
	// once per owner, and that return counts as confirmed.
	Confirm bool
	// Ack confirms what an earlier wait or bundle of the owner returned
	// under this ID, before the wait begins.
	Ack string
}

// waitStallLocked returns the stall a wait reports for the request: its
// silence passed the wait's limit, and the episode was not returned to this
// conversation before the wait began (seen). Otherwise it returns when the
// silence can pass the limit next, zero when it cannot.
func (s *Service) waitStallLocked(run *workerRun, request *requestRun, seen int, options WaitOptions) (*Stall, time.Duration) {
	limit := s.stallLimitLocked(run)
	if options.Stall != nil {
		limit = *options.Stall
	}
	if limit <= 0 {
		return nil, 0
	}
	quiet, counts := s.quietLocked(run, request)
	if !counts || request.quietEpisode == seen {
		// A new episode starts no earlier than now, so it cannot pass the
		// limit before limit from now. Nothing announces an episode that
		// stalls only under this wait's own limit, so the wait looks then.
		return nil, limit
	}
	if quiet < limit {
		return nil, limit - quiet
	}

	since := request.lastEvent.Add(limit)
	if options.Stall == nil && request.stalled {
		since = request.stalledAt
	}
	return &Stall{Since: since, Seconds: int(quiet / time.Second), LimitSeconds: int(limit / time.Second)}, 0
}

// returnStallLocked records that the request's current stall episode reached
// a conversation whose client does not confirm: that return counts as
// confirmed. It marks nothing delivered and leaves the result unread. A
// confirming client's return records nothing; its ack confirms the episode.
func (request *requestRun) returnStallLocked(owner string, options WaitOptions) {
	if !options.Confirm {
		request.confirmStallLocked(owner, request.quietEpisode)
	}
}

// confirmStallLocked records that the conversation confirmed the stall
// episode, so no wait returns it to that conversation again.
func (request *requestRun) confirmStallLocked(owner string, episode int) {
	if request.stallConfirmed == nil {
		request.stallConfirmed = make(map[string]int)
	}
	if confirmed, found := request.stallConfirmed[owner]; !found || episode > confirmed {
		request.stallConfirmed[owner] = episode
	}
}

// stallSeenLocked is the stall episode a wait treats as returned already:
// for a client that does not confirm, the one confirmed when the wait began
// (seen), so every wait that blocks when the request stalls returns it; for
// a confirming client, the one confirmed now.
func stallSeenLocked(request *requestRun, seen map[*requestRun]int, owner string, options WaitOptions) int {
	if options.Confirm {
		return request.stallConfirmed[owner]
	}
	return seen[request]
}

// alsoStalledLocked lists the waited requests other than main that are
// stalled now, for a wait that returns main. Each counts as returned for this
// stall episode, like the main result, so the next wait does not return it
// again (for a confirming client: once the return's ack confirms it).
// Without stalls in the wait's options it lists nothing.
func (s *Service) alsoStalledLocked(main *requestRun, requests []*requestRun, seen map[*requestRun]int, owner string, private bool, options WaitOptions) []StalledRequest {
	if !options.Stalls {
		return nil
	}

	var stalled []StalledRequest
	listed := map[*requestRun]bool{main: true}
	for _, request := range requests {
		if listed[request] {
			continue
		}
		listed[request] = true
		run, visible := s.waitedWorkerLocked(request, owner, private)
		if !visible {
			continue
		}

		if stall, _ := s.waitStallLocked(run, request, stallSeenLocked(request, seen, owner, options), options); stall != nil {
			request.returnStallLocked(owner, options)
			stalled = append(stalled, StalledRequest{RequestID: request.request.RequestID, WorkerID: request.request.WorkerID, Stall: *stall})
		}
	}

	return stalled
}

// waitQuestionsLocked returns the request's pending questions a wait gives
// the owner: those the owner has not confirmed. A client that does not
// confirm gets each once.
func (s *Service) waitQuestionsLocked(run *workerRun, request *requestRun, owner string, options WaitOptions) (RequestStatus, bool) {
	if !options.Confirm {
		return s.questionWaitStatusLocked(run, request, owner)
	}
	return s.questionStatusLocked(run, request, func(_ string, pending pendingQuestion) bool { return !pending.confirmedBy[owner] })
}

// waitedWorkerLocked returns the worker of a request a wait watches, and
// whether the waiting conversation may see its stalls and questions: in a
// private session, or when the worker is unowned or its own.
func (s *Service) waitedWorkerLocked(request *requestRun, owner string, private bool) (*workerRun, bool) {
	run, err := s.workerLocked(request.request.WorkerID)
	caller := workerCaller{ownerID: owner, allWorkers: private}
	if err != nil || caller.refusal(run.worker.OwnerID, waitWorkerAction) != "" {
		return nil, false
	}
	return run, true
}

// WaitRequests waits for the first of the requests to finish, to ask the
// conversation a question, or, with options.Stalls, to stall. A finished
// request is delivered on read. For a client that does not confirm, each
// stall episode and question reaches a conversation once: every wait that
// blocks when the request stalls returns it, and a wait that begins after
// that blocks until the request finishes, recovers and stalls again. With
// options.Confirm a returned stall or question carries an ack ID and comes
// back on the owner's next wait until a wait passes that ID as its ack. A
// private session's coordinating agent owns every worker.
func (s *Service) WaitRequests(ctx context.Context, requestIDs []string, owner string, private bool, options WaitOptions) (RequestStatus, error) {
	if len(requestIDs) == 0 {
		return RequestStatus{}, errors.New("name at least one request to wait for")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.confirmAckLocked(owner, options.Ack); err != nil {
		return RequestStatus{}, err
	}

	requests := make([]*requestRun, 0, len(requestIDs))
	seen := make(map[*requestRun]int, len(requestIDs))
	for _, id := range requestIDs {
		request, exists := s.requests[id]
		if !exists {
			return RequestStatus{}, fmt.Errorf("%w: %s", ErrRequestNotFound, id)
		}
		requests = append(requests, request)
		seen[request] = request.stallConfirmed[owner]
	}
	returned := func(main *requestRun, status RequestStatus, err error) (RequestStatus, error) {
		if err != nil {
			return status, err
		}
		status.AlsoStalled = s.alsoStalledLocked(main, requests, seen, owner, private, options)
		if options.Confirm {
			err = s.singleAckLocked(owner, &status, main.quietEpisode)
		}
		return status, err
	}

	for {
		if err := s.waitContextError(ctx); err != nil {
			return RequestStatus{}, err
		}
		for _, request := range requests {
			// A restart that is handing the request over names its
			// successor only once the new worker started.
			if request.request.finished() && !request.restartPending() {
				status, err := s.statusLocked(request.request.RequestID, !private)
				return returned(request, status, err)
			}
		}

		var wake time.Duration
		for _, request := range requests {
			run, visible := s.waitedWorkerLocked(request, owner, private)
			if !visible {
				continue
			}
			if !options.IgnoreQuestions {
				if status, found := s.waitQuestionsLocked(run, request, owner, options); found {
					return returned(request, status, nil)
				}
			}
			if !options.Stalls {
				continue
			}

			stall, due := s.waitStallLocked(run, request, stallSeenLocked(request, seen, owner, options), options)
			if stall != nil {
				request.returnStallLocked(owner, options)
				return returned(request, s.stallStatusLocked(run, request, stall), nil)
			}
			if due > 0 && (wake == 0 || due < wake) {
				wake = due
			}
		}

		s.waitForDeliveryChangeOrLocked(ctx, wake)
	}
}

// stalledWaitAnyLocked adds the stalled requests of the conversation that no
// earlier wait returned to it.
func (s *Service) stalledWaitAnyLocked(owner string, seen map[*requestRun]int) ([]RequestStatus, time.Duration) {
	var results []RequestStatus
	var wake time.Duration
	for _, run := range s.workers {
		request := run.active
		if run.worker.OwnerID != owner || request == nil {
			continue
		}
		before, known := seen[request]
		if !known {
			before = request.stallConfirmed[owner]
			seen[request] = before
		}

		stall, due := s.waitStallLocked(run, request, before, WaitOptions{Stalls: true})
		if stall != nil {
			request.returnStallLocked(owner, WaitOptions{})
			results = append(results, s.stallStatusLocked(run, request, stall))
		} else if due > 0 && (wake == 0 || due < wake) {
			wake = due
		}
	}

	return results, wake
}

// stallStatusLocked is the status a wait returns for a stalled request.
func (s *Service) stallStatusLocked(run *workerRun, request *requestRun, stall *Stall) RequestStatus {
	status := RequestStatus{Request: s.resultLocked(request.request), RequestWorkerStatus: s.requestWorkerStatusLocked(run, request)}
	status.Stalled = stall
	return status
}

// waitForDeliveryChangeOrLocked waits like waitForDeliveryChangeLocked, and
// at most for wake when it is positive.
func (s *Service) waitForDeliveryChangeOrLocked(ctx context.Context, wake time.Duration) {
	if wake <= 0 {
		s.waitForDeliveryChangeLocked(ctx)
		return
	}

	limited, cancel := context.WithTimeout(ctx, wake)
	defer cancel()
	s.waitForDeliveryChangeLocked(limited)
}
