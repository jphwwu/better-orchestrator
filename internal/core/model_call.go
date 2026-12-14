package core

import (
	"fmt"
	"time"
)

// ModelCallStatus is the age of a Copilot CLI worker's open model call.
type ModelCallStatus struct {
	StartedAt  time.Time `json:"started_at"`
	AgeSeconds int       `json:"age_seconds"`
	Summary    string    `json:"summary"`
}

func (s *Service) noteModelCall(run *workerRun, request *requestRun, open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request {
		return
	}
	if open {
		request.modelCallStarted = time.Now()
	} else {
		request.modelCallStarted = time.Time{}
	}
}

func modelCallStatus(run *workerRun, request *requestRun) *ModelCallStatus {
	if run.active != request || request.modelCallStarted.IsZero() {
		return nil
	}
	age := time.Since(request.modelCallStarted)
	duration := fmt.Sprintf("%d s", int(age/time.Second))
	if age >= time.Minute {
		duration = fmt.Sprintf("%d min", int(age/time.Minute))
	}
	return &ModelCallStatus{
		StartedAt: request.modelCallStarted, AgeSeconds: int(age / time.Second),
		Summary: "model call open for " + duration,
	}
}
