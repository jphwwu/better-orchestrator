package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestPSKeepsInterruptionAndCurrentStatusInAFullTable(t *testing.T) {
	data := psSnapshot()
	w := &data.Workers[1]
	w.Name, w.EffectiveModel, w.Repository = strings.Repeat("W", 60), strings.Repeat("M", 60), strings.Repeat("R", 60)
	w.LatestRequestID = "latest"
	w.RequestIDs = []string{"earlier", "latest"}
	w.Role, w.Commit = "writing", "auto"
	data.Requests["earlier"] = core.Request{Status: "interrupted"}
	for _, tc := range []struct {
		worker, status, want, note string
	}{
		{"ready", "interrupted", "ready", "interrupted"},
		{"ready", "", "ready", "outcome unknown"},
		{"ready", "completed", "commit unknown", "prior interruption"},
		{"ready", "completed", "check failed", "prior interruption"},
		{"ready", "completed", "check skipped", "prior interruption"},
		{"ready", "completed", "check error", "prior interruption"},
		{"working", "working", "working", "prior interruption"},
		{"awaiting approval", "working", "approval", "prior interruption"},
	} {
		w.Status = tc.worker
		r := core.Request{Status: tc.status}
		if r.Status == "completed" {
			r.WorktreeOutcome = "unknown"
		}
		if check, ok := strings.CutPrefix(tc.want, "check "); ok {
			r.Check = &core.CheckRun{Status: check}
		}
		data.Requests["latest"] = r
		var out bytes.Buffer
		renderWorkerTable(&out, psRows(data), false)
		lines := psLines(&out)
		checkTable(t, lines, len(data.Workers))
		state := cellsOf(lines[2])[5]
		if !strings.Contains(state, tc.want) || !strings.Contains(state, tc.note) || strings.Contains(state, "ready, read") {
			t.Errorf("%s/%s: expected %q and %q in %q", tc.worker, tc.status, tc.want, tc.note, state)
		}
	}
}

func TestPSInterruptionOnLegacySnapshots(t *testing.T) {
	data := psSnapshot()
	w := &data.Workers[1]
	w.LatestRequestID = "latest"
	w.RequestIDs = []string{"latest"}
	data.Requests["latest"] = core.Request{Status: "interrupted"}
	old := data.Workers[0]
	old.Status, old.LatestRequestID = "ready", "r1"
	data.Workers[0] = old
	delete(data.Requests, "r1")
	startPSSession(t, psStateDirectory(t), local.SharedSessionID, data)
	var out bytes.Buffer
	if err := runPS(t.Context(), nil, &out, psClock); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ready · interrupted") || !strings.Contains(out.String(), "ready · outcome unknown") ||
		strings.Contains(out.String(), "ready, read") {
		t.Fatal(out.String())
	}
}
