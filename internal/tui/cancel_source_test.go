package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRequestViewNamesWhoCanceledTheRequest(t *testing.T) {
	for _, tc := range []struct {
		source *core.CancelSource
		want   string
	}{
		{&core.CancelSource{Source: core.CancelFromCoordinator, Action: "cancel", OwnerLabel: "api · claude"}, "canceled by the coordinating agent api · claude"},
		{&core.CancelSource{Source: core.CancelFromTUI, Action: "cancel"}, "canceled in the TUI"},
		// A request recorded before the service kept the source.
		{nil, "canceled by an unknown source"},
	} {
		m := testModel(120, 30)
		m.data.Workers = []core.Worker{{
			ID: "w1", Repository: "/src/api", Role: "read-only", Runtime: core.RuntimeOpenCode, Status: "ready",
			LatestActivity: "Request canceled", LatestRequestID: "r1", RequestIDs: []string{"r1"},
		}}
		m.data.Requests = map[string]core.Request{"r1": {
			Receipt: core.Receipt{WorkerID: "w1", RequestID: "r1"}, Task: "Review the diff.", Sender: core.Coordinator,
			Status: "canceled", Reply: "Partial review.", CanceledBy: tc.source,
		}}
		m.selected = 0

		if text := strings.Join(screen(m), "\n"); !strings.Contains(text, tc.want) {
			t.Errorf("request view lacks %q:\n%s", tc.want, text)
		}
	}
}
