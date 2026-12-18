package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type unfinishedCleanup struct{ shutdownSession }

func (unfinishedCleanup) EndWorkerProcesses() error { return errors.New("process scan incomplete") }

type cleanupBackend struct{ modelBackend }

func (*cleanupBackend) Run(worker.Session, worker.Request) (worker.Session, string, error) {
	return unfinishedCleanup{}, "Worker finished.", nil
}

func TestRequestFailsWhenProcessCleanupIsIncomplete(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	service.backends.Register(worker.OpenCode, &cleanupBackend{})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing, Task: "Inspect the checkout."})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil || result.Status != failed || !strings.Contains(result.Error, "process scan incomplete") {
		t.Fatalf("request status %s, error %s (%v)", result.Status, result.Error, err)
	}
}
