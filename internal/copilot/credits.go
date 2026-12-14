package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// creditCheckpoint is Copilot's cumulative session counter.
type creditCheckpoint struct {
	Total  *int64 `json:"totalNanoAiu"`
	Status string `json:"aiCreditsStatus"`
}

func (c creditCheckpoint) state() worker.CreditState {
	switch c.Status {
	case "", "partial":
		if c.Total != nil && *c.Total >= 0 {
			if c.Status == "partial" {
				return worker.CreditsPartial
			}
			return worker.CreditsExact
		}
	}
	return worker.CreditsUnavailable
}

// creditMeter is driven by the same reader as the session's turns. It keeps
// the previous request's credit callback until the next model call, because
// Copilot's checkpoints name the session and can follow the prompt answer.
type creditMeter struct {
	state          worker.SessionCredits
	firstAfterLoad bool
	previous       *requestCredits
}

func (m *creditMeter) fresh() {
	zero := int64(0)
	m.state = worker.SessionCredits{LastNanoAIU: &zero, State: worker.CreditsExact}
}

func (m *creditMeter) load(state worker.SessionCredits) {
	m.state = state
	m.firstAfterLoad = true
}

func (s *Session) exhaustedCreditsError() error {
	state := s.creditMeter.state
	if state.Exhausted == "" {
		return nil
	}
	detail := state.Exhausted
	if state.State == worker.CreditsExact && !state.Gap && state.LastNanoAIU != nil && s.maxCredits > 0 {
		detail = fmt.Sprintf("Copilot CLI session limit reached (%s/%d AI credits used).", worker.FormatCredits(*state.LastNanoAIU), s.maxCredits)
	}
	return fmt.Errorf("%s To continue, restart with a higher cap using start --runtime copilot --max-credits N", detail)
}

type requestCredits struct {
	record             func(string, worker.SessionCredits, worker.RequestUsage) error
	baseline           *int64
	baselineSet        bool
	awaitingCheckpoint bool
	reading            *worker.Credits
	canceled           bool
	err                error
}

func (r *requestCredits) startCall(s *Session) {
	m := &s.creditMeter
	m.previous = nil
	r.setBaseline(m.state)
	r.awaitingCheckpoint = true
	if !m.state.Gap {
		// Record that the counter may advance as soon as the model runs.
		// A service restart before the checkpoint retains that uncertainty.
		m.state.Gap = true
		r.save(s)
	}
}

func (r *requestCredits) setBaseline(state worker.SessionCredits) {
	if !r.baselineSet {
		if !state.Gap && state.State == worker.CreditsExact {
			r.baseline = state.LastNanoAIU
		}
		r.baselineSet = true
	}
}

// checkpoint takes a cumulative measurement, replacing the same request's
// last reading. A folded prompt or a duplicate checkpoint therefore adds
// nothing twice. A lower first counter after load starts at zero.
func (s *Session) checkpoint(current *requestCredits, checkpoint creditCheckpoint) {
	m := &s.creditMeter
	request := m.previous
	if request == nil && current != nil && current.baselineSet {
		request = current
	}
	if request == nil {
		return
	}

	state := checkpoint.state()
	total := checkpoint.Total
	if total != nil && *total >= 0 && m.state.LastNanoAIU != nil && *total < *m.state.LastNanoAIU {
		if !m.firstAfterLoad {
			return
		}
		zero := int64(0)
		request.baseline, request.baselineSet = &zero, true
	}
	if total != nil && *total >= 0 {
		m.firstAfterLoad = false
		m.state.LastNanoAIU = total
	}
	m.state.State = state
	m.state.Gap = state == worker.CreditsUnavailable
	request.awaitingCheckpoint = false

	reading := &worker.Credits{State: state}
	if state != worker.CreditsUnavailable {
		if request.baseline == nil || request.canceled {
			reading.State = worker.CreditsPartial
		}
		if request.baseline != nil {
			delta := *total - *request.baseline
			if delta > 0 || reading.State == worker.CreditsExact {
				reading.NanoAIU, reading.Measured = &delta, true
			}
		}
	}
	request.reading = reading
	request.save(s)
}

func (r *requestCredits) finish(s *Session, canceled bool) {
	r.canceled = canceled
	m := &s.creditMeter
	m.previous = r
	switch {
	case r.reading == nil:
		r.setBaseline(m.state)
		r.reading = &worker.Credits{State: worker.CreditsPartial}
		m.state.Gap = true
	case (canceled || r.awaitingCheckpoint) && r.reading.State == worker.CreditsExact:
		reading := *r.reading
		reading.State = worker.CreditsPartial
		if reading.NanoAIU != nil && *reading.NanoAIU == 0 {
			reading.NanoAIU, reading.Measured = nil, false
		}
		r.reading = &reading
	default:
		return
	}
	r.save(s)
}

func (r *requestCredits) save(s *Session) {
	if r.record != nil {
		if err := r.record(s.sessionID, s.creditMeter.state, worker.RequestUsage{Credits: r.reading}); err != nil {
			r.err = errors.Join(r.err, err)
			log.Printf("Copilot CLI session %s: %v", s.sessionID, err)
		}
	}
}

func (s *Session) handleIdle(event message) {
	if event.Method == sessionEventMethod {
		var params struct {
			SessionID string           `json:"sessionId"`
			Type      string           `json:"type"`
			Data      creditCheckpoint `json:"data"`
		}
		if json.Unmarshal(event.Params, &params) == nil && params.SessionID == s.sessionID && params.Type == "session.usage_checkpoint" {
			s.checkpoint(nil, params.Data)
		}
	}
	s.ignore(event)
}

// drainIdle handles buffered traffic even when the worker already has
// another request queued and never entered its idle wait.
func (s *Session) drainIdle() {
	for range len(s.conn.messages) {
		s.handleIdle(<-s.conn.messages)
	}
}
