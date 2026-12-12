package integration

import (
	"os"
	"testing"
)

func TestServiceRestartKeepsModelAndLatestRequestAfterInterrupt(t *testing.T) {
	const initial, changed = "gpt-6.2-astra", "gpt-6.2-sol"
	h, _ := modelFamilyFixture(t, initial, changed)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--model", initial, "--task", sendNowUnconfirmedTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
	})
	last := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", reportModelTask, "--model", changed)
	urgent := cliJSON[interruptReceipt](h, "submit", "--worker", first.WorkerID, "--task", independent, "--interrupt")
	if urgent.InterruptedRequestID != first.RequestID {
		t.Fatalf("interrupt = %+v, want to stop %s", urgent, first.RequestID)
	}
	// Reading the interrupt's result now could rewrite its record after the model change.
	expectWorkerTurnSettings(h, last, changed+"/low")
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()

	if list := listedWorkers(h); len(list) != 1 || list[0].LatestRequestID != last.RequestID || list[0].Model != changed {
		t.Fatalf("list after restart = %+v, want %s on %s", list, last.RequestID, changed)
	}
	next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", reportModelTask)
	expectWorkerTurnSettings(h, next, changed+"/low")
}
