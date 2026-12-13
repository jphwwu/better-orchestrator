package local

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestSimulatorTestsAgainstOldServiceGiveUpdateHint(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusBadRequest, errors.New(`json: unknown field "simulator_tests"`))
	})
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: handler}}}
	enabled := true

	_, err := client.Start(t.Context(), core.StartInput{Repository: "/repo", Task: "Write", Role: "writing", SimulatorTests: &enabled})
	if err == nil || !strings.Contains(err.Error(), "the shared service runs an older build; update the service: better-orchestrator update") {
		t.Fatalf("old service error = %v", err)
	}
}
