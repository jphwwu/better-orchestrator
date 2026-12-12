package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

var expiryNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// claudeLogFixture writes a hook log with the given events into the state directory
// of the test and sets the log's modification time to modified.
func claudeLogFixture(t *testing.T, rawSessionID string, modified time.Time, events ...claudeSubagentEvent) string {
	t.Helper()
	root := os.Getenv(stateDirectoryEnv)
	if root == statetest.Directory {
		root = filepath.Join(t.TempDir(), "state")
		t.Setenv(stateDirectoryEnv, root)
	}

	directory := filepath.Join(root, "native", "claude")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, filepath.Join(root, "native"), directory} {
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}

	var data []byte
	for _, event := range events {
		event.SessionID = rawSessionID
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		data = append(append(data, line...), '\n')
	}

	path := filepath.Join(directory, claudeSessionID(rawSessionID)+".jsonl")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}

	return path
}

func agentEvent(event, agentID string, at time.Time) claudeSubagentEvent {
	return claudeSubagentEvent{Event: event, AgentID: agentID, Time: at, AgentType: "Explore", Directory: "/path/to/checkout"}
}

func subagentIDs(sessions []ClaudeSubagentSession) map[string]bool {
	found := make(map[string]bool)
	for _, session := range sessions {
		for _, agent := range session.Subagents {
			found[agent.ID] = true
		}
	}

	return found
}

func TestFinishedSubagentsLeaveTheListAfterTheDelay(t *testing.T) {
	now := expiryNow
	claudeLogFixture(t, "recent-session", now,
		agentEvent(subagentStart, "stale", now.Add(-3*time.Hour)),
		agentEvent(subagentStop, "stale", now.Add(-2*time.Hour)),
		agentEvent(subagentStart, "fresh", now.Add(-11*time.Minute)),
		agentEvent(subagentStop, "fresh", now.Add(-10*time.Minute)),
	)

	sessions, err := ClaudeSubagentSessionsAt(now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	found := subagentIDs(sessions)
	if found["stale"] || !found["fresh"] || len(sessions) != 1 {
		t.Fatalf("with a one hour delay want only the subagent finished ten minutes ago: %+v", sessions)
	}
}

func TestSessionWithoutVisibleSubagentsLeavesAfterTheDelay(t *testing.T) {
	now := expiryNow
	// The log was touched just now, so only its events decide.
	claudeLogFixture(t, "old-session", now,
		agentEvent(subagentStart, "gone", now.Add(-5*time.Hour)),
		agentEvent(subagentStop, "gone", now.Add(-4*time.Hour)),
	)

	sessions, err := ClaudeSubagentSessionsAt(now, 24*time.Hour)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("within the delay the session stays: %+v, %v", sessions, err)
	}

	sessions, err = ClaudeSubagentSessionsAt(now, time.Hour)
	if err != nil || len(sessions) != 0 {
		t.Fatalf("a session whose last event is older than the delay has no tab: %+v, %v", sessions, err)
	}
}

func TestSessionWithARunningSubagentOutlivesTheDelay(t *testing.T) {
	now := expiryNow
	claudeLogFixture(t, "running-session", now,
		agentEvent(subagentStart, "running", now.Add(-20*time.Hour)),
		agentEvent(subagentStart, "done", now.Add(-19*time.Hour)),
		agentEvent(subagentStop, "done", now.Add(-18*time.Hour)),
	)

	sessions, err := ClaudeSubagentSessionsAt(now, time.Hour)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}

	found := subagentIDs(sessions)
	if !found["running"] || found["done"] {
		t.Fatalf("want the running subagent only: %+v", sessions[0].Subagents)
	}
}

func TestOffKeepsEverySessionAndSubagent(t *testing.T) {
	now := expiryNow
	old := now.Add(-30 * 24 * time.Hour)
	claudeLogFixture(t, "ancient-session", old,
		agentEvent(subagentStart, "ancient", old),
		agentEvent(subagentStop, "ancient", old.Add(time.Minute)),
	)

	sessions, err := ClaudeSubagentSessionsAt(now, 0)
	if err != nil || len(sessions) != 1 || !subagentIDs(sessions)["ancient"] {
		t.Fatalf("off keeps everything: %+v, %v", sessions, err)
	}
}

func TestRunningSubagentInALogUntouchedForHoursKeepsItsTab(t *testing.T) {
	now := expiryNow
	started := now.Add(-20 * time.Hour)
	claudeLogFixture(t, "long-running-session", started, agentEvent(subagentStart, "busy", started))

	sessions, err := ClaudeSubagentSessionsAt(now, time.Hour)
	if err != nil || len(sessions) != 1 || !subagentIDs(sessions)["busy"] {
		t.Fatalf("a running subagent lost its tab: %+v, %v", sessions, err)
	}
}

// Claude Code does not report a stop for every subagent, so silence for a day
// ends the subagent instead of keeping its tab forever.
func TestSubagentWithoutAStopLeavesAfterADayOfSilence(t *testing.T) {
	now := expiryNow
	started := now.Add(-25 * time.Hour)
	claudeLogFixture(t, "abandoned-session", started, agentEvent(subagentStart, "lost", started))

	sessions, err := ClaudeSubagentSessionsAt(now, time.Hour)
	if err != nil || len(sessions) != 0 {
		t.Fatalf("a subagent silent for a day kept its tab: %+v, %v", sessions, err)
	}

	sessions, err = ClaudeSubagentSessionsAt(now, 7*24*time.Hour)
	if err != nil || !subagentIDs(sessions)["lost"] || !sessions[0].Subagents[0].Lost {
		t.Fatalf("within a longer delay the subagent stays, as lost: %+v, %v", sessions, err)
	}

	sessions, err = ClaudeSubagentSessionsAt(now, 0)
	if err != nil || !subagentIDs(sessions)["lost"] || !sessions[0].Subagents[0].Lost {
		t.Fatalf("with auto-close off the subagent stays, as lost: %+v, %v", sessions, err)
	}

	sessions, err = ClaudeSubagentSessionsAt(now.Add(-2*time.Hour), 0)
	if err != nil || !subagentIDs(sessions)["lost"] || sessions[0].Subagents[0].Lost {
		t.Fatalf("silent for less than a day the subagent may still run: %+v, %v", sessions, err)
	}
}

func TestUnchangedLogsAreNotParsedAgain(t *testing.T) {
	now := expiryNow
	old := now.Add(-3 * time.Hour)
	path := claudeLogFixture(t, "finished-session", old,
		agentEvent(subagentStart, "a1", old.Add(-time.Hour)),
		agentEvent(subagentStop, "a1", old),
	)
	if sessions, err := ClaudeSubagentSessionsAt(now, time.Hour); err != nil || len(sessions) != 0 {
		t.Fatalf("a finished session older than the delay has no tab: %+v, %v", sessions, err)
	}

	// The same bytes with the stop of another subagent: parsed again, a1
	// would run. Size and modification time stay, so the log counts as
	// unchanged.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := []byte(strings.Replace(string(data), `"agent_id":"a1"`, `"agent_id":"a2"`, 2))
	changed = []byte(strings.Replace(string(changed), `"agent_id":"a2"`, `"agent_id":"a1"`, 1))
	if len(changed) != len(data) || string(changed) == string(data) {
		t.Fatal("the rewritten log must differ with the same size")
	}
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if sessions, err := ClaudeSubagentSessionsAt(now, time.Hour); err != nil || len(sessions) != 0 {
		t.Fatalf("an unchanged log was parsed again: %+v, %v", sessions, err)
	}

	// A new modification time makes the log count as changed.
	touched := old.Add(time.Minute)
	if err := os.Chtimes(path, touched, touched); err != nil {
		t.Fatal(err)
	}
	if sessions, err := ClaudeSubagentSessionsAt(now, time.Hour); err != nil || !subagentIDs(sessions)["a1"] {
		t.Fatalf("a changed log was not parsed again: %+v, %v", sessions, err)
	}
}
