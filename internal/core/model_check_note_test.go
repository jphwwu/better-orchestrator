package core

import (
	"reflect"
	"testing"
)

func TestPreviewNotesWhichOpenCodeSettingsAreCheckedAtStart(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	verify := true
	preview, err := service.PreviewWorkerStart(WorkerStartOptions{
		Runtime: RuntimeOpenCode, Role: writing, Model: "local/fast",
		Reviewer: ReviewerOptions{
			Reviewers: []ReviewerSpec{
				{Runtime: RuntimeOpenCode, Model: "local/fast", Effort: "high"},
				{Runtime: RuntimeCodex, Model: "gpt-6.2-sol"},
				{Runtime: RuntimeOpenCode},
			},
			VerifyFindings: &verify,
			Verifier:       &VerifierSpec{Runtime: RuntimeOpenCode, Effort: "low"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	want := []ReviewerModelCheck{
		{Setting: "reviewers[0]", ModelCheck: ModelCheckAtStart},
		{Setting: "verifier", ModelCheck: ModelCheckAtStart},
	}
	if preview.ModelCheck != ModelCheckAtStart || !reflect.DeepEqual(preview.ReviewerModelChecks, want) {
		t.Fatalf("preview notes = %q, %+v; want %q, %+v", preview.ModelCheck, preview.ReviewerModelChecks, ModelCheckAtStart, want)
	}

	plain, err := service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeOpenCode, Role: writing,
		Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode}})
	if err != nil {
		t.Fatal(err)
	}
	if plain.ModelCheck != "" || plain.ReviewerModelChecks != nil {
		t.Fatalf("settings without a model or effort carry a note: %+v", plain)
	}

	codex, err := service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeCodex, Model: "gpt-6.2-sol"})
	if err != nil {
		t.Fatal(err)
	}
	if codex.ModelCheck != "" {
		t.Fatalf("a Codex worker's preview claims a deferred check: %q", codex.ModelCheck)
	}
}
