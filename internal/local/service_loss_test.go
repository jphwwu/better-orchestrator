package local

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// lostServiceClient fails every request with failure and counts them. The
// autostart switch makes EnsureSharedService do nothing, so the test sees only
// how often the call itself was sent.
func lostServiceClient(t *testing.T, failure error) (*Client, *atomic.Int32) {
	t.Helper()
	client, _ := autostartClient(t)
	t.Setenv(autostartEnv, "1")
	client.RestartServiceOnLoss()
	var sent atomic.Int32
	client.http.Transport = autostartProbe(func(request *http.Request) (*http.Response, error) {
		sent.Add(1)
		return nil, failure
	})

	return client, &sent
}

func TestRestartableClientSendsAGetAgainAfterTheServiceVanishedMidCall(t *testing.T) {
	client, sent := lostServiceClient(t, io.EOF)

	_, err := client.List(t.Context(), false)

	if err == nil || sent.Load() != 2 {
		t.Fatalf("list sent %d times, error %v, want one retry", sent.Load(), err)
	}
}

func TestRestartableClientNeverSendsAPostAgainAfterTheServiceVanishedMidCall(t *testing.T) {
	client, sent := lostServiceClient(t, io.EOF)

	_, err := client.Submit(t.Context(), core.SubmitInput{WorkerID: "worker", Task: "work"})

	if sent.Load() != 1 {
		t.Fatalf("submit sent %d times, want 1: the service may have run it", sent.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "check list_workers") || strings.Contains(err.Error(), "better-orchestrator serve") {
		t.Fatalf("submit error = %v, want the advice to check list_workers", err)
	}
}

func TestRestartableClientSendsAPostAgainWhenTheServiceWasNeverReached(t *testing.T) {
	client, sent := lostServiceClient(t, fmt.Errorf("%w: %w", errUnreachable, syscall.ECONNREFUSED))

	_, err := client.Submit(t.Context(), core.SubmitInput{WorkerID: "worker", Task: "work"})

	if err == nil || sent.Load() != 2 {
		t.Fatalf("submit sent %d times, error %v, want one retry", sent.Load(), err)
	}
}

func TestRestartableClientTellsAWaitCutOffByTheServiceToWaitAgain(t *testing.T) {
	client, sent := lostServiceClient(t, io.EOF)

	_, err := client.Wait(t.Context(), "request", false)

	if sent.Load() != 1 || err == nil || err.Error() != "service restarted; call wait_for_reply again" {
		t.Fatalf("wait sent %d times, error %v", sent.Load(), err)
	}
}

func TestAConfirmingWaitAnyCutOffByTheServiceSaysThatWaitingAgainIsSafe(t *testing.T) {
	for _, restartable := range []bool{true, false} {
		client, sent := lostServiceClient(t, io.EOF)
		// The CLI's client does not start the service on a loss.
		client.restartable = restartable
		client.workerOwner = core.WorkerOwner{OwnerID: "conversation"}

		_, err := client.WaitAny(t.Context(), false, "bundle_previous", 0)

		if sent.Load() != 1 || err == nil || !strings.Contains(err.Error(), "waiting again is safe") ||
			!strings.Contains(err.Error(), "repeat") || strings.Contains(err.Error(), "check list_workers") {
			t.Fatalf("restartable %v: wait --any sent %d times, error %v; want the advice to wait again with the same ack", restartable, sent.Load(), err)
		}
	}
}

func TestClientWithoutRestartKeepsTheOriginalMessage(t *testing.T) {
	client, sent := lostServiceClient(t, io.EOF)
	client.restartable = false

	_, err := client.List(t.Context(), false)

	if sent.Load() != 1 || err == nil || strings.Contains(err.Error(), "better-orchestrator serve") {
		t.Fatalf("list sent %d times, error %v", sent.Load(), err)
	}
}

func TestRestartableClientDoesNotRetryAnErrorAnswerOfALiveService(t *testing.T) {
	client, _ := autostartClient(t)
	t.Setenv(autostartEnv, "1")
	client.RestartServiceOnLoss()
	var sent atomic.Int32
	client.http.Transport = autostartProbe(func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return &http.Response{
			StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{"error":"worker not found"}`)),
			Header: http.Header{}, Request: &http.Request{},
		}, nil
	})

	_, err := client.Submit(t.Context(), core.SubmitInput{WorkerID: "worker", Task: "work"})

	if sent.Load() != 1 || err == nil || err.Error() != "worker not found" {
		t.Fatalf("submit sent %d times, error %v", sent.Load(), err)
	}
}
