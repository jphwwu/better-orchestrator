package local

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestOldTargetedRoutesRejectEvenConfirmBeforeApplyingAck(t *testing.T) {
	handler := finishedRequestService(t)
	status := serveWait(t, handler, http.MethodGet, "/status/request_one?ack=unknown")
	if status.Code != 200 || !strings.Contains(status.Body.String(), "Done.") {
		t.Fatalf("old status: %s", status.Body)
	}
	var bundle BundleResponse
	if err := json.Unmarshal(postDeliveryWait(t, handler, "?confirm=true").Body.Bytes(), &bundle); err != nil || bundle.BundleID == "" {
		t.Fatalf("after status: %+v, %v", bundle, err)
	}
	for _, path := range []string{"/wait/request_one?", "/wait/request_one?reply_only=true&stall_events=true&", "/waits?ids=request_one&", "/requests/request_one/restart?"} {
		method := http.MethodGet
		if strings.Contains(path, "restart") {
			method = http.MethodPost
		}
		response := serveWait(t, handler, method, path+"confirm=true&ack="+bundle.BundleID)
		if response.Code != 400 || !strings.Contains(response.Body.String(), "current build") {
			t.Errorf("old route %s: %d %s", path, response.Code, response.Body)
		}
	}
	replay := postDeliveryWait(t, handler, "?confirm=true")
	if !strings.Contains(replay.Body.String(), bundle.BundleID) || !strings.Contains(replay.Body.String(), `"repeat":true`) {
		t.Fatalf("lost bundle: %s", replay.Body)
	}
}

func TestTargetedWaitEOFAndTextReadsLeaveResultForBundle(t *testing.T) {
	handler := finishedRequestService(t)
	client := clientForDirectory(t.TempDir(), coordinator)
	client.workerOwner.OwnerID = "conversation"
	var lost core.CoordinatorRequest
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if err := json.Unmarshal(response.Body.Bytes(), &lost); err != nil {
			t.Fatal(err)
		}
		return nil, io.EOF
	})
	ctx := t.Context()
	if _, err := client.WaitFirst(ctx, []string{"request_one"}, false, nil, ""); err == nil || lost.AckID == "" {
		t.Fatalf("lost response: ack %q, %v", lost.AckID, err)
	}
	client.http.Transport = handlerTransport{handler}
	again, err := client.WaitFirst(ctx, []string{"request_one"}, false, nil, "")
	if err != nil || again.AckID != lost.AckID {
		t.Fatalf("retry: %q, %v", again.AckID, err)
	}
	for _, read := range []func() (WaitReplyResult, error){
		func() (WaitReplyResult, error) { return client.WaitReply(ctx, "request_one", nil, "") },
		func() (WaitReplyResult, error) { return client.ReadReply(ctx, "request_one") },
	} {
		got, err := read()
		if err != nil || got.Reply != "Done." || got.AckID != "" {
			t.Fatalf("text: %+v, %v", got, err)
		}
	}
	response := postDeliveryWait(t, handler, "?confirm=true")
	if !strings.Contains(response.Body.String(), "Done.") {
		t.Fatalf("lost result: %s", response.Body)
	}
	if _, err := client.WaitReply(ctx, "request_one", nil, lost.AckID); err != nil {
		t.Fatal(err)
	}
	if got, err := client.WaitFirst(ctx, []string{"request_one"}, false, nil, ""); err != nil || got.AckID != "" {
		t.Fatalf("after explicit text ack: %q, %v", got.AckID, err)
	}
}

func TestStructuredTimeoutRereadsFinishedStatusWithoutDelivery(t *testing.T) {
	handler := finishedRequestService(t)
	client := clientForDirectory(t.TempDir(), coordinator)
	client.workerOwner.OwnerID = "conversation"
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "waits") {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return handlerTransport{handler}.RoundTrip(req)
	})
	got, err := WaitForRequests(t.Context(), client, []string{"request_one"}, false, nil, time.Millisecond, "")
	if err != nil || got.Status != "completed" || got.AckID != "" {
		t.Fatalf("timeout read: %+v, %v", got, err)
	}
	if response := postDeliveryWait(t, handler, "?confirm=true"); !strings.Contains(response.Body.String(), "Done.") {
		t.Fatalf("result lost at timeout: %s", response.Body)
	}
}

func TestNewDeliveryClientNeverCallsOlderRoutes(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	c := clientForDirectory(t.TempDir(), coordinator)
	c.workerOwner.OwnerID = "conversation"
	c.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v2/") {
			t.Errorf("unsafe older route %s", r.URL.Path)
		}
		http.NotFound(w, r)
	})}
	ctx := t.Context()
	check := func(_ any, err error) {
		t.Helper()
		if !errors.Is(err, errOlderService) {
			t.Fatalf("want update hint, got %v", err)
		}
	}
	check(c.AckDelivery(ctx, core.DeliveryAck{AckID: "ack"}))
	check(c.Status(ctx, "request_one", false))
	check(c.ReadReply(ctx, "request_one"))
	check(c.WaitReply(ctx, "request_one", nil, "ack"))
	check(c.WaitFirst(ctx, []string{"request_one"}, false, nil, "ack"))
	check(c.Restart(ctx, core.RestartInput{RequestID: "request_one"}))
	check(c.WaitAny(ctx, false, "ack", 0))
	check(c.WaitRun(ctx, core.RunWaitInput{Ack: "ack"}))
}

func TestTUIKeepsNonDeliveringStatusAndRestartOnOlderService(t *testing.T) {
	client := clientForDirectory(t.TempDir(), user)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status/request_one", "/requests/request_one/restart":
			writeJSON(w, http.StatusOK, struct{}{})
		default:
			http.NotFound(w, r)
		}
	})}
	if _, err := client.Status(t.Context(), "request_one", false); err != nil {
		t.Error(err)
	}
	if _, err := client.Restart(t.Context(), core.RestartInput{RequestID: "request_one"}); err != nil {
		t.Error(err)
	}
}

func TestLostStandaloneAckIsSafeToRetryAfterServiceAppliedIt(t *testing.T) {
	handler := finishedRequestService(t)
	client := clientForDirectory(t.TempDir(), coordinator)
	client.workerOwner.OwnerID = "conversation"
	client.http.Transport = handlerTransport{handler}
	ctx := t.Context()
	got, err := client.WaitFirst(ctx, []string{"request_one"}, false, nil, "")
	if err != nil || got.AckID == "" {
		t.Fatalf("first receipt: %q, %v", got.AckID, err)
	}
	ack := core.DeliveryAck{AckID: got.AckID}
	client.workerOwner.OwnerID = "other"
	if _, err := client.AckDelivery(ctx, ack); err == nil {
		t.Fatal("accepted another owner's ack")
	}
	client.workerOwner.OwnerID = "conversation"
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("ack: %d %s", response.Code, response.Body)
		}
		return nil, io.EOF
	})
	if _, err := client.AckDelivery(ctx, ack); err == nil || !strings.Contains(err.Error(), "retry") {
		t.Fatalf("lost confirmation: %v", err)
	}
	client.http.Transport = handlerTransport{handler}
	if after, err := client.WaitFirst(ctx, []string{"request_one"}, false, nil, ""); err != nil || after.AckID != "" || after.Reply != got.Reply {
		t.Fatalf("history: %+v, %v", after, err)
	}
	if repeated, err := client.AckDelivery(ctx, ack); err != nil || repeated != ack {
		t.Fatalf("repeat: %+v, %v", repeated, err)
	}
}

func TestDeliveryMutationWithTruncatedResponseHasRecoveryHint(t *testing.T) {
	for _, test := range []struct {
		name string
		call func(*Client) error
		want string
	}{
		{"ack", func(client *Client) error {
			_, err := client.AckDelivery(t.Context(), core.DeliveryAck{AckID: "ack_fixture"})
			return err
		}, "retry the same ack ID"},
		{"restart", func(client *Client) error {
			_, err := client.Restart(t.Context(), core.RestartInput{RequestID: "request_one"})
			return err
		}, "check restarted_as"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), coordinator)
			calls := 0
			client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{"))}, nil
			})
			if err := test.call(client); err == nil || !strings.Contains(err.Error(), test.want) || calls != 1 {
				t.Fatalf("truncated response: %v, calls %d; want %q without repeating the request", err, calls, test.want)
			}
		})
	}
}
