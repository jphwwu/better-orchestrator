package copilot

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Available is removed by copilot-runtime 09, when the switch opens for good.
func (Backend) Available() bool { return Enabled() }

var errGitHubRead = errors.New("github_read requires Codex, Claude Code or OpenCode")

func (Backend) StartRestrictions(worker.Role) worker.StartRestrictions {
	return worker.StartRestrictions{GitHubRead: errGitHubRead}
}

func (Backend) ValidateStartModel(model string, effort *string) error {
	if effort != nil && strings.TrimSpace(*effort) == "" {
		return errors.New("reasoning effort must not be empty")
	}
	if model != "" {
		return ValidateModelName(model)
	}
	return nil
}

func (Backend) ModelChange() worker.ModelChange {
	return worker.ModelChange{
		ReopenMissingModel: "specify a Copilot model ID such as gpt-6.2-sol",
	}
}

// Homes is the directory of the workers' Copilot homes in a state directory.
func Homes(stateDir string) string { return filepath.Join(stateDir, "copilot-home") }

func (Backend) SessionHome(stateDir, workerID string) string {
	return filepath.Join(Homes(stateDir), workerID)
}

func (Backend) ModelChecks() worker.ModelChecks {
	return worker.ModelChecks{AtStart: true, BeforeRestart: true}
}

// ClosesWorktreeParent: Copilot resolves the sandbox's paths again for every
// command, so a link in the worktree's place would open where it leads
// (docs/adr/0015).
func (Backend) ClosesWorktreeParent() bool { return true }

// EndLeftoverProcesses ends what Copilot and its commands left running when
// the service that started them died.
func (Backend) EndLeftoverProcesses(ctx context.Context, d worker.Descriptor) error {
	if d.RuntimeHome == "" {
		return errors.New("the home of the Copilot CLI worker is unknown")
	}
	return endPreviousProcess(ctx, d.RuntimeHome)
}
