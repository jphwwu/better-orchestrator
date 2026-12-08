package local

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestSharedWorkerProfileClient(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}

	handler := serverFor(service, coordinator).Handler
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: handler}}}
	runtime, role, effort := core.RuntimeCodex, "writing", "high"
	profile, err := client.SaveWorkerProfile(t.Context(), core.WorkerProfileInput{
		Name: "implementer", Runtime: &runtime, Role: &role, Effort: &effort,
		Reviewer: core.ReviewerOptions{Runtime: core.RuntimeCodex, Effort: "high", CorrectionRounds: 100},
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := client.WorkerProfile(t.Context(), profile.Name)
	if err != nil || !reflect.DeepEqual(got, profile) {
		t.Fatalf("inspect = %+v, %v, want %+v", got, err, profile)
	}
	options := core.WorkerStartOptions{Profile: profile.Name, Role: "read-only", AskApprovals: true, NoReview: true}
	preview, err := client.PreviewWorkerStart(t.Context(), options)
	if err != nil || preview.Profile != profile.Name || preview.Role != "read-only" || preview.Runtime != runtime ||
		preview.Effort != effort || preview.AskApprovals || !reflect.DeepEqual(preview.Reviewer, core.ReviewerOptions{}) {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if len(service.List().Workers) != 0 {
		t.Fatal("preview created a worker")
	}
	preview, err = client.PreviewWorkerStart(t.Context(), core.WorkerStartOptions{Profile: profile.Name})
	if err != nil || len(preview.Reviewer.Reviewers) != 1 || preview.Reviewer.Reviewers[0].Effort != "high" || preview.Reviewer.CorrectionRounds != 100 {
		t.Fatalf("preview with profile review = %+v, %v", preview, err)
	}

	bad := httptest.NewRequest(http.MethodPost, "/worker-profiles", strings.NewReader(`{"name":"bad","approval_grants":[]}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, bad)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "unknown field") {
		t.Fatalf("invalid profile HTTP response = %d, %s", response.Code, response.Body)
	}

	if _, err := client.RemoveWorkerProfile(t.Context(), profile.Name); err != nil {
		t.Fatal(err)
	}
	profiles, err := client.ListWorkerProfiles(t.Context())
	if err != nil || len(profiles.Profiles) != 0 {
		t.Fatalf("list after removal = %+v, %v", profiles, err)
	}
}

type profileTestTransport struct{ http.Handler }

func (transport profileTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	transport.ServeHTTP(recorder, request)
	return recorder.Result(), nil
}
