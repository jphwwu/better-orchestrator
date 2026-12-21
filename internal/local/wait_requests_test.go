package local

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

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

type errorString string

func (e errorString) Error() string { return string(e) }
