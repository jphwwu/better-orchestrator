package local

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A service that predates the timeout never learns of it: its wait blocks until
// the client hangs up. The client must still return the status, and a request
// that finished meanwhile must not be reported as timed out.
func TestWaitWithTimeoutAgainstAServiceThatIgnoresIt(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	for _, test := range []struct {
		name, status string
		timedOut     bool
	}{
		{"running", "working", true},
		{"finished meanwhile", "completed", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), coordinator)
			client.workerOwner.OwnerID = "conversation"
			client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/wait/request_1":
					<-req.Context().Done()
					return nil, req.Context().Err()
				case "/status/request_1":
					response := httptest.NewRecorder()
					writeJSON(response, http.StatusOK, core.RequestStatus{
						Request:             core.Request{Receipt: core.Receipt{RequestID: "request_1"}, Status: test.status},
						RequestWorkerStatus: core.RequestWorkerStatus{Role: "writing"},
					})
					return response.Result(), nil
				}
				t.Errorf("unexpected request to %s", req.URL.Path)
				return nil, http.ErrNotSupported
			})

			started := time.Now()
			result, err := WaitWithTimeout(t.Context(), client, "request_1", false, 50*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != test.status || result.WaitTimedOut != test.timedOut || time.Since(started) > 5*time.Second {
				t.Fatalf("result = %+v after %s", result, time.Since(started))
			}
		})
	}
}

type blockingWaiter struct{ waits int }

func (w *blockingWaiter) Wait(ctx context.Context, _ string, _ bool) (core.CoordinatorRequest, error) {
	w.waits++
	<-ctx.Done()
	return core.CoordinatorRequest{}, ctx.Err()
}

func (w *blockingWaiter) Status(context.Context, string, bool) (core.CoordinatorRequest, error) {
	return core.CoordinatorRequest{Status: "working"}, nil
}

func TestWaitWithTimeoutPassesCallerCancellationThrough(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := WaitWithTimeout(ctx, &blockingWaiter{}, "request_1", false, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want cancellation", err)
	}
}
