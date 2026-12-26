package local

import (
	"net/http"
	"strings"
	"testing"
)

func TestWorktreeAcceptanceRejectsOlderServiceWithoutHoldEvidence(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"request_id":"r","acceptance":{"ready":true,"next_action":"Confirm test coverage."}}`))
	})}
	got, err := client.InspectRequestChanges(t.Context(), "r", false)
	if err != nil || got.Acceptance.Ready || !strings.Contains(got.Acceptance.NextAction, "Update the service") {
		t.Fatalf("legacy response: %+v %v", got, err)
	}
}
