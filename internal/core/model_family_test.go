package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type modelFamilyBackend struct{ recordingBackend }

func (*modelFamilyBackend) ModelChange() worker.ModelChange {
	return (&codex.Backend{}).ModelChange()
}

func (*modelFamilyBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	model := cmp.Or(req.Requested.Model, req.Descriptor.Model)
	if req.Verify != nil {
		if err := req.Verify(worker.ModelSettings{Model: model, Effort: req.Requested.Effort}); err != nil {
			return nil, "", err
		}
	}
	return nil, model, nil
}

func useCodexCatalog(service *Service, fetch func(context.Context) ([]CatalogModel, error)) {
	service.models.override = map[Runtime]modelSource{RuntimeCodex: {Name: "codex fixture", Fetch: fetch}}
}

func TestCodexModelFamilyResolvesAtPreviewAndStart(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.Codex, &recordingBackend{})
	repo := initStartupTestRepository(t)
	useCodexCatalog(service, func(context.Context) ([]CatalogModel, error) {
		return []CatalogModel{
			{Model: "gpt-6.2-astra", Efforts: []string{"high"}},
			{Model: "gpt-6.3-astra", Efforts: []string{"high"}},
			{Model: "gpt-6.10-sol"}, {Model: "gpt-6.9-sol"}, {Model: "gpt-reserve"}, {Model: "gpt-7.x-sol"},
		}, nil
	})

	for _, tc := range []struct{ given, exact string }{
		{"astra", "gpt-6.3-astra"}, {"gpt-6.2-astra", "gpt-6.2-astra"},
		{"sol", "gpt-6.10-sol"}, {"gpt-reserve", "gpt-reserve"}, {"", ""},
	} {
		t.Run(tc.given, func(t *testing.T) {
			input := StartInput{Repository: repo, Task: "Run on the selected model", Model: tc.given}
			preview, err := service.PreviewWorkerStart(input.Options())
			if err != nil || preview.Model != tc.exact {
				t.Errorf("preview model = %q, %v; want %q", preview.Model, err, tc.exact)
			}
			receipt, err := service.Start(input)
			if err != nil {
				t.Fatal(err)
			}
			assertReportedModel(t, receipt, tc.exact)
			status, err := service.WaitStatus(t.Context(), receipt.RequestID)
			if err != nil || status.Status != completed || status.ModelSettings.Model != tc.exact {
				t.Fatalf("finished request model = %q, %q, %v; want %q", status.ModelSettings.Model, status.Status, err, tc.exact)
			}
			assertReportedModel(t, status, tc.exact)
			if !slices.ContainsFunc(service.Snapshot().Workers, func(w Worker) bool {
				return w.ID == receipt.WorkerID && w.Model == tc.exact
			}) {
				t.Errorf("worker %s did not show model %q", receipt.WorkerID, tc.exact)
			}
		})
	}
}

func assertReportedModel(t *testing.T, value any, expected string) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ Model string }
	if err := json.Unmarshal(encoded, &result); err != nil || result.Model != expected {
		t.Errorf("%T JSON model = %q, %v; want %q", value, result.Model, err, expected)
	}
}

func TestQueuedFollowUpReceiptNamesOnlyTheModelItSelects(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	run := addRunSubmitWorker(f, "worker_1", bundleOwner, runLabel)
	run.worker.Model = "gpt-6.2-sol"
	f.work(run.worker.ID, "request_running")
	useCodexCatalog(f.Service, func(context.Context) ([]CatalogModel, error) {
		return []CatalogModel{{Model: "gpt-6.2-astra"}}, nil
	})
	profile, err := f.SaveWorkerProfile(WorkerProfileInput{Name: "selected-model", Model: profilePointer("astra")})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		task, profile, want string
		model               *string
	}{
		{task: "Select a model", model: profilePointer("astra"), want: "gpt-6.2-astra"},
		{task: "Inherit the model that will be current"},
		{task: "Select a model through a profile", profile: profile.Name, want: "gpt-6.2-astra"},
	} {
		input := SubmitInput{WorkerID: run.worker.ID, Task: test.task, SubmissionID: test.task, Profile: test.profile, Model: test.model}
		receipt, err := f.Submit(input, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		assertReportedModel(t, receipt, test.want)
		replayed, err := f.Submit(input, Coordinator)
		if err != nil || replayed.RequestID != receipt.RequestID {
			t.Fatalf("replayed submit = %+v, %v; want %s", replayed, err, receipt.RequestID)
		}
		assertReportedModel(t, replayed, test.want)
	}
}

func TestCodexModelFamilyRefusalsPrecedeAdmission(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.Codex, &recordingBackend{})
	repo := initStartupTestRepository(t)
	catalog := []CatalogModel{{Model: "gpt-6.2-astra", Efforts: []string{"high"}}, {Model: "gpt-6.3-astra", Efforts: []string{"low"}}, {Model: "gpt-6.2-sol"}, {Model: "gpt-reserve"}}
	var catalogErr error
	useCodexCatalog(service, func(context.Context) ([]CatalogModel, error) { return catalog, catalogErr })

	for _, tc := range []struct {
		model      string
		effort     *string
		catalogErr error
		want       string
	}{
		{model: "reserve", want: `unknown Codex model family "reserve"; available families: astra, sol`},
		{model: "astra", effort: profilePointer("high"), want: `unsupported reasoning effort "high" for model "gpt-6.3-astra"`},
		{model: "astra", catalogErr: errors.New("model list disconnected"), want: "model list disconnected; available families: unavailable"},
	} {
		catalogErr = tc.catalogErr
		if _, err := service.Start(StartInput{Repository: repo, Role: writing, Task: "Must be refused", Model: tc.model, Effort: tc.effort}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Start(%q) error = %v; want %q", tc.model, err, tc.want)
		}
	}
	if snapshot := service.Snapshot(); len(snapshot.Workers) != 0 || len(snapshot.Requests) != 0 {
		t.Fatal("a refused model family left a worker or request")
	}
	worktrees, err := gitOutput(t.Context(), repo, "worktree", "list", "--porcelain")
	if err != nil || strings.Count(worktrees, "worktree ") != 1 {
		t.Fatalf("worktrees = %q, %v; want only the original checkout", worktrees, err)
	}
}

func TestCodexModelFamilySubmitPinsTheResolvedVersionAcrossServiceRestart(t *testing.T) {
	t.Parallel()
	dir, repo := t.TempDir(), initStartupTestRepository(t)
	ctx, stop := context.WithCancel(t.Context())
	first, err := NewService(ctx, dir, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); first.WaitForShutdown() })
	first.backends.Register(worker.Codex, &modelFamilyBackend{})
	useCodexCatalog(first, func(context.Context) ([]CatalogModel, error) {
		return []CatalogModel{{Model: "gpt-6.3-astra", Efforts: []string{"high"}}, {Model: "gpt-6.2-astra", Efforts: []string{"low"}}}, nil
	})
	start, err := first.Start(StartInput{Repository: repo, Task: "Use exact version", Model: "gpt-6.2-astra"})
	if err != nil {
		t.Fatal(err)
	}
	assertModelReply(t, first, start, "gpt-6.2-astra")
	family := "astra"
	bad := SubmitInput{WorkerID: start.WorkerID, Task: "Refuse unsupported effort", Model: &family, Effort: profilePointer("low")}
	if _, err := first.Submit(bad, Coordinator); err == nil || !strings.Contains(err.Error(), `unsupported reasoning effort "low" for model "gpt-6.3-astra"`) {
		t.Errorf("submit with an unsupported effort: %v", err)
	}
	change := SubmitInput{WorkerID: start.WorkerID, Task: "Switch model", Model: &family, SubmissionID: "change-model"}
	receipt, err := first.Submit(change, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	assertReportedModel(t, receipt, "gpt-6.3-astra")
	assertModelReply(t, first, receipt, "gpt-6.3-astra")
	stop()
	first.WaitForShutdown()

	restored := restartService(t, dir)
	restored.backends.Register(worker.Codex, &modelFamilyBackend{})
	useCodexCatalog(restored, func(context.Context) ([]CatalogModel, error) {
		return []CatalogModel{{Model: "gpt-6.4-astra"}}, nil
	})
	replayed, err := restored.Submit(change, Coordinator)
	if err != nil || replayed.RequestID != receipt.RequestID {
		t.Fatalf("replayed submit = %+v, %v; want %s", replayed, err, receipt.RequestID)
	}
	assertReportedModel(t, replayed, "gpt-6.3-astra")
	next, err := restored.Submit(SubmitInput{WorkerID: start.WorkerID, Task: "Keep current model"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	assertModelReply(t, restored, next, "gpt-6.3-astra")
}

func assertModelReply(t *testing.T, service *Service, receipt Receipt, expected string) {
	t.Helper()
	status, err := service.WaitStatus(t.Context(), receipt.RequestID)
	if err != nil || status.Status != completed || status.Reply != expected {
		t.Fatalf("request = %q, %q, %v; want completed with %q", status.Status, status.Reply, err, expected)
	}
}

func TestCodexModelFamilyProfileResolvesAtEachStart(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.Codex, &modelFamilyBackend{})
	repo := initStartupTestRepository(t)
	catalog := []CatalogModel{{Model: "gpt-6.2-astra"}}
	useCodexCatalog(service, func(context.Context) ([]CatalogModel, error) { return catalog, nil })
	profile, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "current", Model: profilePointer("astra")})
	if err != nil || profile.Model != "astra" {
		t.Fatalf("save profile = %+v, %v", profile, err)
	}
	for _, version := range []string{"gpt-6.2-astra", "gpt-6.3-astra"} {
		catalog = append(catalog, CatalogModel{Model: version})
		receipt, err := service.Start(StartInput{Repository: repo, Task: "Use current version", Profile: profile.Name})
		if err != nil {
			t.Fatal(err)
		}
		assertReportedModel(t, receipt, version)
		assertModelReply(t, service, receipt, version)
	}
	got, err := service.WorkerProfile(profile.Name)
	if err != nil || got.Model != "astra" {
		t.Fatalf("profile after starts = %+v, %v", got, err)
	}
}

func TestCodexModelFamilyReviewerAndVerifierResolveAtPreviewAndAdmission(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.Codex, &modelFamilyBackend{})
	useCodexCatalog(service, func(context.Context) ([]CatalogModel, error) {
		return []CatalogModel{
			{Model: "gpt-6.3-astra", Efforts: []string{"high"}}, {Model: "gpt-6.4-sol", Efforts: []string{"low"}},
		}, nil
	})
	input := StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Use a review panel", SubmissionID: "review-settings",
		Reviewer: ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeCodex, Model: "astra", Effort: "high"}},
			VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{Runtime: RuntimeCodex, Model: "sol", Effort: "low"}}}
	assertReviewModels := func(review ReviewerOptions) {
		t.Helper()
		if review.panel()[0].Model != "gpt-6.3-astra" || review.Verifier == nil || review.Verifier.Model != "gpt-6.4-sol" {
			t.Errorf("review settings = %+v, verifier %+v", review, review.Verifier)
		}
	}

	preview, err := service.PreviewWorkerStart(input.Options())
	if err != nil {
		t.Fatal(err)
	}
	assertReviewModels(preview.Reviewer)
	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	assertReviewModels(*first.Reviewer)
	replayed, err := service.Start(input)
	if err != nil || replayed.RequestID != first.RequestID {
		t.Fatalf("replayed start = %+v, %v; want %s", replayed, err, first.RequestID)
	}
	assertReviewModels(*replayed.Reviewer)
	if _, err := service.Wait(t.Context(), first.RequestID); err != nil {
		t.Fatal(err)
	}
	followUp := SubmitInput{WorkerID: first.WorkerID, Task: "Use one reviewer and a verifier",
		Reviewer: ReviewerOptions{Runtime: RuntimeCodex, Model: "astra", Effort: "high",
			VerifyFindings: profilePointer(true), Verifier: input.Reviewer.Verifier}}
	next, err := service.Submit(followUp, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	assertReviewModels(*next.Reviewer)
	if input.Reviewer.Reviewers[0].Model != "astra" || input.Reviewer.Verifier.Model != "sol" {
		t.Fatalf("review input was modified: %+v", input.Reviewer)
	}
}

func TestCodexModelFamilyRunningRestartChecksBeforeCancel(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	backend := reviewRuntime()
	service.backends.Register(worker.Codex, backend)
	useCodexCatalog(service, func(context.Context) ([]CatalogModel, error) {
		return []CatalogModel{{Model: "gpt-6.3-astra", Efforts: []string{"high"}}}, nil
	})
	start, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Start a long request", Model: "gpt-6.2-astra"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-backend.started:
	case <-time.After(15 * time.Second):
		t.Fatal("the worker did not start")
	}
	restart, err := service.RestartRequest(t.Context(), RestartInput{RequestID: start.RequestID, Model: "unknown"})
	if err == nil || !strings.Contains(err.Error(), `unknown Codex model family "unknown"`) {
		t.Fatalf("restart with an unknown family = %+v, %v", restart, err)
	}
	status, err := service.Status(start.RequestID)
	if err != nil || status.Status != working {
		t.Fatalf("status after refused restart = %q, %v; want working", status.Status, err)
	}
	restart, err = service.RestartRequest(t.Context(), RestartInput{RequestID: start.RequestID, Model: "astra", Effort: profilePointer("high")})
	if err != nil || restart.RequestID == "" {
		t.Fatalf("restart with a known family = %+v, %v", restart, err)
	}
	select {
	case req := <-backend.started:
		if req.Descriptor.Model != "gpt-6.3-astra" {
			t.Errorf("restarted model = %q; want gpt-6.3-astra", req.Descriptor.Model)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the replacement did not start a turn")
	}
	backend.reply <- "Done."
}

func TestExactCodexModelNamesSkipTheCatalog(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	useCodexCatalog(service, func(context.Context) ([]CatalogModel, error) {
		return nil, errors.New("an exact name must not read the catalog")
	})
	resolve := service.codexModelResolver(t.Context())

	for _, model := range []string{"", "gpt-6.2-astra", "gpt-reserve", "my-model", "llama3", "vendor/coder"} {
		settings, err := resolve(RuntimeCodex, worker.ModelSettings{Model: model, Effort: "high"})
		if err != nil || settings.Model != model {
			t.Errorf("resolve(%q) = %+v, %v; want the name unchanged", model, settings, err)
		}
	}
}
