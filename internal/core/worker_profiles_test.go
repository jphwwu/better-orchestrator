package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerProfilePersistsAndRunningWorkerKeepsItsSettings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	service := newProfileTestService(t, ctx, dir)
	t.Cleanup(func() {
		stop()
		service.WaitForShutdown()
	})
	entered := make(chan struct{})
	service.backends.Register(worker.Codex, &shutdownBackend{entered: entered,
		outcome: func(request worker.Request) (worker.Session, string, error) {
			return nil, "", worker.MarkInterrupted(request, errors.New("fixture stopped"))
		}})

	saved, err := service.SaveWorkerProfile(WorkerProfileInput{
		Name: "implementer", Runtime: profilePointer(RuntimeCodex), Role: profilePointer(writing), Kind: profilePointer("implementer"),
		Model: profilePointer("gpt-6.2-sol"), Effort: profilePointer("high"),
	})
	if err != nil {
		t.Fatal(err)
	}

	input := StartInput{Profile: saved.Name, Repository: initStartupTestRepository(t), Task: "Review these changes.",
		Role: readOnly, Kind: "reviewer", Effort: profilePointer("medium"),
		AskApprovals: true, SubmissionID: "profile-start"}
	preview, err := service.PreviewWorkerStart(input.Options())
	if err != nil {
		t.Fatal(err)
	}
	if preview.Profile != saved.Name || preview.Role != readOnly || preview.Kind != "reviewer" ||
		preview.Runtime != RuntimeCodex || preview.Model != saved.Model || preview.Effort != "medium" || preview.AskApprovals {
		t.Fatalf("preview = %+v", preview)
	}
	if len(service.List().Workers) != 0 {
		t.Fatal("preview started a worker")
	}

	receipt, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("fixture never reached the backend")
	}

	revised, err := service.EditWorkerProfile(WorkerProfileInput{Name: saved.Name, Model: profilePointer("gpt-6.2-astra"), Effort: profilePointer("low")})
	if err != nil || revised.Role != writing || revised.Model != "gpt-6.2-astra" || revised.Effort != "low" {
		t.Fatalf("edited profile = %+v, %v", revised, err)
	}

	// Another session sees the saved edit as soon as it resolves a start.
	other := newProfileTestService(t, t.Context(), t.TempDir())
	other.SetWorkerProfilesDirectory(dir)
	future, err := other.PreviewWorkerStart(WorkerStartOptions{Profile: saved.Name})
	if err != nil || future.Role != writing || future.Model != revised.Model || future.Effort != "low" || future.AskApprovals {
		t.Fatalf("future start = %+v, %v", future, err)
	}
	assertWorkerProfileStatus(t, service, receipt, preview)

	stop()
	service.WaitForShutdown()
	restarted := newProfileTestService(t, t.Context(), dir)
	if profile, err := restarted.WorkerProfile(saved.Name); err != nil || !reflect.DeepEqual(profile, revised) {
		t.Fatalf("restored profile = %+v, %v", profile, err)
	}
	if _, err := restarted.RemoveWorkerProfile(saved.Name); err != nil {
		t.Fatal(err)
	}

	assertWorkerProfileStatus(t, restarted, receipt, preview)
	if replay, err := restarted.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("replayed start = %+v, %v, want %+v", replay, err, receipt)
	}
	input.SubmissionID = "new-profile-start"
	if _, err := restarted.Start(input); err == nil || !strings.Contains(err.Error(), "unknown worker profile") {
		t.Fatalf("start after profile removal: %v", err)
	}
}

func assertWorkerProfileStatus(t *testing.T, service *Service, receipt Receipt, preview WorkerStartPreview) {
	t.Helper()
	status, err := service.Status(receipt.RequestID)
	if err != nil || status.Profile != preview.Profile || status.ModelSettings != preview.ModelSettings ||
		status.Role != preview.Role || status.Kind != preview.Kind || status.Runtime != preview.Runtime ||
		status.AskApprovals != preview.AskApprovals || status.Worktree != nil {
		t.Fatalf("worker details = %+v, %v, expected preview %+v", status, err, preview)
	}
}

func TestWorkerProfileStartsWritingWorker(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	service := newProfileTestService(t, ctx, t.TempDir())
	t.Cleanup(func() {
		stop()
		service.WaitForShutdown()
	})
	service.backends.Register(worker.Codex, &modelBackend{})

	profile, err := service.SaveWorkerProfile(WorkerProfileInput{
		Name: "implementer", Role: profilePointer(writing), Kind: profilePointer("implementer"),
		Model: profilePointer("gpt-6.2-sol"), Effort: profilePointer("high"),
	})
	if err != nil {
		t.Fatal(err)
	}

	receipt, err := service.Start(StartInput{Profile: profile.Name, Repository: initStartupTestRepository(t), Task: "Implement the change."})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := service.Wait(t.Context(), receipt.RequestID); err != nil || result.Status != completed {
		t.Fatalf("profile start result = %+v, %v", result, err)
	}

	status, err := service.Status(receipt.RequestID)
	if err != nil || status.Profile != profile.Name || status.Role != writing || status.Worktree == nil ||
		status.Kind != profile.Kind || status.Model != profile.Model || status.Effort != profile.Effort || status.AskApprovals {
		t.Fatalf("writing worker status = %+v, %v", status, err)
	}
}

func TestWorkerProfileValidation(t *testing.T) {
	t.Parallel()
	service := newProfileTestService(t, t.Context(), t.TempDir())
	for _, test := range []struct {
		input WorkerProfileInput
		want  string
	}{
		{WorkerProfileInput{Name: "../project"}, "invalid worker profile name"},
		{WorkerProfileInput{Name: "runtime", Runtime: profilePointer(Runtime("missing"))}, "unsupported worker runtime"},
		{WorkerProfileInput{Name: "role", Role: profilePointer("administrator")}, "unsupported worker role"},
		{WorkerProfileInput{Name: "claude", Runtime: profilePointer(RuntimeClaudeCode), Model: profilePointer("sonnet")}, "configured model"},
		{WorkerProfileInput{Name: "opencode", Runtime: profilePointer(RuntimeOpenCode), Model: profilePointer("no-provider")}, "provider/model"},
		{WorkerProfileInput{Name: "effort", Effort: profilePointer("fast")}, "unsupported reasoning effort"},
	} {
		t.Run(test.input.Name, func(t *testing.T) {
			if _, err := service.SaveWorkerProfile(test.input); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("save profile error = %v, want %q", err, test.want)
			}
		})
	}

	input := WorkerProfileInput{Name: "codex", Model: profilePointer("gpt-6.2-sol")}
	if _, err := service.SaveWorkerProfile(input); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SaveWorkerProfile(input); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate profile error = %v", err)
	}
	if _, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: input.Name, Runtime: RuntimeClaudeCode}); err == nil ||
		!strings.Contains(err.Error(), "configured model") {
		t.Fatalf("incompatible runtime override error = %v", err)
	}
	if _, err := service.EditWorkerProfile(WorkerProfileInput{Name: input.Name, Runtime: profilePointer(RuntimeClaudeCode)}); err == nil {
		t.Fatal("incompatible profile edit succeeded")
	}

	revised, err := service.EditWorkerProfile(WorkerProfileInput{Name: input.Name, Runtime: profilePointer(RuntimeClaudeCode), Model: profilePointer("")})
	if err != nil || revised.Runtime != RuntimeClaudeCode || revised.Model != "" {
		t.Fatalf("edit clearing old model = %+v, %v", revised, err)
	}

	override, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: input.Name, Runtime: RuntimeOpenCode, Model: "provider/model"})
	if err != nil || override.Runtime != RuntimeOpenCode || override.Model != "provider/model" {
		t.Fatalf("explicit runtime and model = %+v, %v", override, err)
	}
}

func TestInvalidWorkerProfilesLeaveUnprofiledStartsAvailable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	service := newProfileTestService(t, t.Context(), dir)
	for _, test := range []struct {
		data string
		want string
	}{
		{`[{"name":"same"},{"name":"same"}]`, "duplicate worker profile"},
		{`[{"name":"unsafe","ask_approvals":true}]`, "unknown field"},
		{`[] []`, "single JSON array"},
		{`[{"name":"unsupported","runtime":"invalid"}]`, "unsupported worker runtime"},
	} {
		if err := os.WriteFile(filepath.Join(dir, workerProfilesFile), []byte(test.data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ListWorkerProfiles(); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("list with %s = %v, want %q", test.data, err, test.want)
		}
	}

	preview, err := service.PreviewWorkerStart(WorkerStartOptions{})
	if err != nil || preview.Runtime != RuntimeCodex || preview.Role != readOnly ||
		preview.AskApprovals || preview.Model != "" || preview.Effort != "" {
		t.Fatalf("unprofiled preview = %+v, %v", preview, err)
	}
}

func TestWorkerProfileRejectsRepositoryFileLinkedIntoState(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	service := newProfileTestService(t, t.Context(), dir)
	projectFile := filepath.Join(t.TempDir(), workerProfilesFile)
	if err := os.WriteFile(projectFile, []byte(`[{"name":"reviewer","role":"writing"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(projectFile, filepath.Join(dir, workerProfilesFile)); err != nil {
		t.Fatal(err)
	}

	if _, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "reviewer"}); err == nil {
		t.Fatal("preview accepted a profile symlink")
	}
}

func TestWorkerProfileReviewSurvivesEditsAlongsideLegacyProfiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	service := newProfileTestService(t, t.Context(), dir)
	legacy, err := os.ReadFile("testdata/legacy-worker-profiles.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, workerProfilesFile)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	preview, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "legacy-writer"})
	if err != nil || preview.Runtime != RuntimeCodex || preview.Role != writing || preview.Kind != "implementer" ||
		preview.Model != "gpt-6.2-sol" || preview.Effort != "high" || preview.Reviewer.requested() {
		t.Fatalf("legacy preview = %+v, %v", preview, err)
	}

	input := WorkerProfileInput{Name: "reviewed", Role: profilePointer(writing), Reviewer: ReviewerOptions{CorrectionRounds: 100}}
	if _, err := service.SaveWorkerProfile(input); err == nil || !strings.Contains(err.Error(), "correction rounds require at least one reviewer") {
		t.Fatalf("saving a limit without a reviewer: %v", err)
	}
	input.Reviewer.Runtime, input.Reviewer.Effort = RuntimeCodex, "high"
	input.Reviewer.VerifyFindings = profilePointer(true)
	input.Reviewer.Verifier = &VerifierSpec{Runtime: RuntimeCodex, Model: "judge"}
	saved, err := service.SaveWorkerProfile(input)
	if err != nil || !slices.Equal(saved.Reviewer.Reviewers, input.Reviewer.panel()) || saved.Reviewer.Runtime != "" {
		t.Fatalf("saved review = %+v, %v", saved.Reviewer, err)
	}
	if _, err := service.EditWorkerProfile(WorkerProfileInput{Name: "legacy-writer", Effort: profilePointer("medium")}); err != nil {
		t.Fatal(err)
	}
	edited, err := service.EditWorkerProfile(WorkerProfileInput{Name: saved.Name, Kind: profilePointer("implementer")})
	if err != nil || !reflect.DeepEqual(edited.Reviewer, saved.Reviewer) {
		t.Fatalf("review after editing another setting = %+v, %v", edited.Reviewer, err)
	}

	// Older readers used a strict decoder with this set of fields. They refuse
	// the file before a profile edit can replace it.
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	legacyReader := json.NewDecoder(file)
	legacyReader.DisallowUnknownFields()
	var legacyProfiles []struct {
		Name, Runtime, Role, Kind, Model, Effort string
	}
	if err := legacyReader.Decode(&legacyProfiles); err == nil || !strings.Contains(err.Error(), `unknown field "reviewer"`) {
		t.Fatalf("legacy reader of a new file: %v", err)
	}

	cleared, err := service.EditWorkerProfile(WorkerProfileInput{Name: saved.Name, NoReview: true})
	if err != nil || cleared.Reviewer.requested() || cleared.Kind != "implementer" {
		t.Fatalf("cleared profile = %+v, %v", cleared, err)
	}
	reloaded, err := service.WorkerProfile(saved.Name)
	if err != nil || reloaded.Reviewer.requested() {
		t.Fatalf("reloaded profile = %+v, %v", reloaded, err)
	}
}

func TestStartResolvesWorkerProfileReview(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	service := newProfileTestService(t, ctx, t.TempDir())
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	service.backends.Register(worker.Codex, reviewRuntime())

	profile, err := service.SaveWorkerProfile(WorkerProfileInput{
		Name: "reviewed", Role: profilePointer(writing),
		Reviewer: ReviewerOptions{Runtime: RuntimeCodex, Effort: "high", CorrectionRounds: 100, VerifyFindings: profilePointer(true),
			Verifier: &VerifierSpec{Runtime: RuntimeCodex, Model: "gpt-6.2-judge"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	repo := initStartupTestRepository(t)
	for _, tt := range []struct {
		name     string
		override ReviewerOptions
		noReview bool
		want     ReviewerOptions
	}{
		{name: "saved", want: profile.Reviewer},
		{name: "limit", override: ReviewerOptions{CorrectionRounds: 3}, want: ReviewerOptions{Reviewers: profile.Reviewer.Reviewers, CorrectionRounds: 3,
			VerifyFindings: profile.Reviewer.VerifyFindings, Verifier: profile.Reviewer.Verifier}},
		{name: "disabled", noReview: true},
		{name: "panel and verification", override: ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeClaudeCode, Focus: "tests"}}, VerifyFindings: profilePointer(false)},
			want: ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeClaudeCode, Focus: "tests"}}, CorrectionRounds: 100}},
		{name: "reviewer effort", override: ReviewerOptions{Effort: "low"},
			want: ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeCodex, Effort: "low"}}, CorrectionRounds: 100,
				VerifyFindings: profile.Reviewer.VerifyFindings, Verifier: profile.Reviewer.Verifier}},
		{name: "verifier", override: ReviewerOptions{Verifier: &VerifierSpec{Runtime: RuntimeCodex, Model: "gpt-6.2-other"}},
			want: ReviewerOptions{Reviewers: profile.Reviewer.Reviewers, CorrectionRounds: 100, VerifyFindings: profile.Reviewer.VerifyFindings,
				Verifier: &VerifierSpec{Runtime: RuntimeCodex, Model: "gpt-6.2-other"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := StartInput{Profile: profile.Name, Repository: repo, Task: "Write", Reviewer: tt.override, NoReview: tt.noReview, SubmissionID: tt.name}
			preview, err := service.PreviewWorkerStart(input.Options())
			if err != nil || !reflect.DeepEqual(preview.Reviewer, tt.want) {
				t.Fatalf("preview = %+v, %v, want %+v", preview.Reviewer, err, tt.want)
			}
			receipt, err := service.Start(input)
			if err != nil {
				t.Fatal(err)
			}
			if tt.want.requested() {
				if receipt.Reviewer == nil || !reflect.DeepEqual(*receipt.Reviewer, tt.want) || receipt.Correction == nil || receipt.Correction.Limit != tt.want.CorrectionRounds {
					t.Fatalf("receipt = %+v, want review %+v", receipt, tt.want)
				}
			} else if receipt.Reviewer != nil || receipt.Correction != nil {
				t.Fatalf("receipt has an unexpected review: %+v", receipt)
			}
			status, err := service.Status(receipt.RequestID)
			if err != nil || !reflect.DeepEqual(status.Reviewer, tt.want) ||
				(tt.want.CorrectionRounds > 0 && (status.Correction == nil || status.Correction.Limit != tt.want.CorrectionRounds)) {
				t.Fatalf("status = %+v, %v, want review %+v", status, err, tt.want)
			}
		})
	}
}

func TestWorkerProfileReviewsApplyToOneFollowUpOrStandaloneReview(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	service := newProfileTestService(t, ctx, dir)
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	fixture := &correctionFixture{T: t, Service: service, writer: reviewRuntime(), reviewer: reviewRuntime()}
	service.backends.Register(worker.Codex, struct {
		scriptedReviewRuntime
		worker.ModelChangeSupport
	}{fixture.writer, &codex.Backend{}})
	service.backends.Register(worker.OpenCode, fixture.reviewer.withOpenCodeModelChecks())
	review := ReviewerOptions{Runtime: RuntimeOpenCode, Model: "local/test", Effort: "high", CorrectionRounds: 100}
	profile, err := service.SaveWorkerProfile(WorkerProfileInput{
		Name: "reviewed", Runtime: profilePointer(RuntimeOpenCode), Role: profilePointer(readOnly),
		Kind: profilePointer("researcher"), Effort: profilePointer("high"), Reviewer: review,
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := WorkerOwner{OwnerID: "owner"}
	initial, err := service.Start(StartInput{Profile: profile.Name, Runtime: RuntimeCodex, Role: writing, Kind: "implementer",
		Repository: initStartupTestRepository(t), Task: "Write", WorkerOwner: owner, SubmissionID: "profile-start"})
	if err != nil {
		t.Fatal(err)
	}
	fixture.checkout = fixture.turn(fixture.writer).Checkout
	fixture.edit("42")
	fixture.writer.reply <- "Initial implementation"
	result := fixture.wait(initial.RequestID)
	fixture.turn(fixture.reviewer)
	fixture.reviewer.reply <- `{"verdict":"clean"}`
	fixture.wait(result.Review.ReviewerRequestID)

	plain, err := service.Submit(SubmitInput{WorkerID: initial.WorkerID, Task: "Check the change"}, Coordinator)
	if err != nil || plain.Reviewer != nil || plain.Correction != nil {
		t.Fatalf("plain follow-up = %+v, %v", plain, err)
	}
	fixture.turn(fixture.writer)
	fixture.writer.reply <- "Checked the change"
	result = fixture.wait(plain.RequestID)
	if result.Reviewer.requested() || result.Review != nil || result.Correction != nil {
		t.Fatalf("plain follow-up review = %+v", result.Review)
	}

	withoutReview := SubmitInput{WorkerID: initial.WorkerID, Task: "Check without review",
		Profile: profile.Name, SubmissionID: "skip-profile-review", WorkerOwner: owner}
	if err := json.Unmarshal([]byte(`{"no_review":true}`), &withoutReview); err != nil {
		t.Fatal(err)
	}
	skipped, err := service.Submit(withoutReview, Coordinator)
	if err != nil || skipped.Reviewer != nil || skipped.Correction != nil {
		t.Fatalf("follow-up with review disabled = %+v, %v", skipped, err)
	}
	fixture.turn(fixture.writer)
	fixture.writer.reply <- "Checked without review"
	if result := fixture.wait(skipped.RequestID); result.Reviewer.requested() || result.Review != nil {
		t.Fatalf("unreviewed follow-up got a review: %+v", result.Review)
	}

	standalone, err := service.StartIndependentReview(t.Context(), ReviewRequestInput{
		Profile: profile.Name, RequestID: skipped.RequestID, WorkerOwner: owner, Reviewer: ReviewerOptions{CorrectionRounds: 3},
	})
	if err != nil || standalone.Reviewer == nil || standalone.Correction == nil || standalone.Correction.Limit != 3 {
		t.Fatalf("standalone review = %+v, %v", standalone, err)
	}
	fixture.turn(fixture.reviewer)
	fixture.reviewer.reply <- `{"verdict":"clean"}`
	fixture.wait(standalone.RequestID)

	input := SubmitInput{WorkerID: initial.WorkerID, Task: "Adjust the answer", Profile: profile.Name,
		Model: profilePointer("explicit-model"), SubmissionID: "profile-follow-up", WorkerOwner: owner}
	followUp, err := service.Submit(input, Coordinator)
	if err != nil || followUp.Reviewer == nil || !reflect.DeepEqual(*followUp.Reviewer, profile.Reviewer) ||
		followUp.Correction == nil || followUp.Correction.Limit != 100 ||
		!slices.Equal(followUp.IgnoredProfileFields, []string{"runtime", "role", "kind", "effort"}) {
		t.Fatalf("profile follow-up = %+v, %v", followUp, err)
	}
	turn := fixture.turn(fixture.writer)
	// The OpenCode profile's effort does not reach a Codex worker.
	if turn.Requested.Model != *input.Model || turn.Requested.Effort != "" {
		t.Fatalf("follow-up model settings = %+v", turn.Requested)
	}
	fixture.edit("43")
	fixture.writer.reply <- "Adjusted the answer"
	result = fixture.wait(followUp.RequestID)
	fixture.turn(fixture.reviewer)
	fixture.reviewer.reply <- `{"verdict":"clean"}`
	fixture.wait(result.Review.ReviewerRequestID)
	status, err := service.Status(followUp.RequestID)
	if err != nil || status.Runtime != RuntimeCodex || status.Role != writing || status.Kind != "implementer" {
		t.Fatalf("worker after profile follow-up = %+v, %v", status, err)
	}
	if _, err := service.RemoveWorkerProfile(profile.Name); err != nil {
		t.Fatal(err)
	}

	stop()
	service.WaitForShutdown()
	restored := newProfileTestService(t, t.Context(), dir)
	if replay, err := restored.Submit(input, Coordinator); err != nil || !reflect.DeepEqual(replay, followUp) {
		t.Fatalf("replayed follow-up = %+v, %v, want %+v", replay, err, followUp)
	}
}

func TestProfileModelSettingsApplyOnlyToTheirRuntime(t *testing.T) {
	t.Parallel()
	s := capabilityService(t, nil)
	codexWorker := Worker{Runtime: RuntimeCodex, Role: writing}
	for _, tt := range []struct {
		name    string
		profile WorkerProfile
		worker  Worker
		apply   bool
		ignored []string
	}{
		{name: "codex profile", profile: WorkerProfile{Runtime: RuntimeCodex, Model: "gpt", Effort: "high"}, worker: codexWorker, apply: true},
		{name: "default runtime", profile: WorkerProfile{Model: "gpt"}, worker: codexWorker, apply: true},
		{name: "other runtime", profile: WorkerProfile{Runtime: RuntimeOpenCode, Model: "local/test", Effort: "high"}, worker: codexWorker,
			ignored: []string{"runtime", "model", "effort"}},
		{name: "worker without model changes", profile: WorkerProfile{Runtime: RuntimeClaudeCode, Effort: "high"},
			worker: Worker{Runtime: RuntimeClaudeCode, Role: writing}, ignored: []string{"effort"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.profileModelSettingsApply(tt.profile, tt.worker); got != tt.apply {
				t.Fatalf("modelSettingsApplyTo = %v, want %v", got, tt.apply)
			}
			if got := s.ignoredFollowUpFields(tt.profile, tt.worker); !slices.Equal(got, tt.ignored) {
				t.Fatalf("ignored = %v, want %v", got, tt.ignored)
			}
		})
	}
}

func TestStandaloneReviewNamesAProfileWithoutReview(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	service := newProfileTestService(t, ctx, t.TempDir())
	t.Cleanup(func() { stop(); service.WaitForShutdown() })

	if _, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "plain", Role: profilePointer(writing)}); err != nil {
		t.Fatal(err)
	}
	_, err := service.StartIndependentReview(t.Context(), ReviewRequestInput{Profile: "plain", RequestID: "request_missing"})
	if err == nil || !strings.Contains(err.Error(), `worker profile "plain" has no review settings`) {
		t.Fatalf("error = %v", err)
	}
}

func newProfileTestService(t *testing.T, ctx context.Context, dir string) *Service {
	t.Helper()
	service, err := NewService(ctx, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}

	return service
}

func profilePointer[T any](value T) *T {
	return &value
}
