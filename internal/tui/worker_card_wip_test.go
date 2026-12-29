package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerCardShowsOnlyItsLatestRecordedWIP(t *testing.T) {
	const commit = `"wip_commit":"1234567890abcdef1234567890abcdef12345678"`
	for _, tc := range []struct {
		name, status, mode, fields, wantWord string
		wantWIP                              bool
	}{
		{"failed", "failed", "auto", commit + `,"commits":0`, "failed", true},
		{"failed after a worker commit", "failed", "auto", commit + `,"commits":1`, "failed", true},
		{"canceled", "canceled", "auto", commit + `,"commits":0`, "canceled", true},
		{"interrupted with recorded WIP", "interrupted", "auto", commit + `,"worktree_outcome":"unknown"`, "ready", true},
		{"known save with broker warning", "failed", "auto", commit + `,"wip_message":"broker could not record it"`, "failed", true},
		{"failed save", "failed", "auto", `"commits":0,"wip_message":"no WIP commit was made"`, "no worker commit · failed", false},
		{"uncertain save", "failed", "auto", `"worktree_outcome":"unknown","wip_message":"branch tip uncertain"`, "commit unknown · failed", false},
		{"older response", "failed", "auto", `"error":"failed"`, "failed", false},
		{"commit never", "failed", "never", commit + `,"commits":0`, "failed", false},
		{"successful follow-up", "completed", "auto", `"commits":1`, "completed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, grouping := range []local.WorkerGrouping{local.GroupByConversation, local.GroupFlat} {
				m := cardStateModel()
				m.width = 100
				m.settings = &local.TUISettings{WorkerGrouping: grouping}
				m.sessions[0].info.Shared = true
				m.data.Workers = m.data.Workers[2:3]
				w := &m.data.Workers[0]
				w.Role, w.Commit = "writing", worker.CommitMode(tc.mode)
				w.RequestIDs = []string{"old-wip", w.LatestRequestID}
				m.data.Requests["old-wip"] = core.Request{Status: "failed", WIPCommit: "old-wip", ResultRead: true}

				r := core.Request{Status: tc.status, ResultRead: true}
				if err := json.Unmarshal([]byte(`{`+tc.fields+`}`), &r); err != nil {
					t.Fatal(err)
				}
				m.data.Requests[w.LatestRequestID] = r
				if info := m.cardInfo(*w); info.word != tc.wantWord {
					t.Errorf("%s card state = %q, want %q", grouping, info.word, tc.wantWord)
				}
				shown := strings.Join(screen(m), "\n")
				if strings.Contains(shown, "WIP saved") != tc.wantWIP || strings.Contains(shown, "no commit") {
					t.Errorf("%s card, want WIP saved = %t:\n%s", grouping, tc.wantWIP, shown)
				}
			}
		})
	}
}
