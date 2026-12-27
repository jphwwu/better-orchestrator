package local

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRequiredCasesNeverReachAnOlderStartRoute(t *testing.T) {
	var paths []string
	legacy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		http.NotFound(w, r)
	})
	c := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: legacy}}}
	input := core.StartInput{Role: "writing", Repository: "/fixture", Task: "Test", RequiredCases: []core.RequiredCase{{Version: "v1", Command: "./price", Input: "5999", Expected: "700"}}}
	if _, err := c.PreviewWorkerStart(t.Context(), input.Options()); !errors.Is(err, errOlderService) {
		t.Fatalf("preview: %v", err)
	}
	if _, err := c.Start(t.Context(), input); !errors.Is(err, errOlderService) {
		t.Fatalf("start: %v", err)
	}
	input.RunBudget = &core.RunBudget{RunID: "budget"}
	if _, err := c.Start(t.Context(), input); !errors.Is(err, errOlderService) {
		t.Fatalf("budgeted start: %v", err)
	}
	if !slices.Equal(paths, []string{"/v4/worker-start-preview", "/v4/workers", "/v4/workers"}) {
		t.Fatalf("unsafe route or replay: %v", paths)
	}
}
