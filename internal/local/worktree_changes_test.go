package local

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRequestChangesRouteReportsReviewMatchWithoutDelivery(t *testing.T) {
	dir := t.TempDir()
	record := `{"worker":{"id":"fixture","role":"read-only","closed":true},"worker_owner":"owner","delivered":false,"request":{"worker_id":"fixture","request_id":"request_fixture","status":"completed","review":{"status":"findings","writer_request_id":"request_fixture","reviewer_request_id":"request_review","findings":[{"message":"Retained finding"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "request_fixture.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), dir, "", "")
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/requests/request_fixture/changes", nil)
	response := httptest.NewRecorder()
	serverFor(service, coordinator).Handler.ServeHTTP(response, request)
	var result core.RequestChanges
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.ReviewMatch != "unverified" || result.Review == nil ||
		result.Review.Status != "findings" || result.Review.ReviewerRequestID != "request_review" {
		t.Fatalf("inspection response: %s", response.Body.String())
	}

	bundle, err := service.WaitAnyBundle(t.Context(), "owner", "", 0)
	replies := bundle.Statuses
	if err != nil || len(replies) != 1 || replies[0].ResultRead || replies[0].RequestID != "request_fixture" {
		t.Fatalf("inspection affected reply delivery or read state: %+v, %v", replies, err)
	}
}

func TestExplicitReviewRouteOnlyAcceptsCoordinator(t *testing.T) {
	for _, tt := range []struct {
		actor role
		want  int
	}{
		{user, http.StatusNotFound},
		{coordinator, http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, "/requests/review", strings.NewReader(`{}`))
		response := httptest.NewRecorder()
		serverFor(&core.Service{}, tt.actor).Handler.ServeHTTP(response, request)
		if response.Code != tt.want {
			t.Errorf("%s review route = %d, want %d", tt.actor, response.Code, tt.want)
		}
	}
}

func TestWorktreeChangeSummaryRouteIsForTheTUIOnly(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		actor role
		want  int
	}{
		{user, http.StatusNotFound},
		{coordinator, http.StatusForbidden},
	} {
		request := httptest.NewRequest(http.MethodGet, "/workers/missing/changes?summary=true", nil)
		response := httptest.NewRecorder()
		serverFor(service, tt.actor).Handler.ServeHTTP(response, request)
		if response.Code != tt.want {
			t.Errorf("%s summary route = %d, want %d: %s", tt.actor, response.Code, tt.want, response.Body.String())
		}
	}
}
