package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestRequestsRecordedBeforeTheRuntimeFieldReportTheirWorkersRuntime(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	service := newStartupTestService(t, stateDir, startupTestBackend{})
	service.backends.Register(worker.OpenCode, reopeningBackend{})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Old request"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	// An older record lacks the request runtime and revision fields.
	file := filepath.Join(stateDir, receipt.RequestID+".json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var record requestRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.Request.Runtime = ""
	record.Request.Revision = RequestRevision{}
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}

	restarted := restartService(t, stateDir)

	outcome, err := restarted.Wait(t.Context(), receipt.RequestID)
	if err != nil || outcome.Runtime != RuntimeOpenCode {
		t.Fatalf("wait = %+v, %v; want the runtime of the worker", outcome, err)
	}
	if outcome.Revision != (RequestRevision{}) {
		t.Fatalf("restored request unexpectedly has a revision: %+v", outcome.Revision)
	}
	for id, request := range restarted.Snapshot().Requests {
		if request.Runtime == "" {
			t.Fatalf("snapshot request %s has no runtime", id)
		}
	}
}
