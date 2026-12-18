package core

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// catalogFixture is a service whose catalogs come from fakes that count their
// fetches, so no program starts.
type catalogFixture struct {
	service *Service
	fetches map[Runtime]*atomic.Int32
	clock   *time.Time
}

func newCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	start := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	fixture := &catalogFixture{
		service: capabilityService(t, nil),
		fetches: map[Runtime]*atomic.Int32{RuntimeCodex: new(atomic.Int32), RuntimeOpenCode: new(atomic.Int32)},
		clock:   &start,
	}
	fixture.service.now = func() time.Time { return *fixture.clock }
	fixture.service.models.claudeDefault = func() (string, error) { return "opus", nil }
	fixture.service.models.override = map[Runtime]modelSource{
		RuntimeCodex: {Name: "codex fake", Fetch: func(context.Context) ([]CatalogModel, error) {
			fixture.fetches[RuntimeCodex].Add(1)
			return []CatalogModel{{Model: "gpt-fixture", Default: true, DefaultEffort: "medium", Efforts: []string{"low", "medium"}}}, nil
		}},
		RuntimeOpenCode: {Name: "opencode fake", Fetch: func(context.Context) ([]CatalogModel, error) {
			fixture.fetches[RuntimeOpenCode].Add(1)
			return []CatalogModel{{Model: "provider/model"}}, nil
		}},
	}
	return fixture
}

func (f *catalogFixture) list(t *testing.T, runtime Runtime) RuntimeModels {
	t.Helper()
	report, err := f.service.ListModels(t.Context(), ModelCatalogInput{Runtime: runtime})
	if err != nil || len(report.Runtimes) != 1 {
		t.Fatalf("ListModels(%s) = %+v, %v", runtime, report, err)
	}
	return report.Runtimes[0]
}

func TestListModelsReturnsCodexAndOpenCodeModelsWithTheirSource(t *testing.T) {
	t.Parallel()
	fixture := newCatalogFixture(t)

	report, err := fixture.service.ListModels(t.Context(), ModelCatalogInput{})
	if err != nil || len(report.Runtimes) != 4 {
		t.Fatalf("report = %+v, %v", report, err)
	}

	codex, openCode, copilot := report.Runtimes[0], report.Runtimes[1], report.Runtimes[3]
	if codex.Runtime != RuntimeCodex || codex.Source != "codex fake" || !codex.Catalog || len(codex.Models) != 1 ||
		codex.Models[0].Model != "gpt-fixture" || codex.Models[0].Efforts[1] != "medium" || codex.Cached {
		t.Errorf("codex = %+v", codex)
	}
	if openCode.Runtime != RuntimeOpenCode || openCode.Source != "opencode fake" || openCode.Models[0].Model != "provider/model" {
		t.Errorf("opencode = %+v", openCode)
	}
	if copilot.Runtime != RuntimeCopilot || !copilot.Catalog || !strings.Contains(copilot.Source, "copilot --acp") {
		t.Errorf("copilot = %+v", copilot)
	}
}

func TestListModelsSaysClaudeCodeHasNoCatalogAndGivesTheDefaultFromSettings(t *testing.T) {
	t.Parallel()
	fixture := newCatalogFixture(t)

	got := fixture.list(t, RuntimeClaudeCode)

	if got.Catalog || len(got.Models) != 0 || got.DefaultModel != "opus" || !strings.Contains(got.Source, "no model catalog") ||
		!strings.Contains(got.Note, "no catalog: accepts the aliases and model IDs Claude Code accepts; default from settings; efforts not supported by this backend") {
		t.Errorf("claude code = %+v", got)
	}

	fixture.service.models.claudeDefault = func() (string, error) { return "", nil }
	if got := fixture.list(t, RuntimeClaudeCode); got.DefaultModel != "" || !strings.Contains(got.Note, "picks its own default") {
		t.Errorf("without a configured model: %+v", got)
	}
	fixture.service.models.claudeDefault = func() (string, error) { return "", errors.New("settings.json is not valid JSON") }
	if got := fixture.list(t, RuntimeClaudeCode); !strings.Contains(got.Reason, "not valid JSON") {
		t.Errorf("with unreadable settings: %+v", got)
	}
}

// A second list within the cache time starts no process; after it, the list
// is fetched again.
func TestListModelsAnswersFromTheCacheWithinTheCacheTime(t *testing.T) {
	t.Parallel()
	fixture := newCatalogFixture(t)
	first := fixture.list(t, RuntimeCodex)

	*fixture.clock = fixture.clock.Add(modelCatalogTime - time.Second)
	second := fixture.list(t, RuntimeCodex)

	if got := fixture.fetches[RuntimeCodex].Load(); got != 1 || !second.Cached || first.Cached || !second.AsOf.Equal(*first.AsOf) {
		t.Fatalf("fetches %d, first %+v, second %+v", got, first, second)
	}

	*fixture.clock = fixture.clock.Add(2 * time.Second)
	if third := fixture.list(t, RuntimeCodex); fixture.fetches[RuntimeCodex].Load() != 2 || third.Cached {
		t.Errorf("after the cache time: fetches %d, %+v", fixture.fetches[RuntimeCodex].Load(), third)
	}
}

// Callers at the same time share one fetch.
func TestListModelsFetchesOnceForParallelCallers(t *testing.T) {
	t.Parallel()
	fixture := newCatalogFixture(t)
	release := make(chan struct{})
	source := fixture.service.models.override[RuntimeCodex]
	slow := source.Fetch
	source.Fetch = func(ctx context.Context) ([]CatalogModel, error) {
		<-release
		return slow(ctx)
	}
	fixture.service.models.override[RuntimeCodex] = source

	done := make(chan RuntimeModels, 2)
	for range 2 {
		go func() {
			report, _ := fixture.service.ListModels(t.Context(), ModelCatalogInput{Runtime: RuntimeCodex})
			done <- report.Runtimes[0]
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	for range 2 {
		if got := <-done; len(got.Models) != 1 {
			t.Errorf("caller got %+v", got)
		}
	}
	if got := fixture.fetches[RuntimeCodex].Load(); got != 1 {
		t.Errorf("parallel callers fetched %d times", got)
	}
}

// A runtime that does not answer in time is listed with the timeout as the
// reason; the next call asks again.
func TestListModelsShowsATimeoutAsTheReason(t *testing.T) {
	t.Parallel()
	fixture := newCatalogFixture(t)
	fixture.service.models.timeout = 30 * time.Millisecond
	var asked atomic.Int32
	fixture.service.models.override[RuntimeCodex] = modelSource{Name: "codex fake", Fetch: func(ctx context.Context) ([]CatalogModel, error) {
		asked.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}}

	got := fixture.list(t, RuntimeCodex)

	if len(got.Models) != 0 || !strings.Contains(got.Reason, "did not answer within 30ms") || got.Source != "codex fake" {
		t.Errorf("codex = %+v", got)
	}
	fixture.list(t, RuntimeCodex)
	if asked.Load() != 2 {
		t.Errorf("a failed fetch was cached: asked %d times", asked.Load())
	}
}

func TestListModelsShowsAFailureAsTheReasonWithoutCachingIt(t *testing.T) {
	t.Parallel()
	fixture := newCatalogFixture(t)
	fixture.service.models.override[RuntimeOpenCode] = modelSource{Name: "opencode fake", Fetch: func(context.Context) ([]CatalogModel, error) {
		fixture.fetches[RuntimeOpenCode].Add(1)
		return nil, errors.New("could not list the OpenCode models")
	}}

	got := fixture.list(t, RuntimeOpenCode)

	if got.Reason != "could not list the OpenCode models" || got.Cached || len(got.Models) != 0 {
		t.Errorf("opencode = %+v", got)
	}
}

// A runtime that is not signed in is listed with the reason and nothing is
// started for it; a check that could not run does not hide the list.
func TestListModelsListsARuntimeThatIsNotSignedInWithTheReason(t *testing.T) {
	t.Parallel()
	fixture := newCatalogFixture(t)
	fixture.service.SetSignInCheck(func(_ context.Context, runtime, _ string) error {
		switch runtime {
		case "codex":
			return errors.New("Codex is not signed in; sign in with: codex login")
		case "opencode":
			return &unchecked{}
		}
		return nil
	})

	codex := fixture.list(t, RuntimeCodex)
	openCode := fixture.list(t, RuntimeOpenCode)

	if len(codex.Models) != 0 || !strings.Contains(codex.Reason, "codex login") || !strings.Contains(codex.Source, "not signed in") ||
		fixture.fetches[RuntimeCodex].Load() != 0 {
		t.Errorf("codex = %+v, fetches %d", codex, fixture.fetches[RuntimeCodex].Load())
	}
	if len(openCode.Models) != 1 {
		t.Errorf("opencode = %+v", openCode)
	}
}

func TestListModelsRefusesAnUnknownRuntime(t *testing.T) {
	t.Parallel()
	if _, err := newCatalogFixture(t).service.ListModels(t.Context(), ModelCatalogInput{Runtime: "gemini"}); err == nil {
		t.Error("an unknown runtime was accepted")
	}
}
