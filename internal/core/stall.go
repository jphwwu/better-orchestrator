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
	// PendingPermission names the tool call of a permission request the
	// runtime waits for the service to answer (ModelSilence).
	PendingPermission string `json:"pending_permission,omitempty"`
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
	waiting := ""
	if tool := request.permissions.pending(); tool != "" {
		waiting = fmt.Sprintf("; it waits for an answer to its permission request for %q", tool)
	}
	log.Printf("request %s (worker %s) stalled: its runtime sent nothing for %s%s", request.request.RequestID, run.worker.ID, s.stallLimitLocked(run), waiting)
	episode := request.quietEpisode
	s.announceAttentionLocked(run.worker, AttentionStalled, func() bool {
		return request.quietEpisode == episode && s.stallLocked(run, request) != nil
	})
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

	return &Stall{Since: request.stalledAt, Seconds: int(quiet / time.Second), LimitSeconds: int(s.stallLimitLocked(run) / time.Second),
		PendingPermission: request.permissions.pending()}
}

// WaitOptions shape a coordinating agent's wait.
type WaitOptions struct {
	// Stalls makes the wait return a waited request that stalls. A caller
	// that does not know stalls leaves it off and waits as before.
	Stalls bool
	// ProgressChecks opts a structured wait into tool inactivity notices.
	ProgressChecks bool
	// Stall overrides the requests' stall limit for this wait; zero waits
	// without stall returns. Nil keeps each worker's limit.
	Stall *time.Duration
	// IgnoreQuestions keeps a pending question from ending the wait, as
	// wait --reply does: it waits for the reply or a stall.
	IgnoreQuestions bool
	// ReplyOnly suppresses result acks for a text read. Stalls still carry an ack.
	ReplyOnly bool
	// Ack confirms what an earlier wait or bundle of the owner returned
	// under this ID, before the wait begins.
	Ack string
}

// waitStallLocked returns the stall a wait reports for the request: its
// silence passed the wait's limit, and the episode is not the one the
// conversation confirmed last. Otherwise it returns when the
// silence can pass the limit next, zero when it cannot.
func (s *Service) waitStallLocked(run *workerRun, request *requestRun, confirmed int, options WaitOptions) (*Stall, time.Duration) {
	limit := s.stallLimitLocked(run)
	if options.Stall != nil {
		limit = *options.Stall
	}
	if limit <= 0 {
		return nil, 0
	}
	quiet, counts := s.quietLocked(run, request)
	if !counts || request.quietEpisode == confirmed {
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
	return &Stall{Since: since, Seconds: int(quiet / time.Second), LimitSeconds: int(limit / time.Second),
		PendingPermission: request.permissions.pending()}, 0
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

// alsoStalledLocked lists the waited requests other than main that are
// stalled now and whose episode the owner has not confirmed, for a wait that
// returns main. The return's ack confirms them with the main result.
// Without stalls in the wait's options it lists nothing.
func (s *Service) alsoStalledLocked(main *requestRun, requests []*requestRun, owner string, private bool, options WaitOptions) []StalledRequest {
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

		if stall, _ := s.waitStallLocked(run, request, request.stallConfirmed[owner], options); stall != nil {
			stalled = append(stalled, StalledRequest{RequestID: request.request.RequestID, WorkerID: request.request.WorkerID, Stall: *stall})
		}
	}

	return stalled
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

// WaitRequests waits for a finished request, a question or an enabled
// inactivity notice. Persist the events the caller can confirm before
// returning the response.
func (s *Service) WaitRequests(ctx context.Context, requestIDs []string, owner string, private bool, options WaitOptions) (RequestStatus, error) {
	if len(requestIDs) == 0 {
		return RequestStatus{}, errors.New("name at least one request to wait for")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	scope := runScope{owner: owner, private: private}
	if err := s.confirmAckLocked(scope, options.Ack); err != nil {
		return RequestStatus{}, err
	}

	requests := make([]*requestRun, 0, len(requestIDs))
	for _, id := range requestIDs {
		request, exists := s.requests[id]
		if !exists {
			return RequestStatus{}, fmt.Errorf("%w: %s", ErrRequestNotFound, id)
		}
		requests = append(requests, request)
	}
	returned := func(main *requestRun, status RequestStatus, err error) (RequestStatus, error) {
		if err != nil {
			return status, err
		}
		status.AlsoStalled = s.alsoStalledLocked(main, requests, owner, private, options)
		if options.ProgressChecks {
			status.AlsoProgressChecks = s.alsoProgressChecksLocked(main, requests, scope)
		}
		if err := s.singleAckLocked(scope, &status, main, options.ReplyOnly); err != nil {
			return RequestStatus{}, err
		}
		return status, nil
	}

	for {
		if err := s.waitContextError(ctx); err != nil {
			return RequestStatus{}, err
		}
		for _, request := range requests {
			// A restart that is handing the request over names its
			// successor only once the new worker started.
			if request.request.finished() && !request.restartPending() {
				status, err := s.statusLocked(request.request.RequestID)
				return returned(request, status, err)
			}
		}

		var wake time.Duration
		var progressRequest *requestRun
		var progressStatus RequestStatus
		for _, request := range requests {
			run, visible := s.waitedWorkerLocked(request, owner, private)
			if !visible {
				continue
			}
			if !options.IgnoreQuestions {
				// The questions the owner has not confirmed.
				unconfirmed := func(_ string, pending pendingQuestion) bool { return !pending.confirmedBy[owner] }
				if status, found := s.questionStatusLocked(run, request, unconfirmed); found {
					return returned(request, status, nil)
				}
			}
			if options.Stalls {
				stall, due := s.waitStallLocked(run, request, request.stallConfirmed[owner], options)
				if stall != nil {
					return returned(request, s.stallStatusLocked(run, request, stall), nil)
				}
				wake = earlierWake(wake, due)
			}
			if options.ProgressChecks && progressRequest == nil && scope.owns(run.worker) {
				check, due := s.waitProgressCheckLocked(run, request, owner)
				if check != nil {
					progressRequest = request
					progressStatus = s.progressCheckStatusLocked(run, request, check)
				}
				wake = earlierWake(wake, due)
			}
		}
		if progressRequest != nil {
			return returned(progressRequest, progressStatus, nil)
		}

		s.waitForDeliveryChangeOrLocked(ctx, wake)
	}
}

func earlierWake(wake, due time.Duration) time.Duration {
	if due > 0 && (wake == 0 || due < wake) {
		return due
	}
	return wake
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
