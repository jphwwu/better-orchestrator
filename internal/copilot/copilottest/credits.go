package copilottest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
)

const ExhaustCreditsTask = "Use up the credits."

const exhaustedMessage = "Session limit reached (30.04/30 AI credits used). Increase or remove the session limit to continue."

func (s *server) exhaustCredits(id json.RawMessage) error {
	if !slices.Contains(os.Args, "--max-ai-credits=30") {
		return s.finish(id, "end_turn")
	}
	if err := s.event("model.call_finished", packet{"dispatchDurationMs": 1200, "outcome": "success"}); err != nil {
		return err
	}
	// Measured error and checkpoint. Their relative order is assumed.
	if err := s.event("session.error", packet{
		"errorType": "session_limits", "errorCode": "ai_credit_soft_cap_exhausted", "message": exhaustedMessage,
	}); err != nil {
		return err
	}
	s.totalNanoAIU = 30_040_000_000
	s.exhausted = true
	// Assumed on-disk fixture. Only the fact that the real cap holds for
	// later prompts in the session was measured.
	if err := os.WriteFile(s.exhaustedFile(), []byte("exhausted"), 0600); err != nil {
		return err
	}
	if err := s.event("session.usage_checkpoint", packet{"totalNanoAiu": s.totalNanoAIU}); err != nil {
		return err
	}
	return s.answer(id, "end_turn")
}

func (s *server) exhaustedFile() string {
	return filepath.Join(os.Getenv("COPILOT_HOME"), "session-state", s.sessionID, "fake-exhausted")
}

func (s *server) refuseExhaustedPrompt(id json.RawMessage) error {
	const notice = "Info: Session limit reached. Increase or unset the session limit to continue."
	if err := s.say(notice); err != nil {
		return err
	}
	return s.result(id, packet{"stopReason": "end_turn"})
}

const (
	// These schedules and status fields are assumed. Only the default
	// checkpoint before the answer, with no status, was measured.
	CreditsPartial     = "credits-partial"
	CreditsUnavailable = "credits-unavailable"
	CreditsAfterAnswer = "credits-after-answer"
	// Replaying checkpoints during load, and a counter starting over
	// instead of continuing, are assumed. Continuation was measured.
	CreditsReplayOnLoad = "credits-replay-on-load"
	CreditsResetOnLoad  = "credits-reset-on-load"
)

func (s *server) nextCheckpoint() packet {
	// Measured cumulative counts for the first two turns. Further turns'
	// increments and the legacy field are synthetic.
	if s.totalNanoAIU == 0 && s.loaded && scenario(CreditsResetOnLoad) {
		s.totalNanoAIU = 333_000_000
	} else if s.totalNanoAIU == 0 {
		s.totalNanoAIU = 15_680_000_000
	} else {
		s.totalNanoAIU += 430_000_000
	}
	data := packet{"totalNanoAiu": s.totalNanoAIU, "totalPremiumRequests": 1}
	switch {
	case scenario(CreditsPartial):
		data["aiCreditsStatus"] = "partial"
	case scenario(CreditsUnavailable):
		data["aiCreditsStatus"] = "unavailable"
	}
	return data
}

func (s *server) loadCredits() error {
	if _, err := os.Stat(s.exhaustedFile()); err == nil {
		s.exhausted = true
	}
	if !scenario(CreditsReplayOnLoad) {
		return nil
	}
	if !scenario(CreditsResetOnLoad) {
		s.totalNanoAIU = 15_680_000_000
	}
	for _, earlier := range []int64{1_000_000_000, 15_680_000_000} {
		if err := s.event("session.usage_checkpoint", packet{"totalNanoAiu": earlier}); err != nil {
			return err
		}
	}
	return nil
}
