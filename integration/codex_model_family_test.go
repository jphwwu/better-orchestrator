package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type familyReceipt struct {
	testReceipt
	Model string `json:"model"`
}

func modelFamilyFixture(t *testing.T, models ...string) (*harness, func(...string)) {
	t.Helper()
	catalog := filepath.Join(t.TempDir(), "codex-models.json")
	write := func(models ...string) {
		t.Helper()
		var options []codex.ModelOption
		for _, model := range models {
			options = append(options, codex.ModelOption{Model: model, DefaultEffort: "low",
				SupportedEfforts: []codex.ModelEffort{{Effort: "low"}}})
		}
		data, err := json.Marshal(options)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(catalog, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(models...)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_MODEL_CATALOG", catalog)
	return newSessionFixture(t), write
}

func TestCodexModelFamilyThroughCLIAndMCP(t *testing.T) {
	h, setCatalog := modelFamilyFixture(t, "gpt-6.2-astra", "gpt-6.3-astra", "gpt-6.10-sol", "gpt-6.9-sol", "gpt-reserve")
	session := connectMCP(h)
	preview := mcpJSON[core.WorkerStartPreview](h, session, "preview_worker_start", map[string]any{
		"role": "writing", "model": "sol", "reviewer": map[string]any{
			"reviewers":       []map[string]any{{"runtime": "codex", "model": "astra", "effort": "low"}},
			"verify_findings": true,
			"verifier":        map[string]any{"runtime": "codex", "model": "sol"},
		},
	})
	if preview.Model != "gpt-6.10-sol" || preview.Reviewer.Reviewers[0].Model != "gpt-6.3-astra" ||
		preview.Reviewer.Verifier.Model != "gpt-6.10-sol" {
		t.Fatalf("preview = %+v, verifier %+v", preview, preview.Reviewer.Verifier)
	}

	family := cliJSON[familyReceipt](h, "start", "--repo", h.repo, "--model", "astra", "--task", reportModelTask)
	exact := cliJSON[familyReceipt](h, "start", "--repo", h.repo, "--model", "gpt-6.2-astra", "--task", reportModelTask)
	for _, entry := range []struct {
		receipt familyReceipt
		model   string
	}{{family, "gpt-6.3-astra"}, {exact, "gpt-6.2-astra"}} {
		if entry.receipt.Model != entry.model {
			t.Fatalf("start receipt = %+v; want model %s", entry.receipt, entry.model)
		}
		expectWorkerTurnSettings(h, entry.receipt.testReceipt, entry.model+"/low")
		if status := cliJSON[modelSettings](h, "status", entry.receipt.RequestID); status.Model != entry.model {
			t.Fatalf("status = %+v; want %s", status, entry.model)
		}
	}

	profile := mcpJSON[core.WorkerProfile](h, session, "save_worker_profile", map[string]any{"name": "current", "model": "astra"})
	if profile.Model != "astra" {
		t.Fatalf("saved profile = %+v", profile)
	}
	setCatalog("gpt-6.2-astra", "gpt-6.3-astra", "gpt-6.4-astra", "gpt-6.10-sol")
	newer := mcpJSON[familyReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "profile": profile.Name, "task": reportModelTask, "submission_id": "family-start",
	})
	if newer.Model != "gpt-6.4-astra" {
		t.Fatalf("profile start receipt = %+v", newer)
	}
	expectWorkerTurnSettings(h, newer.testReceipt, "gpt-6.4-astra/low")

	changed := mcpJSON[familyReceipt](h, session, "submit_request", map[string]any{
		"worker_id": newer.WorkerID, "task": reportModelTask, "model": "sol", "effort": "low",
	})
	if changed.Model != "gpt-6.10-sol" {
		t.Fatalf("submit receipt = %+v", changed)
	}
	expectWorkerTurnSettings(h, changed.testReceipt, "gpt-6.10-sol/low")
	list := mcpJSON[core.WorkerList](h, session, "list_workers", map[string]any{})
	if !slices.ContainsFunc(list.Workers, func(worker core.Worker) bool {
		return worker.ID == newer.WorkerID && worker.Model == "gpt-6.10-sol"
	}) {
		t.Fatalf("list_workers did not show %s on gpt-6.10-sol: %+v", newer.WorkerID, list)
	}

	setCatalog("gpt-6.11-sol")
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()
	next := cliJSON[familyReceipt](h, "submit", "--worker", newer.WorkerID, "--task", reportModelTask)
	expectWorkerTurnSettings(h, next.testReceipt, "gpt-6.10-sol/low")
}

func TestCodexModelFamilyRefusalsCreateNoWorker(t *testing.T) {
	h, _ := modelFamilyFixture(t, "gpt-6.3-astra", "gpt-reserve")
	session := connectMCP(h)
	expectMCPStartError(h, session, map[string]any{
		"repository": h.repo, "role": "writing", "task": "Do not start", "model": "reserve",
	}, `unknown Codex model family "reserve"; available families: astra`)
	_, stderr, err := cliOutput(h, "start", "--repo", h.repo, "--role", "writing",
		"--task", "Do not start", "--model", "astra", "--effort", "high")
	if err == nil || !strings.Contains(stderr, `unsupported reasoning effort "high" for model "gpt-6.3-astra"`) {
		t.Fatalf("start error = %v, %q", err, stderr)
	}
	catalog := os.Getenv("BETTER_ORCHESTRATOR_TEST_MODEL_CATALOG")
	if err := os.Remove(catalog); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = cliOutput(h, "start", "--repo", h.repo, "--role", "writing", "--task", "Do not start", "--model", "astra")
	if err == nil || !strings.Contains(stderr, "could not read the catalog") || !strings.Contains(stderr, "available families: unavailable") {
		t.Fatalf("start error = %v, %q", err, stderr)
	}
	if workers := listedWorkers(h); len(workers) != 0 {
		t.Fatalf("a refused start left workers: %+v", workers)
	}
}

func TestCodexModelFamilyInTUIRestart(t *testing.T) {
	h, setCatalog := modelFamilyFixture(t, "gpt-6.2-astra", "gpt-6.3-astra")
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--model", "gpt-6.2-astra", "--task", reportModelTask)
	expectWorkerTurnSettings(h, first, "gpt-6.2-astra/low")
	failed := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", reportModelTask, "--model", "gpt-absent-fixture")
	if result := cliJSON[testRequest](h, "wait", failed.RequestID); result.Status != "failed" {
		t.Fatalf("failed request = %+v", result)
	}

	terminal := openTerminalAt(h, 30, 120)
	terminal.expect(h.context, t, "✕ Request failed")
	terminal.typeKeys(t, "\x1b[19~")
	terminal.expect(h.context, t, "Next gpt-6.2-astra · low")
	terminal.typeKeys(t, "\x1b[B\x1b[B")
	terminal.expect(h.context, t, "Next astra · low")
	setCatalog("gpt-6.2-astra", "gpt-6.3-astra", "gpt-6.4-astra")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Request restarted")
	pollUntil(t, func() bool { return listedWorkers(h)[0].LatestRequestID != failed.RequestID })
	last := listedWorkers(h)[0]
	expectWorkerTurnSettings(h, testReceipt{WorkerID: last.ID, RequestID: last.LatestRequestID}, "gpt-6.4-astra/low")
}
