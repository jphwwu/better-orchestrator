package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWorkerTableShowsAStalledRequestAsStalledAndASilentOneWithItsSilence(t *testing.T) {
	data := psSnapshot()
	data.Workers[0].Stalled = &core.Stall{Since: psNow.Add(-2 * time.Minute), Seconds: 720, LimitSeconds: 600}
	data.Workers[1].Status = "working"
	data.Workers[1].ModelSilence = &core.ModelSilence{Message: "No answer from the model provider for 2 min", Seconds: 125}
	data.Requests["r3"] = core.Request{Receipt: core.Receipt{WorkerID: data.Workers[1].ID, RequestID: "r3"}, Status: "working", StartedAt: psNow.Add(-5 * time.Minute)}
	data.Workers[1].RequestIDs = []string{"r3"}
	data.Workers[1].LatestRequestID = "r3"

	var out bytes.Buffer
	renderWorkerTable(&out, psRows(data), false)

	lines := strings.Split(out.String(), "\n")
	if !strings.Contains(lines[1], "● stalled · silent 12 min") {
		t.Errorf("stalled worker line = %q, want ● stalled · silent 12 min", lines[1])
	}
	if !strings.Contains(lines[2], "● working · silent 2 min") {
		t.Errorf("silent worker line = %q, want ● working · silent 2 min", lines[2])
	}
	if strings.Contains(lines[3], "silent") {
		t.Errorf("worker waiting for an approval shows a silence: %q", lines[3])
	}
}

func TestWorkerTableShowsAWaitForAHeavyCommandSlot(t *testing.T) {
	data := psSnapshot()
	data.Workers[1].Status = "working"
	data.Workers[1].HeavySlot = &core.HeavySlotStatus{Waiting: true, Running: 2, Limit: 2, Position: 1}
	data.Requests["r3"] = core.Request{Receipt: core.Receipt{WorkerID: data.Workers[1].ID, RequestID: "r3"}, Status: "working", StartedAt: psNow.Add(-5 * time.Minute)}
	data.Workers[1].RequestIDs = []string{"r3"}
	data.Workers[1].LatestRequestID = "r3"

	var out bytes.Buffer
	renderWorkerTable(&out, psRows(data), false)

	lines := strings.Split(out.String(), "\n")
	if !strings.Contains(lines[2], "● working · slot wait (2 running)") {
		t.Errorf("waiting worker line = %q", lines[2])
	}
}
