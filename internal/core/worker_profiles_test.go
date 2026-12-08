package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerProfilePersistsAndRunningWorkerKeepsItsSettings(t *testing.T) {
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
	if profile, err := restarted.WorkerProfile(saved.Name); err != nil || profile != revised {
		t.Fatalf("restored profile = %+v, %v", profile, err)
	}
	if _, err := restarted.RemoveWorkerProfile(saved.Name); err != nil {
		t.Fatal(err)
	}

	assertWorkerProfileStatus(t, restarted, receipt, preview)
	if replay, err := restarted.Start(input); err != nil || replay != receipt {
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
