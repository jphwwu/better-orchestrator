package local

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestTUISnapshotKeepsTheFailureCauseInTheWorkerList(t *testing.T) {
	const cause = "The provider refused the request."
	const details = cause + "\nSecond line with diagnostic evidence."
	client := reviewSnapshotClient(t, core.Request{
		Receipt: core.Receipt{RequestID: "request_failed"}, Status: "failed", Error: details,
	})
	list, _, err := client.RefreshSnapshot(t.Context(), SnapshotView{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := list.Data.Requests["request_failed"].Error; got != cause {
		t.Fatalf("failure cause in worker list = %q, want %q", got, cause)
	}
	conversation, _, err := client.RefreshSnapshot(t.Context(), list, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := conversation.Data.Requests["request_failed"].Error; got != details {
		t.Fatalf("error in the selected conversation = %q, want %q", got, details)
	}
}

func reviewSnapshotClient(t *testing.T, requests ...core.Request) *Client {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	state := t.TempDir()
	worker := core.Worker{ID: "worker", Role: "read-only", Repository: state}
	for index, request := range requests {
		request.WorkerID, request.Sequence, request.Sender = worker.ID, index+1, core.Coordinator
		record, err := json.Marshal(struct {
			Worker  core.Worker  `json:"worker"`
			Request core.Request `json:"request"`
		}{Worker: worker, Request: request})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, request.RequestID+".json"), record, 0600); err != nil {
			t.Fatal(err)
		}
	}

	service := openSnapshotHistory(t, state, "")
	return &Client{http: &http.Client{Transport: handlerTransport{serverFor(service, user).Handler}}, actor: user}
}
