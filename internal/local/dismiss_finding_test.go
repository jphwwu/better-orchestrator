package local

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestDismissWithoutReasonIsABadRequest(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"request_id":"r","finding_id":"f"}`, `{"request_id":"r","reason":"x"}`} {
		recorder := httptest.NewRecorder()
		dismissFinding(recorder, httptest.NewRequest(http.MethodPost, "/findings/dismiss", strings.NewReader(body)), service, user)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s answered %d: %s", body, recorder.Code, recorder.Body)
		}
	}
}
