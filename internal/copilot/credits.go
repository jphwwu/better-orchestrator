package copilot

import (
	"fmt"
	"log"
	"regexp"
	"strings"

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
	state              worker.SessionCredits
	firstAfterLoad     bool
	previous           *requestCredits
	exhaustionSaved    bool
	exhaustionWriteErr error
}

func (m *creditMeter) load(state worker.SessionCredits) {
	m.state = state
	m.firstAfterLoad = true
	m.exhaustionSaved = state.Exhausted != ""
}

// ExhaustedWorkerError reports a cap reached by any session the worker ran.
func ExhaustedWorkerError(sessions map[string]worker.SessionCredits, maxCredits int) error {
	for _, state := range sessions {
		if state.Exhausted != "" {
			return exhaustedCreditsError(state, maxCredits)
		}
	}
	return nil
}

// limitNotice matches Copilot's own notice that the session limit is reached
// ("Info: Session limit reached. ..."; a report of ticket 107 shows "Session
// limits reached"), which it writes as a message of its own.
var limitNotice = regexp.MustCompile(`^Info: Session limits? reached`)

func isLimitNotice(text string) bool {
	return limitNotice.MatchString(strings.TrimSpace(text))
}

// spendingNotice matches the notice of a session with a cap that names what
// is used so far, from about half of the cap on: "Info: Session limits:
// 16.86/30 AI credits used.", near the cap with a further sentence (measured
// with 1.0.129). The session goes on.
var spendingNotice = regexp.MustCompile(`^Info: Session limits?: [0-9.,]+/[0-9.,]+ AI credits used\.[^\n]*$`)

func isSpendingNotice(text string) bool {
	return spendingNotice.MatchString(strings.TrimSpace(text))
}

func exhaustedCreditsError(state worker.SessionCredits, maxCredits int) error {
	if state.Exhausted == "" {
		return nil
	}
	detail := state.Exhausted
	if maxCredits > 0 && state.State == worker.CreditsExact && !state.Gap && state.LastNanoAIU != nil &&
		*state.LastNanoAIU/worker.NanoAIUPerCredit >= int64(maxCredits) {
		detail = fmt.Sprintf("Copilot CLI session limit reached (%s/%d AI credits used).", worker.FormatCredits(*state.LastNanoAIU), maxCredits)
	} else if maxCredits > 0 && !strings.Contains(detail, "AI credits used") {
		if state.LastNanoAIU != nil && *state.LastNanoAIU > 0 && state.State != worker.CreditsUnavailable {
			detail += fmt.Sprintf(" Last checkpoint: %s/%d AI credits used.", worker.FormatCredits(*state.LastNanoAIU), maxCredits)
		} else {
			detail += fmt.Sprintf(" AI credits used unknown (cap %d).", maxCredits)
		}
	}
	return fmt.Errorf("%s To continue, restart with a higher cap by starting a new worker with start --runtime copilot --max-credits N", detail)
}

type requestCredits struct {
	record             func(string, worker.SessionCredits, worker.RequestUsage) error
	openCalls          map[string]int
	baseline           *int64
	baselineSet        bool
	awaitingCheckpoint bool
	reading            *worker.Credits
	canceled           bool
}

func (r *requestCredits) startCall(s *Session, agent string) {
	m := &s.creditMeter
	m.previous = nil
	r.setBaseline(m.state)
	if r.openCalls == nil {
		r.openCalls = make(map[string]int)
	}
	r.openCalls[agent]++
	r.awaitingCheckpoint = true
	changed := r.makePartial()
	if changed || !m.state.Gap {
		// Record that the counter may advance as soon as the model runs.
		// A service restart before the checkpoint retains that uncertainty.
		m.state.Gap = true
		r.save(s)
	}
}

func (r *requestCredits) finishCall(agent string) {
	if r.openCalls[agent] > 1 {
		r.openCalls[agent]--
	} else {
		delete(r.openCalls, agent)
	}
}

func (r *requestCredits) makePartial() bool {
	if r.reading == nil || r.reading.State != worker.CreditsExact {
		return false
	}
	reading := *r.reading
	reading.State = worker.CreditsPartial
	if reading.NanoAIU != nil && *reading.NanoAIU == 0 {
		reading.NanoAIU, reading.Measured = nil, false
	}
	r.reading = &reading
	return true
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
	callOpen := len(request.openCalls) != 0
	m.state.Gap = callOpen || state == worker.CreditsUnavailable
	request.awaitingCheckpoint = callOpen

	reading := &worker.Credits{State: state}
	if state != worker.CreditsUnavailable {
		if request.baseline == nil || request.canceled || callOpen {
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
	gap := r.reading == nil || r.awaitingCheckpoint || len(r.openCalls) != 0
	changed := gap && !m.state.Gap
	if r.reading == nil {
		r.setBaseline(m.state)
		r.reading = &worker.Credits{State: worker.CreditsPartial}
		changed = true
	} else if gap || canceled {
		changed = r.makePartial() || changed
	}
	if gap {
		m.state.Gap = true
	}
	if changed {
		r.save(s)
	}
}

func (s *Session) markCreditsExhausted(r *requestCredits, detail string) {
	s.creditMeter.state.Exhausted = s.imported.diagnostic(detail)
	if r != nil {
		r.save(s)
	}
}

func (s *Session) retryExhaustionWrite() error {
	m := &s.creditMeter
	if m.exhaustionWriteErr != nil && m.previous != nil {
		m.previous.save(s)
	}
	return m.exhaustionWriteErr
}

func (r *requestCredits) save(s *Session) {
	if r.record == nil {
		return
	}
	m := &s.creditMeter
	err := r.record(s.sessionID, m.state, worker.RequestUsage{Credits: r.reading})
	if err != nil {
		log.Printf("Copilot CLI session %s: %v", s.sessionID, err)
	}
	if m.state.Exhausted != "" && !m.exhaustionSaved {
		m.exhaustionSaved, m.exhaustionWriteErr = err == nil, err
	}
}

// handleIdle takes an event that belongs to no prompt: late credits of the
// request before. It refuses what Copilot asks for, and reports whether Copilot
// started a model call, which no request asked for (stopWorking). The credits
// of such a call belong to the request before too, or leave them partial.
func (s *Session) handleIdle(event message) (works bool) {
	if event.Method == sessionEventMethod {
		var params sessionEvent
		if decode(event.Params, &params) && params.SessionID == s.sessionID {
			switch {
			case params.Type == "session.usage_checkpoint":
				s.checkpoint(nil, params.Data.creditCheckpoint)
			case params.Type == "model.call_start":
				works = true
				if previous := s.creditMeter.previous; previous != nil {
					previous.startCall(s, params.modelAgent())
					s.creditMeter.previous = previous
				}
			case params.Type == "model.call_finished" && s.creditMeter.previous != nil:
				s.creditMeter.previous.finishCall(params.modelAgent())
			case params.Type == "session.error" && params.isCreditCapError():
				s.markCreditsExhausted(s.creditMeter.previous, s.imported.diagnostic(params.errorText()))
			}
		}
	}
	s.ignore(event)
	return works
}

// drainIdle handles buffered traffic even when the worker already has
// another request queued and never entered its idle wait, also what arrives
// while it does. A Copilot that works without a request is ended.
func (s *Session) drainIdle() {
	for s.conn.running() {
		select {
		case event, ok := <-s.conn.messages:
			if ok && s.handleIdle(event) {
				s.stopWorking()
			}
		default:
			return
		}
	}
	s.endProcess()
}
