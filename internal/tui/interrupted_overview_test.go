package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/muesli/termenv"
)

func TestInterruptedWorkerCardsKeepWorkerAndRequestStateSeparate(t *testing.T) {
	lipgloss.SetColorProfile(termenv.Ascii)
	for _, group := range []local.WorkerGrouping{local.GroupByConversation, local.GroupByRun, local.GroupByState, local.GroupFlat} {
		for _, width := range []int{32, 65, 150} {
			for _, tc := range []struct {
				worker, latest, want, note string
			}{
				{"ready", "interrupted", "ready", "interrupted"},
				{"ready", "", "ready", "outcome unknown"},
				{"ready", "newer status", "ready", "outcome unknown"},
				{"ready", "completed", "check failed", "prior interruption"},
				{"working", "working", "working", "prior interruption"},
				{"awaiting answer", "working", "answer", "prior interruption"},
				{"awaiting approval", "working", "approval", "prior interruption"},
			} {
				m := oneWorkerModel(tc.worker, core.Request{Status: tc.latest})
				m.width = width
				m.settings = &local.TUISettings{WorkerGrouping: group}
				w := &m.data.Workers[0]
				w.Name = strings.Repeat("W", 60)
				w.RequestIDs = []string{"old", "r"}
				m.data.Requests["old"] = core.Request{Status: "interrupted"}
				if tc.latest == "completed" {
					m.data.Requests["r"] = core.Request{Status: "completed", Check: &core.CheckRun{Status: "failed"}}
				}
				g := m.geometry()
				card := strings.Join(m.workerList(g.workers.w-2, g), "\n")
				if !strings.Contains(card, tc.want) || !strings.Contains(card, tc.note) ||
					strings.Contains(card, "ready, read") || strings.Contains(card, "completed") && tc.latest != "completed" {
					t.Errorf("%s at %d, %s/%s: expected %q and %q in\n%s", group, width, tc.worker, tc.latest, tc.want, tc.note, card)
				}
			}
		}
	}
}
