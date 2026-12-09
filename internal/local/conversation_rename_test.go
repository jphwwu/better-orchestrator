package local

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestOnlyTheTUIHasTheConversationRenameRoute(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		actor  role
		status int
	}{
		// The unknown conversation is refused after the route accepted the call.
		{actor: user, status: http.StatusBadRequest},
		{actor: coordinator, status: http.StatusNotFound},
	} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/conversations/rename",
			strings.NewReader(`{"owner_id":"someone-else","label":"Mine now"}`))
		response := httptest.NewRecorder()
		serverFor(service, test.actor).Handler.ServeHTTP(response, request)

		if response.Code != test.status {
			t.Errorf("%s socket answered HTTP %d, want %d: %s", test.actor, response.Code, test.status, response.Body)
		}
	}
}
