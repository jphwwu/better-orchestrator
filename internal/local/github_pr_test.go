package local

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestGitHubFeedbackRouteOnlyAcceptsCoordinator(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		actor role
		body  string
		want  int
	}{
		{user, `{}`, http.StatusNotFound},
		{coordinator, `{}`, http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, "/workers/worker_fixture/github-feedback", strings.NewReader(tt.body))
		response := httptest.NewRecorder()
		serverFor(service, tt.actor).Handler.ServeHTTP(response, request)
		if response.Code != tt.want {
			t.Fatalf("response status = %d, want %d", response.Code, tt.want)
		}
	}
}
