package copilottest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ExhaustCreditsTask = "Use up the credits."
	// These tasks arrange unmeasured event sequences to exercise how the
	// service handles ambiguous or incomplete credit reports.
	DuplicateDuringCallTask      = "Repeat a checkpoint during a call."
	LateDuringCallTask           = "Delay a checkpoint until the next call."
	CheckpointDuringSubagentTask = "Exit during a subagent call."
	CreditWaitBeforeModelTask    = "Wait before calling the model."
	CreditFollowUpWaitTask       = "Hold the next model call open."
	CreditCapNoticeTask          = "Refuse without starting the model."
	// CreditLimitAfterReportTask has the model write its report, after which
	// Copilot adds its own limit notice as a message of its own and ends the
	// turn without a session.error (the shape of the ticket 107 report; the
	// order and the missing error are assumed from it).
	CreditLimitAfterReportTask = "Write the report and reach the limit."
	// CreditLimitReport is the text the model writes for that task.
	CreditLimitReport = "Report: the three findings are written down."
	// SpendingNoticeTask has Copilot name the credits used so far between the
	// model's messages and after its report (measured with 1.0.129).
	SpendingNoticeTask = "Write the report with half of the limit used."
	// SpendTask starts a task whose turn ends with the counter at the number
	// behind it, in credits. With OwnTurn and perhaps a further number behind
	// that, Copilot starts a turn of its own a moment after the answer, whose
	// checkpoint has that number, or which brings none.
	SpendTask = "Spend credits until "
	OwnTurn   = " and go on alone"
)

const exhaustedMessage = "Session limit reached (30.04/30 AI credits used). Increase or remove the session limit to continue."

func (s *server) exhaustCredits(id json.RawMessage) error {
	if !slices.Contains(os.Args, "--max-ai-credits=30") {
		return s.finish(id, "end_turn")
	}
	if err := s.modelFinished(""); err != nil {
		return err
	}
	// Measured error and checkpoint. Their relative order is assumed.
	capError := s.creditCapError
	late := scenario(CreditErrorAfterAnswer)
	afterCheckpoint := scenario(CreditErrorAfterCheckpoint)
	if !late && !afterCheckpoint {
		if err := capError(); err != nil {
			return err
		}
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
	if afterCheckpoint {
		if err := capError(); err != nil {
			return err
		}
	}
	if err := s.idle(); err != nil {
		return err
	}
	if err := s.answer(id, "end_turn"); err != nil {
		return err
	}
	if late {
		time.Sleep(300 * time.Millisecond)
		return capError()
	}
	if scenario(ExitAfterCreditCap) {
		os.Exit(0)
	}
	return nil
}

func (s *server) limitAfterReport(id json.RawMessage) error {
	const notice = "Info: Session limits reached. Increase or unset the session limit to continue."
	if err := s.say(CreditLimitReport); err != nil {
		return err
	}
	if err := s.say(notice); err != nil {
		return err
	}
	s.exhausted = true
	if err := os.WriteFile(s.exhaustedFile(), []byte("exhausted"), 0600); err != nil {
		return err
	}
	return s.finish(id, "end_turn")
}

func (s *server) spendingNotices(id json.RawMessage) error {
	for _, text := range []string{
		"I will read the files first.",
		"Info: Session limits: 16.91/30 AI credits used.",
		CreditLimitReport,
		"Info: Session limits: 27.6/30 AI credits used. If this session continues, the next model call is final; tools will be disabled.",
	} {
		if err := s.say(text); err != nil {
			return err
		}
	}
	return s.finish(id, "end_turn")
}

func (s *server) spend(id json.RawMessage, task string) error {
	counted, alone, ownTurn := strings.Cut(task, OwnTurn)
	checkpoint := func(credits string) error {
		total, err := strconv.ParseInt(strings.TrimSpace(credits), 10, 64)
		if err != nil {
			return err
		}
		s.totalNanoAIU = total * 1_000_000_000
		return s.event("session.usage_checkpoint", packet{"totalNanoAiu": s.totalNanoAIU})
	}
	if err := errors.Join(s.modelFinished(""), checkpoint(counted), s.idle(), s.answer(id, "end_turn")); err != nil || !ownTurn {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	err := errors.Join(s.event("model.call_start", packet{"model": s.config["model"]}), s.modelFinished(""))
	if err == nil && strings.TrimSpace(alone) != "" {
		err = checkpoint(alone)
	}
	return err
}

func (s *server) creditCapError() error {
	return s.event("session.error", packet{
		"errorType": "session_limits", "errorCode": "ai_credit_soft_cap_exhausted", "message": exhaustedMessage,
	})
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
	// The relative position of a cap error and an ensuing process exit
	// are assumed. The notice for later prompts at the cap is measured.
	CreditErrorAfterCheckpoint = "credit-error-after-checkpoint"
	CreditErrorAfterAnswer     = "credit-error-after-answer"
	ExitAfterCreditCap         = "exit-after-credit-cap"
	// Replaying checkpoints during load, and a counter starting over
	// instead of continuing, are assumed. Continuation was measured.
	CreditsReplayOnLoad = "credits-replay-on-load"
	CreditsResetOnLoad  = "credits-reset-on-load"
)

func (s *server) modelEvent(kind, agent string, data packet) error {
	if agent == "" {
		return s.event(kind, data)
	}
	return s.send(packet{"method": "github.com/copilot/sessionEvent", "params": packet{
		"sessionId": s.sessionID, "agentId": agent, "type": kind, "data": data,
	}})
}

func (s *server) modelFinished(agent string) error {
	return s.modelEvent("model.call_finished", agent, packet{"dispatchDurationMs": 1200, "outcome": "success"})
}

func (s *server) idle() error {
	if err := s.event("assistant.idle", packet{}); err != nil {
		return err
	}
	return s.event("session.idle", packet{})
}

func (s *server) interleaveCredits(id json.RawMessage, task string) error {
	if task == CheckpointDuringSubagentTask {
		if err := s.modelFinished(""); err != nil {
			return err
		}
		if err := s.modelEvent("model.call_start", "subagent", packet{"model": s.config["model"]}); err != nil {
			return err
		}
	}
	if task == LateDuringCallTask {
		s.totalNanoAIU += 100_000_000
	}
	if err := s.event("session.usage_checkpoint", packet{"totalNanoAiu": s.totalNanoAIU}); err != nil {
		return err
	}
	if task == CheckpointDuringSubagentTask {
		os.Exit(3)
	}
	if err := s.say("Waiting after the checkpoint."); err != nil {
		return err
	}
	return s.hold(id)
}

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
