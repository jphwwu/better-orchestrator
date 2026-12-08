package local

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestClaudeHookSessionIDMatchesServeSession(t *testing.T) {
	// Leave room for the derived ID in the Unix domain socket path.
	root, err := os.MkdirTemp("/tmp", "bo-id-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv(stateDirectoryEnv, root)

	const rawID = "c861ce79-1234-4abc-8def-abcdef123456"
	input := strings.NewReader(`{"session_id":"` + rawID + `","agent_id":"explore","hook_event_name":"SubagentStart"}`)
	if err := RecordClaudeHook(input); err != nil {
		t.Fatal(err)
	}

	var info SessionInfo
	t.Setenv("CLAUDE_CODE_SESSION_ID", rawID)
	t.Setenv("CODEX_THREAD_ID", "")
	err = ServeSession(context.Background(), "codex", SessionOptions{}, func(_ context.Context, _ *core.Service, session *Session) error {
		info = session.Info()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	log := filepath.Join(root, "native", "claude", info.ID+".jsonl")
	if info.IDSource != "claude-session" || info.ID != "485ea6cd4fae60747adebd" {
		t.Fatalf("unexpected session identity: %+v", info)
	}
	if _, err := os.Stat(log); err != nil {
		t.Fatalf("no hook log under the serving session ID: %v", err)
	}
}

func TestClaudeSubagentsWithoutStartAreNotListed(t *testing.T) {
	t.Setenv(stateDirectoryEnv, filepath.Join(t.TempDir(), "state"))

	// A helper's stop has no agent type; a real subagent's events carry one.
	record := func(session, agent, event, agentType string) {
		t.Helper()
		input := strings.NewReader(`{"session_id":"` + session + `","agent_id":"` + agent +
			`","agent_type":"` + agentType + `","hook_event_name":"` + event + `","cwd":"/path/to/checkout"}`)
		if err := RecordClaudeHook(input); err != nil {
			t.Fatal(err)
		}
	}
	record("mixed", "worker", "SubagentStart", "Explore")
	record("mixed", "worker", "SubagentStop", "Explore")
	// The start of this one rotated out of the log, but its stop names its type.
	record("mixed", "rotated", "SubagentStop", "general-purpose")
	record("mixed", "helper", "SubagentStop", "")
	record("helpers-only", "summary", "SubagentStop", "")

	sessions, err := ClaudeSubagentSessionsAt(time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}

	subagents := make(map[string][]string)
	lastEvent := make(map[string]time.Time)
	for _, session := range sessions {
		lastEvent[session.ClaudeID] = session.LastEvent
		for _, agent := range session.Subagents {
			subagents[session.ClaudeID] = append(subagents[session.ClaudeID], agent.ID)
		}
	}
	if !slices.Equal(subagents["mixed"], []string{"worker", "rotated"}) {
		t.Fatalf("subagents of mixed = %v, want the worker and the one without a start but with a type", subagents["mixed"])
	}
	if _, found := lastEvent["helpers-only"]; found {
		t.Fatalf("a session with only helper stops is listed: %v", sessions)
	}

	// The helper's stop is the newest event of the log, but not the session's.
	log, err := os.ReadFile(filepath.Join(os.Getenv(stateDirectoryEnv), "native", "claude", claudeSessionID("mixed")+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var newest claudeSubagentEvent
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		var event claudeSubagentEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.AgentID == "helper" {
			newest = event
		}
	}
	if !lastEvent["mixed"].Before(newest.Time) {
		t.Fatalf("last event %v does not stay before the helper's %v", lastEvent["mixed"], newest.Time)
	}
}

func TestClaudeHookLogStaysBelowItsLimit(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	const limit = 4 << 10

	const rawID = "size-test-session"
	for i := 0; i < 200; i++ {
		input := strings.NewReader(`{"session_id":"` + rawID + `","agent_id":"agent-` + strings.Repeat("x", i%7) +
			`","agent_type":"Explore","hook_event_name":"SubagentStart","cwd":"/path/to/checkout"}`)
		if err := recordClaudeHook(input, limit); err != nil {
			t.Fatal(err)
		}
	}

	info, err := os.Stat(filepath.Join(root, "native", "claude", claudeSessionID(rawID)+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > limit {
		t.Fatalf("log is %d bytes, limit %d", info.Size(), limit)
	}

	sessions, err := ClaudeSubagentSessionsAt(time.Now(), 0)
	if err != nil || len(sessions) != 1 || len(sessions[0].Subagents) == 0 {
		t.Fatalf("compacted log unreadable: %+v, %v", sessions, err)
	}
}

func subagentStartInput(sessionID, agentID string) *strings.Reader {
	return strings.NewReader(`{"session_id":"` + sessionID + `","agent_id":"` + agentID +
		`","agent_type":"Explore","hook_event_name":"SubagentStart","cwd":"/path/to/checkout"}`)
}

func TestClaudeHookLogNeverLooksEmptyWhileItIsCompacted(t *testing.T) {
	t.Setenv(stateDirectoryEnv, filepath.Join(t.TempDir(), "state"))
	const limit = 2 << 10
	if err := recordClaudeHook(subagentStartInput("compaction-session", "first"), limit); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 2000 && !stop.Load(); i++ {
			if err := recordClaudeHook(subagentStartInput("compaction-session", "agent-"+strconv.Itoa(i)), limit); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()

	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}

		sessions, err := ClaudeSubagentSessionsAt(time.Now(), 0)
		if err == nil && (len(sessions) != 1 || len(sessions[0].Subagents) == 0) {
			err = fmt.Errorf("a poll during compaction saw an empty or partial log: %+v", sessions)
		}
		if err != nil {
			stop.Store(true)
			<-done
			t.Fatal(err)
		}
	}
}

func TestClaudeHookEventsWrittenDuringACompactionAreKept(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	const limit = 32 << 10
	const rawID = "concurrent-session"

	// Fill the log close to its limit, so the first concurrent event compacts it.
	for i := 0; ; i++ {
		if err := recordClaudeHook(subagentStartInput(rawID, "filler-"+strconv.Itoa(i)), limit); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(root, "native", "claude", claudeSessionID(rawID)+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > limit-150 {
			break
		}
	}

	var writers sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		writers.Go(func() {
			errs <- recordClaudeHook(subagentStartInput(rawID, "concurrent-"+strconv.Itoa(i)), limit)
		})
	}
	writers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	sessions, err := ClaudeSubagentSessionsAt(time.Now(), 0)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	for i := 0; i < 32; i++ {
		id := "concurrent-" + strconv.Itoa(i)
		if !slices.ContainsFunc(sessions[0].Subagents, func(agent ClaudeSubagent) bool { return agent.ID == id }) {
			t.Errorf("event of %s was lost during the compaction", id)
		}
	}
}
