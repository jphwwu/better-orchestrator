package core

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
)

func TestRestorationFiltersLargeToolOutputWithoutChangingPreviousRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bulk := strings.Repeat("Build task: fixture-control right=12\n", 24_000)
	writeSyntheticToolHistory(t, dir, 1, bulk+"PaſſWoRd: restoreFixtureSecret")
	path := filepath.Join(dir, "request_synthetic_001.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pending := Worker{ID: "worker_pending", Role: readOnly, Runtime: RuntimeOpenCode,
		LatestRequestID: "request_pending", RequestIDs: []string{"request_pending"}, StartupPending: true}
	writeArchiveFixture(t, filepath.Join(dir, workerFilename(pending.ID)), recordWorker(pending))
	r := Request{Receipt: Receipt{WorkerID: pending.ID, RequestID: pending.LatestRequestID, Runtime: pending.Runtime},
		Sequence: 1, Sender: Coordinator, Status: queued}
	writeArchiveFixture(t, filepath.Join(dir, r.RequestID+".json"), recordRequest(r))

	if problems, err := CheckHistory(dir); err != nil || len(problems) != 0 {
		t.Fatalf("check = %v, %v", problems, err)
	}
	for range 2 {
		s := newService(t.Context(), dir, "", "")
		if err := s.restore(); err != nil || len(s.historyProblems) != 0 {
			t.Fatalf("restore = %v, %v", s.historyProblems, err)
		}
		status, err := s.Status("request_synthetic_001")
		if err != nil || len(status.ToolGroups) != 1 || status.delivered {
			t.Fatalf("restored request lost its tool output or became delivered: %v", err)
		}
		got := status.ToolGroups[0].Output
		redacttest.Check(t, "restored output", got, "fixture-control", "restoreFixtureSecret")
		if got != bulk+"PaſſWoRd=[redacted]" {
			t.Fatal("restoration changed unrelated output")
		}
		start, err := s.Status(r.RequestID)
		if err != nil || start.Status != interrupted {
			t.Fatalf("interrupted startup = %q, %v", start.Status, err)
		}
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("restoration rewrote the previous request file: %v", err)
	}
}
