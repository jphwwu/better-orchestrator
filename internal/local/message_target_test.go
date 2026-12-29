package local

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestTUIMessagePreconditionReachesOnlyTheUserRoute(t *testing.T) {
	service := snapshotHistory(t, 1, 1, 16)
	worker := service.Snapshot().Workers[0]
	stale := worker.MessageTarget("already-ended")
	input := core.SubmitInput{WorkerID: worker.ID, Task: "Stale instruction", MessageTarget: &stale}
	client := &Client{actor: user, http: &http.Client{Transport: handlerTransport{serverFor(service, user).Handler}}}
	for _, mode := range []core.DeliveryMode{"", core.DeliveryNow, core.DeliveryInterrupt} {
		input.Delivery = mode
		if _, err := client.Submit(t.Context(), input); err == nil || !strings.Contains(err.Error(), "message target changed") {
			t.Fatalf("delivery %q lost the user precondition: %v", mode, err)
		}
	}
	client.http.Transport = handlerTransport{serverFor(service, coordinator).Handler}
	_, err := client.Submit(t.Context(), input)
	if !errors.Is(err, errOlderService) {
		t.Fatalf("the coordinator route did not reject the user-only field: %v", err)
	}
	if len(service.Snapshot().Requests) != 1 {
		t.Fatal("a refused message created a request")
	}
}
