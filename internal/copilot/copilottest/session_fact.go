package copilottest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const (
	RememberSessionFactTask = "Remember this fixture detail: "
	RecallSessionFactTask   = "Recall the fixture detail."
)

// The fixture stores the detail in the fake native session, outside the
// repository. The test can distinguish session/load from a new session
// that receives excerpts of the earlier prompt.
func (s *server) sessionFactPath() string {
	return filepath.Join(os.Getenv("COPILOT_HOME"), "session-state", s.sessionID, "fixture-detail")
}

func (s *server) rememberSessionFact(id json.RawMessage, fact string) error {
	if err := os.WriteFile(s.sessionFactPath(), []byte(fact), 0o600); err != nil {
		return fmt.Errorf("save fake session detail: %w", err)
	}
	if err := s.say("Saved the fixture detail."); err != nil {
		return err
	}
	return s.finish(id, "end_turn")
}

func (s *server) recallSessionFact(id json.RawMessage) error {
	fact, err := os.ReadFile(s.sessionFactPath())
	if err != nil {
		return fmt.Errorf("read fake session detail: %w", err)
	}
	if err := s.say(string(fact)); err != nil {
		return err
	}
	return s.finish(id, "end_turn")
}
