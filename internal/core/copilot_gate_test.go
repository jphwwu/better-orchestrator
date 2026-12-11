package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
)

// copilotRefusal is what every surface answers for the Copilot runtime while
// its switch is closed: the answer for any runtime this build does not have.
const copilotRefusal = `unsupported worker runtime "copilot"`

// While the switch is closed, every way to name the runtime refuses it with
// one message, and nothing that lists runtimes names it.
func TestCopilotRuntimeIsRefusedEverywhereWhileTheSwitchIsClosed(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	setFakeCopilot(t, log)
	service := capabilityService(t, map[Runtime]string{RuntimeCodex: "1", RuntimeOpenCode: "2.5.1", RuntimeClaudeCode: "2.1.340"})
	repository := initStartupTestRepository(t)
	copilotRuntime, verify := RuntimeCopilot, true

	refusals := map[string]error{}
	_, refusals["start"] = service.Start(StartInput{Repository: repository, Runtime: RuntimeCopilot, Task: "Read."})
	_, refusals["preview_worker_start"] = service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeCopilot})
	_, refusals["profile"] = service.SaveWorkerProfile(WorkerProfileInput{Name: "copilot-reader", Runtime: &copilotRuntime})
	_, refusals["reviewer"] = service.PreviewWorkerStart(WorkerStartOptions{
		Role: writing, Reviewer: ReviewerOptions{Runtime: RuntimeCopilot},
	})
	_, refusals["verifier"] = service.PreviewWorkerStart(WorkerStartOptions{
		Role: writing, Reviewer: ReviewerOptions{Runtime: RuntimeCodex, VerifyFindings: &verify, Verifier: &VerifierSpec{Runtime: RuntimeCopilot}},
	})
	_, refusals["runtime_capabilities"] = service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: RuntimeCopilot})
	_, refusals["list_models"] = service.ListModels(t.Context(), ModelCatalogInput{Runtime: RuntimeCopilot})
	for surface, err := range refusals {
		if err == nil || !strings.Contains(err.Error(), "copilot") {
			t.Errorf("%s accepted the Copilot runtime: %v", surface, err)
		}
	}
	for _, surface := range []string{"start", "preview_worker_start", "profile", "reviewer", "verifier"} {
		if err := refusals[surface]; err != nil && !strings.Contains(err.Error(), copilotRefusal) {
			t.Errorf("%s refused with %q, not with %q", surface, err, copilotRefusal)
		}
	}

	capabilities, err := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{})
	models, modelsErr := service.ListModels(t.Context(), ModelCatalogInput{})
	if err != nil || modelsErr != nil {
		t.Fatal(err, modelsErr)
	}
	for name, report := range map[string]any{"runtime_capabilities": capabilities, "list_models": models} {
		if encoded, _ := json.Marshal(report); strings.Contains(strings.ToLower(string(encoded)), "copilot") {
			t.Errorf("%s names the Copilot runtime: %s", name, encoded)
		}
	}
	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Copilot ran while the switch was closed: %v", err)
	}
}

// An unknown runtime is refused with the runtimes this build offers, Copilot
// among them only while its switch is open.
func TestUnknownRuntimeIsRefusedWithTheRuntimesTheBuildOffers(t *testing.T) {
	service := capabilityService(t, nil)
	refusals := func() []error {
		_, capabilitiesErr := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: "gemini"})
		_, modelsErr := service.ListModels(t.Context(), ModelCatalogInput{Runtime: "gemini"})
		return []error{capabilitiesErr, modelsErr}
	}

	for _, err := range refusals() {
		if err == nil || !strings.HasSuffix(err.Error(), "use codex, opencode or claude-code") {
			t.Errorf("closed switch: unknown runtime = %v", err)
		}
	}
	copilot.EnableForTest(t)
	for _, err := range refusals() {
		if err == nil || !strings.HasSuffix(err.Error(), "use codex, opencode, claude-code or copilot") {
			t.Errorf("open switch: unknown runtime = %v", err)
		}
	}
}

// With the switch open, a read-only Copilot worker passes the start checks
// and a writer is refused until ticket 04 brings the Git rules.
func TestCopilotWriterIsRefusedNamingTicket04(t *testing.T) {
	copilot.EnableForTest(t)
	service := capabilityService(t, nil)

	if _, err := service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeCopilot, Model: "gpt-6.2-sol"}); err != nil {
		t.Fatalf("a read-only Copilot worker was refused: %v", err)
	}
	_, err := service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeCopilot, Role: writing})
	if err == nil || !strings.Contains(err.Error(), "ticket 04") {
		t.Fatalf("a Copilot writer = %v, want a refusal naming ticket 04", err)
	}
	if _, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeCopilot, Role: writing, Task: "Edit."}); err == nil ||
		!strings.Contains(err.Error(), "ticket 04") {
		t.Fatalf("start of a Copilot writer = %v", err)
	}
}

// restart_request refuses to move a running request to the Copilot runtime
// while the switch is closed, and runs no Copilot.
func TestRestartOntoCopilotIsRefusedWhileTheSwitchIsClosed(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	setFakeCopilot(t, log)
	backend := startupTestBackend{entered: make(chan struct{})}
	service := newStartupTestService(t, t.TempDir(), backend)
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Read."})
	if err != nil {
		t.Fatal(err)
	}
	<-backend.entered

	_, err = service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Runtime: RuntimeCopilot})
	if err == nil || !strings.Contains(err.Error(), copilotRefusal) {
		t.Fatalf("restart onto Copilot = %v, want %q", err, copilotRefusal)
	}
	if _, err := service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Copilot ran while the switch was closed: %v", err)
	}
}
