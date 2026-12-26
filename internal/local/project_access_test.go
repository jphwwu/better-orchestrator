package local

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestProjectOnlyNeverFallsBackToAnOldStartRoute(t *testing.T) {
	calls := 0
	legacy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/workers" || r.URL.Path == "/worker-start-preview" {
			t.Fatalf("legacy handler could ignore project_only: %s", r.URL.Path)
		}
		http.NotFound(w, r)
	})
	c := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: legacy}}}
	input := core.StartInput{Runtime: core.RuntimeCopilot, Repository: "/fixture", Task: "fixture", ProjectOnly: true}
	if _, err := c.Start(t.Context(), input); !errors.Is(err, errOlderService) {
		t.Errorf("start = %v", err)
	}
	if _, err := c.PreviewWorkerStart(t.Context(), input.Options()); !errors.Is(err, errOlderService) {
		t.Errorf("preview = %v", err)
	}
	if calls != 2 {
		t.Errorf("expected two calls, got %d", calls)
	}
}
