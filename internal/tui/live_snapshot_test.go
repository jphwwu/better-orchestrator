package tui

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestUnchangedRefreshKeepsTheConversationAndClearsAConnectionError(t *testing.T) {
	m := testModel(160, 24)
	want := workerIDs(m)
	before := m.data
	m.err = errors.New("connection lost")
	next, _ := m.Update(snapshotMessage{sessionID: m.current, client: m.client, unchanged: true})
	updated := next.(model)
	if updated.err != nil {
		t.Fatalf("connection error survived a successful refresh: %v", updated.err)
	}
	if got := workerIDs(updated); !slices.Equal(got, want) || len(before.Requests) != len(updated.data.Requests) {
		t.Fatalf("unchanged refresh replaced conversation: workers %v, want %v", got, want)
	}
}

func TestUnchangedRefreshLetsAWorkerAgeOutOfScope(t *testing.T) {
	m := testModel(160, 24)
	common, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.scope = &local.RepositoryScope{CommonDir: common}
	now := time.Now()
	m.clock = func() time.Time { return now }
	snapshot := core.Snapshot{
		Workers:  []core.Worker{{ID: "worker", Status: "ready", RequestIDs: []string{"request"}, Worktree: &core.Worktree{CommonDir: common}}},
		Requests: map[string]core.Request{"request": {FinishedAt: now.Add(-idleLimit + time.Second)}},
	}
	m.liveView = &local.SnapshotView{Data: snapshot}
	m.applySnapshot(snapshot)
	if len(m.data.Workers) != 1 {
		t.Fatal("the worker was hidden before reaching the idle cutoff")
	}
	now = now.Add(2 * time.Second)
	next, _ := m.Update(snapshotMessage{sessionID: m.current, client: m.client, unchanged: true})
	updated := next.(model)
	if len(updated.data.Workers) != 0 || updated.hidden != 1 {
		t.Fatalf("unchanged refresh missed the idle cutoff: visible %v, hidden %d", workerIDs(updated), updated.hidden)
	}
}

func TestToolOutputSubscriptionsFollowTheSelectedExpandedGroups(t *testing.T) {
	m := testModel(160, 24)
	m.data = core.Snapshot{
		Workers: []core.Worker{{ID: "a", RequestIDs: []string{"old", "new"}}, {ID: "b", RequestIDs: []string{"other"}}},
		Requests: map[string]core.Request{
			"old":   {Status: "completed", ToolGroups: []core.ToolGroup{{TurnID: "old", ItemID: "tool"}}},
			"new":   {Status: "working", ToolGroups: []core.ToolGroup{{TurnID: "new", ItemID: "tool"}}},
			"other": {Status: "working", ToolGroups: []core.ToolGroup{{TurnID: "other", ItemID: "tool"}}},
		},
	}
	m.expandedGroups = map[toolGroupKey]bool{
		{workerID: "a", requestID: "old", turnID: "old", itemID: "tool"}:     true,
		{workerID: "a", requestID: "new", turnID: "new", itemID: "tool"}:     true,
		{workerID: "b", requestID: "other", turnID: "other", itemID: "tool"}: true,
	}
	if got := m.openToolOutputs(); !slices.Equal(got, []core.TUIToolKey{{RequestID: "new", TurnID: "new", ItemID: "tool"}}) {
		t.Fatalf("tool subscriptions = %+v, want only the unfolded group of the selected worker", got)
	}
}

func TestRestartDialogShowsTheTaskOnceItsConversationLoads(t *testing.T) {
	m := testModel(160, 24)
	m.openRunningRestart(m.data.Workers[0], core.Request{Receipt: core.Receipt{RequestID: "r1"}})
	if lines := strings.Join(m.restartLines(100), " "); !strings.Contains(lines, "Implement the feature.") {
		t.Fatalf("the restart dialog omitted the loaded task: %q", lines)
	}
}
