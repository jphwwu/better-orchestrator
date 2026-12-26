package local

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// Both reads carry the sources the service reports.
func TestStatusAndDiagnosisCarryTheCredentialSources(t *testing.T) {
	service := diagnoseService(t)
	want, err := service.Status("request_fixture")
	if err != nil {
		t.Fatal(err)
	}
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{serverFor(service, coordinator).Handler}

	status, err := client.Status(t.Context(), "request_fixture", false)
	if err != nil {
		t.Fatal(err)
	}
	diagnosis, err := client.Diagnose(t.Context(), "request_fixture")
	if err != nil {
		t.Fatal(err)
	}
	if want.CredentialSources == nil || !reflect.DeepEqual(status.CredentialSources, want.CredentialSources) ||
		!reflect.DeepEqual(diagnosis.CredentialSources, want.CredentialSources) {
		t.Fatalf("status = %+v, diagnosis = %+v, want %+v", status.CredentialSources, diagnosis.CredentialSources, want.CredentialSources)
	}
}

// An older service names no sources. The client says they are unknown, never
// that there are none.
func TestAnOlderServiceLeavesTheCredentialSourcesUnknown(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"request_id": "request_old", "status": "completed", "step_summary": map[string]any{},
		})
	})}
	want := core.UnreportedCredentialSources()

	status, err := client.Status(t.Context(), "request_old", false)
	if err != nil {
		t.Fatal(err)
	}
	diagnosis, err := client.Diagnose(t.Context(), "request_old")
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "completed" || diagnosis.Status != "completed" ||
		!reflect.DeepEqual(status.CredentialSources, want) || !reflect.DeepEqual(diagnosis.CredentialSources, want) {
		t.Fatalf("status = %+v, diagnosis = %+v, want %+v", status.CredentialSources, diagnosis.CredentialSources, want)
	}
}
