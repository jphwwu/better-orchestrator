package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
)

// Profile historyFile.read (load and decode) and filterRestoredOutput
// separately for the update probe and the restore. Fixture writes have
// neither label and are outside the timed loops.
func BenchmarkLargeSyntheticHistory(b *testing.B) {
	const records = 64
	ordinary := strings.Repeat("Build task: right=12 Batch 25 finished at 19:45.\n", 22_000)
	for _, content := range []struct{ name, output, want string }{
		{"ordinary", ordinary, ordinary},
		{"credential", ordinary + "password: profileFixture", ordinary + "password=[redacted]"},
	} {
		dir := b.TempDir()
		writeSyntheticToolHistory(b, dir, records, content.output)
		b.Run("history_check/"+content.name, func(b *testing.B) {
			b.SetBytes(int64(records * len(content.output)))
			b.ReportAllocs()
			labels := pprof.Labels("history", "history_check", "output", content.name)
			pprof.Do(b.Context(), labels, func(context.Context) {
				for b.Loop() {
					if problems, err := CheckHistory(dir); err != nil || len(problems) != 0 {
						b.Fatalf("history check = %v, %v", problems, err)
					}
				}
			})
		})
		b.Run("restore/"+content.name, func(b *testing.B) {
			b.SetBytes(int64(records * len(content.output)))
			b.ReportAllocs()
			labels := pprof.Labels("history", "restore", "output", content.name)
			pprof.Do(b.Context(), labels, func(ctx context.Context) {
				for b.Loop() {
					s := newService(ctx, dir, "", "")
					if err := s.restore(); err != nil || len(s.historyProblems) != 0 || len(s.requests) != records {
						b.Fatalf("restored %d requests, problems %v, error %v", len(s.requests), s.historyProblems, err)
					}
					for id, run := range s.requests {
						groups := run.request.ToolGroups
						if len(groups) != 1 || groups[0].Output != content.want {
							b.Fatalf("%s: incomplete or incorrectly filtered output", id)
						}
					}
				}
			})
		})
	}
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
