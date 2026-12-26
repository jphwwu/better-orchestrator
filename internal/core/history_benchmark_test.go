package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkLargeSyntheticHistory(b *testing.B) {
	dir := b.TempDir()
	output := strings.Repeat("Build task: right=12 Batch 25 finished at 19:45.\n", 22_000)
	const records = 64
	writeSyntheticToolHistory(b, dir, records, output)
	b.Run("history_check", func(b *testing.B) {
		b.SetBytes(int64(records * len(output)))
		b.ReportAllocs()
		for b.Loop() {
			if problems, err := CheckHistory(dir); err != nil || len(problems) != 0 {
				b.Fatalf("history check = %v, %v", problems, err)
			}
		}
	})
	b.Run("restore", func(b *testing.B) {
		b.SetBytes(int64(records * len(output)))
		b.ReportAllocs()
		for b.Loop() {
			s := newService(b.Context(), dir, "", "")
			if err := s.restore(); err != nil || len(s.historyProblems) != 0 || len(s.requests) != records {
				b.Fatalf("restored %d requests, problems %v, error %v", len(s.requests), s.historyProblems, err)
			}
		}
	})
}

func writeSyntheticToolHistory(tb testing.TB, dir string, records int, output string) {
	tb.Helper()
	w := Worker{ID: "worker_synthetic_history", Repository: dir, Role: readOnly, Runtime: RuntimeOpenCode,
		WorkerOwner: WorkerOwner{OwnerID: "synthetic-owner"}}
	for i := 1; i <= records; i++ {
		id := fmt.Sprintf("request_synthetic_%03d", i)
		w.RequestIDs = append(w.RequestIDs, id)
		w.LatestRequestID = id
		r := Request{Receipt: Receipt{RequestID: id, WorkerID: w.ID, Runtime: w.Runtime}, Sequence: i, Sender: Coordinator,
			Status: completed, ToolGroups: []ToolGroup{{Kind: "exec", Status: completed, Output: output}}}
		data, err := json.Marshal(recordRequest(r))
		if err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0600); err != nil {
			tb.Fatal(err)
		}
	}
	data, err := json.Marshal(recordWorker(w))
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, workerFilename(w.ID)), data, 0600); err != nil {
		tb.Fatal(err)
	}
}
