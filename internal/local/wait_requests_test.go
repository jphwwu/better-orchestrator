package local

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// olderService answers like a service that predates stalls: no /waits route,
// a wait that blocks until request_2 finishes, and a status with the
// silence display.
func olderService(t *testing.T, silence int) autostartProbe {
	return func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		switch {
		case req.URL.Path == "/waits":
			http.NotFound(response, req)
		case req.URL.Path == "/wait/request_2" && silence == 0:
			writeJSON(response, http.StatusOK, core.RequestStatus{Request: core.Request{Receipt: core.Receipt{RequestID: "request_2"}, Status: "completed"}})
		case strings.HasPrefix(req.URL.Path, "/wait/"):
			<-req.Context().Done()
			return nil, req.Context().Err()
		case strings.HasPrefix(req.URL.Path, "/status/"):
			status := core.RequestStatus{Request: core.Request{Receipt: core.Receipt{RequestID: strings.TrimPrefix(req.URL.Path, "/status/")}, Status: "working"}}
			if silence > 0 {
				status.ModelSilence = &core.ModelSilence{Message: "No answer", Seconds: silence}
			}
			writeJSON(response, http.StatusOK, status)
		default:
			t.Errorf("unexpected request to %s", req.URL.Path)
			return nil, http.ErrNotSupported
		}
		return response.Result(), nil
	}
}

func TestWaitForSeveralRequestsOnAnOlderServiceWaitsOnEach(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = olderService(t, 0)

	result, err := WaitForRequests(t.Context(), client, []string{"request_1", "request_2"}, false, nil, 0, "")
	if err != nil || result.RequestID != "request_2" || result.Status != "completed" {
		t.Fatalf("wait = %+v, %v; want the request that finished", result, err)
	}
}

func TestWaitStallOnAnOlderServiceWatchesTheSilenceAndSaysSoOnce(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	var mu sync.Mutex
	var notices []string
	OlderServiceNotice = func(message string) {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, message)
	}
	t.Cleanup(func() { OlderServiceNotice = func(string) {} })
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = olderService(t, 300)

	stall := 50 * time.Millisecond
	result, err := WaitForRequests(t.Context(), client, []string{"request_1"}, false, &stall, 0, "")
	if err != nil || result.Stalled == nil || result.Stalled.Seconds != 300 || result.Status != "working" {
		t.Fatalf("wait --stall = %+v, %v", result.Stalled, err)
	}
	// The same silence reaches this process once; the next wait blocks.
	again, err := WaitForRequests(t.Context(), client, []string{"request_1"}, false, &stall, 300*time.Millisecond, "")
	if err != nil || !again.WaitTimedOut {
		t.Fatalf("second wait during the same silence = timed out %v, stall %+v, %v", again.WaitTimedOut, again.Stalled, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notices) < 1 || !strings.Contains(notices[0], "older build") {
		t.Fatalf("notices = %q", notices)
	}
}

func TestRestartOnAnOlderServiceAsksForAnUpdate(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		http.NotFound(response, req)
		return response.Result(), nil
	})

	_, err := client.Restart(t.Context(), core.RestartInput{RequestID: "request_1", Model: "provider/model"})
	if err == nil || err.Error() != updateSharedServiceHint {
		t.Fatalf("restart on an older service = %v", err)
	}
}

func TestStartWithAStallLimitOnAnOlderServiceAsksForAnUpdate(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		writeError(response, http.StatusBadRequest, errorString(`json: unknown field "stall_after_seconds"`))
		return response.Result(), nil
	})

	seconds := 60
	_, err := client.Start(t.Context(), core.StartInput{Repository: "/tmp", Task: "x", StallAfterSeconds: &seconds})
	if err == nil || err.Error() != updateSharedServiceHint {
		t.Fatalf("start on an older service = %v", err)
	}
}

// The list travels on every start, so an older service that does not know
// the field refuses it; the client says to update the service.
func TestStartWithNewListOptionsOnAnOlderServiceAsksForAnUpdate(t *testing.T) {
	for _, test := range []struct {
		key   string
		input core.StartInput
	}{
		{"github_read", core.StartInput{GitHubRead: []string{"acme/app"}}},
		{"read_paths", core.StartInput{ReadPaths: []string{"/fixture/spec"}}},
		{"mcp_servers", core.StartInput{MCPServers: []string{}}},
	} {
		t.Run(test.key, func(t *testing.T) {
			t.Setenv(autostartEnv, "1")
			client := clientForDirectory(t.TempDir(), coordinator)
			client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
				response := httptest.NewRecorder()
				writeError(response, http.StatusBadRequest, errorString(`json: unknown field "`+test.key+`"`))
				return response.Result(), nil
			})

			input := test.input
			input.Repository, input.Task = "/tmp", "x"
			_, err := client.Start(t.Context(), input)
			if err == nil || err.Error() != updateSharedServiceHint {
				t.Fatalf("start with %s on an older service = %v", test.key, err)
			}
			_, err = client.PreviewWorkerStart(t.Context(), input.Options())
			if err == nil || err.Error() != updateSharedServiceHint {
				t.Fatalf("preview with %s on an older service = %v", test.key, err)
			}
		})
	}
}

func TestSubmitWithADeliveryOnAnOlderServiceAsksForAnUpdate(t *testing.T) {
	for _, actor := range []role{coordinator, user} {
		t.Run(string(actor), func(t *testing.T) {
			t.Setenv(autostartEnv, "1")
			client := clientForDirectory(t.TempDir(), actor)
			client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
				response := httptest.NewRecorder()
				writeError(response, http.StatusBadRequest, errorString(`json: unknown field "delivery"`))
				return response.Result(), nil
			})

			_, err := client.Submit(t.Context(), core.SubmitInput{WorkerID: "worker_1", Task: "x", Delivery: core.DeliveryInterrupt})
			if err == nil || err.Error() != updateSharedServiceHint {
				t.Fatalf("submit with a delivery on an older service = %v", err)
			}
		})
	}
}

// A service that knows delivery but not the mode now refuses the value, not
// the field.
func TestSubmitWithDeliveryNowOnAnOlderServiceAsksForAnUpdate(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		writeError(response, http.StatusBadRequest, errorString(`unknown delivery "now": use queue or interrupt`))
		return response.Result(), nil
	})

	_, err := client.Submit(t.Context(), core.SubmitInput{WorkerID: "worker_1", Task: "x", Delivery: core.DeliveryNow})
	if err == nil || err.Error() != updateSharedServiceHint {
		t.Fatalf("submit with delivery now on an older service = %v", err)
	}
}

// A delivery this build does not know either is the caller's mistake, not
// an older service.
func TestSubmitWithAnUnknownDeliveryIsNoUpdateHint(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		writeError(response, http.StatusBadRequest, errorString(`unknown delivery "later": use queue, interrupt or now`))
		return response.Result(), nil
	})

	_, err := client.Submit(t.Context(), core.SubmitInput{WorkerID: "worker_1", Task: "x", Delivery: "later"})
	if err == nil || err.Error() == updateSharedServiceHint || !strings.Contains(err.Error(), "later") {
		t.Fatalf("submit with an unknown delivery = %v", err)
	}
}

func TestWaitOnAnOlderServiceKeepsAnAnswerItDidNotReturnForTheNextWait(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	// Each wait route answers once, as an older service that marks the
	// answer returned. request_kept_a answers only after request_kept_b was
	// asked, so both answers reach the client in the same wait.
	var mu sync.Mutex
	answered := map[string]bool{}
	bAsked := make(chan struct{})
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		if req.URL.Path == "/waits" {
			http.NotFound(response, req)
			return response.Result(), nil
		}
		id := strings.TrimPrefix(req.URL.Path, "/wait/")
		mu.Lock()
		again := answered[id]
		answered[id] = true
		mu.Unlock()
		switch {
		case again:
			<-req.Context().Done()
			return nil, req.Context().Err()
		case id == "request_kept_b":
			close(bAsked)
		default:
			<-bAsked
		}
		writeJSON(response, http.StatusOK, core.RequestStatus{Request: core.Request{Receipt: core.Receipt{RequestID: id}, Status: "completed"}})
		return response.Result(), nil
	})

	ids := []string{"request_kept_a", "request_kept_b"}
	returned := map[string]bool{}
	for range ids {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		result, err := WaitForRequests(ctx, client, ids, false, nil, 0, "")
		cancel()
		if err != nil {
			t.Fatalf("wait after %v = %v; an answer the older service gave was lost", returned, err)
		}
		returned[result.RequestID] = true
	}
	if len(returned) != 2 {
		t.Fatalf("waits returned %v, want each request once", returned)
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }
