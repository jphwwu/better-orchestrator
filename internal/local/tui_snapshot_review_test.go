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

func TestTUISnapshotKeepsSendNowOutputsDistinctAndStopsResendingThem(t *testing.T) {
	const first, second = "request_first", "request_second"
	request := func(id, output string) core.Request {
		return core.Request{Receipt: core.Receipt{RequestID: id}, Status: "completed",
			ToolGroups: []core.ToolGroup{{Kind: "message sent now", ItemID: "sent-now-1", Output: output}},
		}
	}
	client := reviewSnapshotClient(t, request(first, "First message"), request(second, "Second message"))
	handler := client.http.Transport.(handlerTransport).handler
	var subscriptions int
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subscriptions = len(r.URL.Query()["output"])
		handler.ServeHTTP(w, r)
	})}
	firstKey := core.TUIToolKey{RequestID: first, ItemID: "sent-now-1"}
	secondKey := core.TUIToolKey{RequestID: second, ItemID: "sent-now-1"}
	keys := []core.TUIToolKey{firstKey, secondKey, firstKey}
	view, _, err := client.RefreshSnapshot(t.Context(), SnapshotView{}, "worker", keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("contents", func(t *testing.T) {
		for id, want := range map[string]string{first: "First message", second: "Second message"} {
			if got := view.Data.Requests[id].ToolGroups[0].Output; got != want {
				t.Errorf("output for %s = %q, want %q", id, got, want)
			}
		}
	})
	t.Run("unique subscriptions", func(t *testing.T) {
		if subscriptions != 2 {
			t.Fatalf("sent %d subscriptions for two distinct steps", subscriptions)
		}
	})
	t.Run("unchanged", func(t *testing.T) {
		if _, changed, err := client.RefreshSnapshot(t.Context(), view, "worker", keys); err != nil || changed {
			t.Fatalf("unchanged outputs reported changed = %v, err = %v", changed, err)
		}
	})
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
