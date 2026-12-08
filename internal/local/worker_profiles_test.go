package local

import (
	"io"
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

// A service build that does not know a start option must reject it. The
// handlers decode with DisallowUnknownFields, so an older service answers
// diff_base with an unknown field error instead of starting a worker without
// its snapshot; the client sends the option under that name.
func TestServiceRejectsStartFieldsItDoesNotKnow(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := serverFor(service, coordinator).Handler

	for _, path := range []string{"/workers", "/worker-start-preview"} {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"repository":"/repo","task":"Review","a_future_option":"x"}`))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "unknown field") {
			t.Errorf("POST %s with an unknown field = %d, %s", path, response.Code, response.Body)
		}
	}
}

func TestClientSendsDiffBaseUnderItsOwnName(t *testing.T) {
	var bodies []string
	client := &Client{actor: coordinator, http: &http.Client{Transport: recordingTransport(func(request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		bodies = append(bodies, string(body))
	})}}

	_, _ = client.Start(t.Context(), core.StartInput{Repository: "/repo", Task: "Review", DiffBase: "origin/main"})
	_, _ = client.PreviewWorkerStart(t.Context(), core.WorkerStartOptions{Repository: "/repo", DiffBase: "origin/main"})
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	for _, body := range bodies {
		if !strings.Contains(body, `"diff_base":"origin/main"`) || strings.Contains(body, `"base":`) {
			t.Errorf("request body = %s, want diff_base and no base", body)
		}
	}
}

type recordingTransport func(*http.Request)

func (record recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	record(request)
	return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader(`{"error":"recorded"}`)), Header: http.Header{}, Request: request}, nil
}

type profileTestTransport struct{ http.Handler }

func (transport profileTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	transport.ServeHTTP(recorder, request)
	return recorder.Result(), nil
}
