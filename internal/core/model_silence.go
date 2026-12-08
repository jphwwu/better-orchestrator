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
}

// SetSilenceThreshold changes how long the model provider can stay silent
// before workers show it. A threshold of zero or less turns the display off.
func (s *Service) SetSilenceThreshold(threshold time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silenceThreshold = threshold
}

// silenceActivity words the activity of a worker whose model provider has
// been quiet for the given time: seconds below a minute, whole minutes after.
func silenceActivity(quiet time.Duration) string {
	if quiet < time.Minute {
		return fmt.Sprintf("No answer from the model provider for %d s", int(quiet/time.Second))
	}

	return fmt.Sprintf("No answer from the model provider for %d min", int(quiet/time.Minute))
}

// watchModelSilence starts watching a request whose prompt the backend
// sends now (worker.Request.PromptSent). Opening the session, which can take
// a while for a sandbox or a resume, does not count as silence.
func (s *Service) watchModelSilence(run *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.silenceThreshold <= 0 || run.active != request {
		return
	}

	stopSilenceWatchLocked(run, request)
	request.lastEvent = time.Now()
	s.scheduleSilenceCheckLocked(run, request, s.silenceThreshold)
}

// stopSilenceWatchLocked ends the watch of a request that stops running,
// whether it completed or the service stopped under it. A shown silence
// leaves the worker's activity, so it is not saved as the last one.
func stopSilenceWatchLocked(run *workerRun, request *requestRun) {
	if request.silenceTimer != nil {
		request.silenceTimer.Stop()
	}
	if request.silent && run.worker.LatestActivity == request.silenceActivity {
		run.worker.LatestActivity = working
	}
	request.silent = false
	request.silenceActivity = ""
}

func (s *Service) scheduleSilenceCheckLocked(run *workerRun, request *requestRun, after time.Duration) {
	request.silenceTimer = time.AfterFunc(after, func() { s.checkModelSilence(run, request) })
}

// noteModelEvent records that the runtime sent an event. It ends a shown
// silence: the worker returns to working until its next event says more.
func (s *Service) noteModelEvent(run *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteModelEventLocked(run, request)
}

func (s *Service) noteModelEventLocked(run *workerRun, request *requestRun) {
	if run.active != request {
		return
	}

	request.lastEvent = time.Now()
	if !request.silent {
		return
	}

	request.silent = false
	if run.worker.LatestActivity == request.silenceActivity {
		run.worker.LatestActivity = working
	}
	request.silenceActivity = ""
}

// checkModelSilence runs when the threshold may have passed. The model owes an
// answer only while the worker works and no command runs: a long command or a
// wait for the user looks the same from outside as a silent provider.
func (s *Service) checkModelSilence(run *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request || request.isCanceled() || s.context.Err() != nil {
		return
	}

	// Rechecking each minute keeps the minutes in the text current.
	next := min(s.silenceThreshold, time.Minute)
	if run.worker.Status == working && !request.request.hasRunningTool() {
		quiet := time.Since(request.lastEvent)
		if quiet >= s.silenceThreshold {
			request.silent = true
			request.silenceActivity = silenceActivity(quiet)
			run.worker.LatestActivity = request.silenceActivity
		} else {
			next = s.silenceThreshold - quiet
		}
	}

	s.scheduleSilenceCheckLocked(run, request, next)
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

	return &ModelSilence{Message: request.silenceActivity, Seconds: int(time.Since(request.lastEvent) / time.Second)}
}
