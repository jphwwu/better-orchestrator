package local

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

func TestCloseDiscardsLateAndIncompleteConfirmationsWithoutAnotherPost(t *testing.T) {
	for name, body := range map[string]string{
		"late":          `{"worker_id":"w","message":"Closed","worktree_removed":true,"branch_removed":true}`,
		"older reply":   `{"worker_id":"w"}`,
		"partial":       `{"worker_id":"w","worktree_removed":true,"message":42}`,
		"contradiction": `{"worker_id":"w","message":"Closed","branch_removed":true}`,
		"lost":          "",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := clientForDirectory(t.TempDir(), user)
			calls := 0
			client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/v2/workers/w/close" {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL)
				}
				if name == "late" {
					cancel()
				}
				fmt.Fprint(w, body)
			})}
			result, err := client.CloseWorkerResult(ctx, "w")
			if err == nil || result.WorkerID != "" || result.WorktreeRemoved || result.BranchRemoved || calls != 1 {
				t.Fatalf("close = %+v, %v after %d calls", result, err, calls)
			}
		})
	}
}
