package core

import (
	"fmt"
	"time"
)

// DefaultSilenceThreshold is how long a worker's runtime can send nothing,
// with no command running and nobody to wait for, before the worker shows
// that the model provider stays silent.
const DefaultSilenceThreshold = 2 * time.Minute

// ModelSilence reports that the runtime of an active request has sent no
// event for longer than the silence threshold. Better Orchestrator never
// fails the request for it (docs/connection-loss.md): the coordinating agent
// or the user decides whether to cancel and retry.
type ModelSilence struct {
	// Message is the worker's latest activity while the silence lasts.
	Message string `json:"message"`
	// Seconds is the time since the runtime's last event.
	Seconds int `json:"seconds"`
	// PendingPermission names the tool call of a permission request the
	// runtime waits for the service to answer: then the runtime, not the
	// model provider, waits.
	PendingPermission string `json:"pending_permission,omitempty"`
}

// SetSilenceThreshold changes how long the model provider can stay silent
// before workers show it. A threshold of zero or less turns the display off.
func (s *Service) SetSilenceThreshold(threshold time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silenceThreshold = threshold
}

// silenceActivity words the activity of a worker whose model provider has
// been quiet for the given time.
func silenceActivity(quiet time.Duration) string {
	return "No answer from the model provider for " + quietLength(quiet)
}

// quietLength words how long a worker has been quiet: seconds below a
// minute, whole minutes after.
func quietLength(quiet time.Duration) string {
	if quiet < time.Minute {
		return fmt.Sprintf("%d s", int(quiet/time.Second))
	}
	return fmt.Sprintf("%d min", int(quiet/time.Minute))
}

// watchModelSilence starts watching a request whose prompt the backend
// sends now (worker.Request.PromptSent). Opening the session, which can take
// a while for a sandbox or a resume, does not count as silence. The watch
// serves both the silence display and the stall limit (stall.go), each on
// its own clock; it runs even with both off, because a wait can set its own
// stall limit (wait --stall).
func (s *Service) watchModelSilence(run *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request {
		return
	}

	stopSilenceWatchLocked(run, request)
	request.watching = true
	s.restartQuietClockLocked(request)
	s.scheduleQuietCheckLocked(run, request)
}

// stopSilenceWatchLocked ends the watch of a request that stops running,
// whether it completed or the service stopped under it. A shown silence
// leaves the worker's activity, so it is not saved as the last one.
func stopSilenceWatchLocked(run *workerRun, request *requestRun) {
	if request.silenceTimer != nil {
		request.silenceTimer.Stop()
	}
	request.watching = false
	request.toolProgress.last = time.Time{}
	request.stalled = false
	if request.silent && run.worker.LatestActivity == request.silenceActivity {
		run.worker.LatestActivity = working
	}
	request.silent = false
	request.silenceActivity = ""
}

// scheduleQuietCheckLocked arms the next check of a watched request: when
// the silence display or the stall limit can be due next. With both off no
// check runs.
func (s *Service) scheduleQuietCheckLocked(run *workerRun, request *requestRun) {
	if request.silenceTimer != nil {
		request.silenceTimer.Stop()
	}
	quiet := time.Since(request.lastEvent)
	var next time.Duration
	consider := func(after time.Duration) {
		if after > 0 && (next == 0 || after < next) {
			next = after
		}
	}
	if s.silenceThreshold > 0 {
		if request.silent {
			// Rechecking each minute keeps the minutes in the text current.
			consider(time.Minute)
		} else {
			consider(max(s.silenceThreshold-quiet, time.Millisecond))
		}
	}
	if limit := s.stallLimitLocked(run); limit > 0 && !request.stalled {
		consider(max(limit-quiet, time.Millisecond))
	}
	if next == 0 {
		return
	}

	request.silenceTimer = time.AfterFunc(next, func() { s.checkModelSilence(run, request) })
}

// restartQuietClockLocked measures the request's silence from now. Every
// restart begins a new stall episode.
func (s *Service) restartQuietClockLocked(request *requestRun) {
	request.lastEvent = time.Now()
	request.quietEpisode++
}

// noteModelEvent records that the runtime sent an event. It ends a shown
// silence: the worker returns to working until its next event says more.
func (s *Service) noteModelEvent(run *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteModelEventLocked(run, request)
}

func (s *Service) noteModelEventLocked(run *workerRun, request *requestRun) {
	if run.active != request || !request.watching {
		return
	}

	s.restartQuietClockLocked(request)
	if !request.stalled && !request.silent {
		return
	}

	// A shown silence or stall ends; a later silence is a new one, and the
	// next check is due one threshold or limit from now.
	request.stalled = false
	request.silent = false
	s.scheduleQuietCheckLocked(run, request)
	if run.worker.LatestActivity == request.silenceActivity {
		run.worker.LatestActivity = working
	}
	request.silenceActivity = ""
}

// checkModelSilence runs when the silence display or the stall limit may be
// due. The model owes an answer only while the worker works and no command
// runs: a long command or a wait for the user looks the same from outside as
// a silent provider.
func (s *Service) checkModelSilence(run *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request || !request.watching || request.isCanceled() || s.context.Err() != nil {
		return
	}

	if quiet, counts := s.quietLocked(run, request); counts {
		if s.silenceThreshold > 0 && quiet >= s.silenceThreshold {
			request.silent = true
			request.silenceActivity = silenceActivity(quiet)
			if tool := request.permissions.pending(); tool != "" {
				request.silenceActivity = permissionWaitActivity(run.worker.Runtime, tool, quiet)
			}
			run.worker.LatestActivity = request.silenceActivity
		}
		if limit := s.stallLimitLocked(run); limit > 0 && quiet >= limit && !request.stalled {
			s.markStalledLocked(run, request)
		}
	} else {
		// The clock does not run now; check again once it may.
		request.lastEvent = time.Now()
	}

	s.scheduleQuietCheckLocked(run, request)
}

// quietLocked returns how long the request's runtime has been silent, and
// whether that silence counts: only while the worker works, no command
// runs or waits for a heavy-command slot, and nothing waits for the user.
func (s *Service) quietLocked(run *workerRun, request *requestRun) (time.Duration, bool) {
	if run.active != request || !request.watching || request.isCanceled() ||
		run.worker.Status != working || request.request.hasRunningTool() || request.heavyWaiting > 0 {
		return 0, false
	}

	return time.Since(request.lastEvent), true
}

// hasRunningTool reports whether a tool call of the request has started and
// not finished.
func (r Request) hasRunningTool() bool {
	for _, group := range r.ToolGroups {
		if group.Status == toolRunning {
			return true
		}
	}

	return false
}

// modelSilenceLocked returns the silence of an active request, or nil.
func (s *Service) modelSilenceLocked(run *workerRun, request *requestRun) *ModelSilence {
	if run.active != request || !request.silent {
		return nil
	}

	return &ModelSilence{Message: request.silenceActivity, Seconds: int(time.Since(request.lastEvent) / time.Second),
		PendingPermission: request.permissions.pending()}
}
