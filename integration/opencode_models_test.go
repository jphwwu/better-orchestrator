package integration

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// The fixture OpenCode lists these models for `opencode models`, in the order
// OpenCode prints them: one provider/model per line.
const fixtureOpenCodeModels = `github-copilot/claude-fable-5
github-copilot/gpt-5.6-luna
github-copilot/gemini-4-neon
openai/reviewer
opencode-go/minimax-m4
`

// unsupportedFixtureModel is listed and passes the ACP check, but the fixture's
// provider refuses it at the first prompt, like github-copilot/gpt-5.6-luna did.
const unsupportedFixtureModel = "github-copilot/gpt-5.6-luna"

// cliOutput runs the CLI and returns what it printed apart from stderr, with the
// exit error, if any.
func cliOutput(h *harness, args ...string) (stdout, stderr string, err error) {
	h.t.Helper()
	command := h.command(args...)
	var diagnostics strings.Builder
	command.Stderr = &diagnostics
	out, err := command.Output()
	return string(out), diagnostics.String(), err
}

func TestModelsListsOnlyTheModelsOfTheChosenProvider(t *testing.T) {
	h := newOpenCodeFixture(t)

	stdout, stderr, err := cliOutput(h, "models", "--runtime", "opencode", "--provider", "github-copilot")
	want := "github-copilot/claude-fable-5\ngithub-copilot/gpt-5.6-luna\ngithub-copilot/gemini-4-neon\n"
	if err != nil || stdout != want {
		t.Fatalf("models --provider github-copilot = %q, %v, %s; want %q", stdout, err, stderr, want)
	}

	all := cliJSON[struct {
		Runtime  string
		Provider string
		Models   []string
	}](h, "models", "--runtime", "opencode", "--json")
	if all.Runtime != "opencode" || all.Provider != "" || len(all.Models) != 5 {
		t.Fatalf("models --json = %+v", all)
	}

	scoped := cliJSON[struct {
		Provider string
		Models   []string
	}](h, "models", "--runtime", "opencode", "--provider", "openai", "--json")
	if scoped.Provider != "openai" || !slices.Equal(scoped.Models, []string{"openai/reviewer"}) {
		t.Fatalf("models --provider openai --json = %+v", scoped)
	}

	_, stderr, err = cliOutput(h, "models", "--runtime", "opencode", "--provider", "github")
	if err == nil || !strings.Contains(stderr, `no models for provider "github"`) || !strings.Contains(stderr, "github-copilot") {
		t.Fatalf("models for an unknown provider: %v, %q", err, stderr)
	}
	if _, stderr, err = cliOutput(h, "models", "--provider", "openai"); err == nil || !strings.Contains(stderr, "usage: better-orchestrator models") {
		t.Fatalf("models without a runtime: %v, %q", err, stderr)
	}
}

func TestModelsCheckPrintsTheEffortVariantsOrTheRejection(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_EFFORT_VALUES", "default,low,high")
	t.Setenv("BO_TEST_OPENCODE_EFFORT_CURRENT", "low")
	h := newOpenCodeFixture(t)

	stdout, stderr, err := cliOutput(h, "models", "--runtime", "opencode", "--check", "github-copilot/gemini-4-neon")
	for _, want := range []string{"OpenCode accepted model github-copilot/gemini-4-neon", "Effort variants: default, low, high", "Default effort: low"} {
		if err != nil || !strings.Contains(stdout, want) {
			t.Fatalf("models --check = %q, %v, %s; want %q", stdout, err, stderr, want)
		}
	}

	checked := cliJSON[struct {
		Runtime       string
		Model         string
		Efforts       []string
		DefaultEffort string `json:"default_effort"`
	}](h, "models", "--runtime", "opencode", "--check", "openai/reviewer", "--json")
	if checked.Runtime != "opencode" || checked.Model != "openai/reviewer" || checked.DefaultEffort != "low" ||
		!slices.Equal(checked.Efforts, []string{"default", "low", "high"}) {
		t.Fatalf("models --check --json = %+v", checked)
	}

	stdout, stderr, err = cliOutput(h, "models", "--runtime", "opencode", "--check", "missing/reviewer")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || stdout != "" ||
		!strings.Contains(stderr, `OpenCode rejected the model "missing/reviewer" over ACP`) || !strings.Contains(stderr, "Invalid model") {
		t.Fatalf("models --check of an unknown model = %q, %v, %q", stdout, err, stderr)
	}
	if _, stderr, err = cliOutput(h, "models", "--runtime", "opencode", "--check", "reviewer"); err == nil || !strings.Contains(stderr, "provider/model") {
		t.Fatalf("models --check without a provider: %v, %q", err, stderr)
	}
}

func TestModelsCheckSaysWhenAModelOffersNoEffortVariants(t *testing.T) {
	h := newOpenCodeFixture(t)

	stdout, stderr, err := cliOutput(h, "models", "--runtime", "opencode", "--check", "openai/reviewer")
	if err != nil || !strings.Contains(stdout, "Effort variants: none") || strings.Contains(stdout, "Default effort") {
		t.Fatalf("models --check without variants = %q, %v, %s", stdout, err, stderr)
	}
}

type confirmedSettings struct {
	Usage struct {
		RequestedModel  string `json:"requested_model"`
		VerifiedModel   string `json:"verified_model"`
		EffectiveEffort string `json:"effective_effort"`
	} `json:"usage"`
}

func TestOpenCodeStatusShowsTheModelAndEffortTheSessionConfirmed(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_EFFORT_VALUES", "default,low,high")
	t.Setenv("BO_TEST_OPENCODE_EFFORT_CURRENT", "low")
	h := newOpenCodeFixture(t)

	explicit := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--model", "openai/reviewer",
		"--effort", "high", "--task", "Review.")
	if result := cliJSON[testRequest](h, "wait", explicit.RequestID); result.Status != "completed" {
		t.Fatalf("explicit worker = %+v", result)
	}
	// An effort that was not asked for reports the variant OpenCode starts on.
	inherited := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--model", "openai/reviewer", "--task", "Review.")
	if result := cliJSON[testRequest](h, "wait", inherited.RequestID); result.Status != "completed" {
		t.Fatalf("inherited worker = %+v", result)
	}

	status := cliJSON[confirmedSettings](h, "status", explicit.RequestID)
	if status.Usage.VerifiedModel != "openai/reviewer" || status.Usage.EffectiveEffort != "high" || status.Usage.RequestedModel != "openai/reviewer" {
		t.Fatalf("status of the explicit worker = %+v", status)
	}
	status = cliJSON[confirmedSettings](h, "status", inherited.RequestID)
	if status.Usage.VerifiedModel != "openai/reviewer" || status.Usage.EffectiveEffort != "low" {
		t.Fatalf("status of the inherited worker = %+v", status)
	}

	for _, worker := range cliJSON[struct {
		Workers []struct {
			ID string
			confirmedSettings
		}
	}](h, "list").Workers {
		want := "high"
		if worker.ID == inherited.WorkerID {
			want = "low"
		}
		if worker.Usage.VerifiedModel != "openai/reviewer" || worker.Usage.EffectiveEffort != want {
			t.Fatalf("listed worker %s = %+v, want effort %s", worker.ID, worker.Usage, want)
		}
	}
}

func TestProviderRejectionAtTheFirstPromptFailsTheWorkerAndRemovesItsUnchangedWorktree(t *testing.T) {
	h := newOpenCodeFixture(t)
	commitInitialFile(h)
	worktrees := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	branches := gitInCheckout(h, h.repo, "branch", "--list")

	// The model is listed and the ACP check accepts it.
	if stdout, stderr, err := cliOutput(h, "models", "--runtime", "opencode", "--check", unsupportedFixtureModel); err != nil {
		t.Fatalf("the check refused the model: %q, %v, %s", stdout, err, stderr)
	}

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--role", "writing",
		"--model", unsupportedFixtureModel, "--task", "Implement the change.")
	result := cliJSON[testRequest](h, "wait", receipt.RequestID)
	for _, want := range []string{
		"the provider rejected model " + unsupportedFixtureModel, "The requested model is not supported",
		"ACP code -32603", "The worktree had no changes and was removed.",
	} {
		if result.Status != "failed" || !strings.Contains(result.Error, want) {
			t.Fatalf("rejected request = %+v, want a failure that says %q", result, want)
		}
	}

	workers := cliJSON[core.WorkerList](h, "list").Workers
	if len(workers) != 1 || workers[0].ID != receipt.WorkerID || !workers[0].WorktreeRemoved || workers[0].Closed {
		t.Fatalf("workers = %+v, want the failed worker listed with its worktree removed", workers)
	}
	if status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID); status.Status != "failed" || status.CanRetry || !status.WorktreeRemoved {
		t.Fatalf("status = %+v", status)
	}
	if after := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); after != worktrees {
		t.Fatalf("the rejected start left a worktree:\n%s", after)
	}
	if after := gitInCheckout(h, h.repo, "branch", "--list"); after != branches {
		t.Fatalf("the rejected start left a branch:\n%s", after)
	}

	// A read-only worker has no worktree: it only fails with the same cause.
	readOnly := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo,
		"--model", unsupportedFixtureModel, "--task", "Review.")
	if result := cliJSON[core.Request](h, "wait", readOnly.RequestID); result.Status != "failed" ||
		!strings.Contains(result.Error, "the provider rejected model "+unsupportedFixtureModel) || strings.Contains(result.Error, "worktree") {
		t.Fatalf("rejected read-only request = %+v", result)
	}
}
