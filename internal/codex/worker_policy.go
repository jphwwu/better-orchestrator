package codex

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

type WorkerPolicy string

const (
	ReadOnly       WorkerPolicy = "read-only"
	WorkspaceWrite WorkerPolicy = "workspace-write"
)

type effectiveWorkerPolicy struct {
	CWD               string `json:"cwd"`
	ApprovalPolicy    string `json:"approvalPolicy"`
	ApprovalsReviewer string `json:"approvalsReviewer"`
	Sandbox           struct {
		Type                string   `json:"type"`
		NetworkAccess       bool     `json:"networkAccess"`
		WritableRoots       []string `json:"writableRoots"`
		ExcludeTmpdirEnvVar bool     `json:"excludeTmpdirEnvVar"`
		ExcludeSlashTmp     bool     `json:"excludeSlashTmp"`
	} `json:"sandbox"`
}

// sandboxInstructions tell a Codex writing worker what its sandbox allows, so
// it does not ask the user for steps the sandbox already permits.
const sandboxInstructions = `

Your commands run in a sandbox. They can read files, write inside this worktree and in the private TMPDIR and GOCACHE set for you, and they have no network access. Run reads, builds, tests and edits inside the worktree normally, without requesting escalated permissions.`

const approvalInstructions = ` Staging, renames, removals, commits and a requested base merge need shared Git data the sandbox does not let you write: run them with escalated permissions, and Better Orchestrator runs them on your branch without asking the user. Request escalated permissions for anything else only when the step must leave the worktree or needs the network, and say why.`

const noApprovalInstructions = ` Approvals are disabled. If a command fails because of the sandbox, report it in your reply and continue with the work the sandbox allows. Do not retry the failed command or request escalated permissions. Use the worktree_git tool for staging, renaming, removing and committing files, and for a merge of your base when requested.`

// threadOptions configures a worker thread. private is a writing worker's
// own directory for temporary files and the Go build cache, writable in the
// sandbox; environment is the path the command environment names for it
// (workerEnvironment).
func (p WorkerPolicy) threadOptions(checkout, charter, private, environment, approvalPolicy string, settings ModelSettings, projectToTrust string, simulatorTests bool) map[string]any {
	simulatorTests = simulatorTests && p == WorkspaceWrite
	if p == WorkspaceWrite {
		charter += sandboxInstructions
		if approvalPolicy == "on-request" {
			charter += approvalInstructions
		} else {
			charter += noApprovalInstructions
		}
		if simulatorTests {
			charter += simulatorTestInstructions
		}
	}

	// A developer message outranks branch rules in the repository's AGENTS.md.
	options := map[string]any{
		"cwd": checkout, "sandbox": p, "approvalPolicy": approvalPolicy,
		"approvalsReviewer": "user", "ephemeral": true, "developerInstructions": charter,
	}
	// The simulator test tool works whatever the approval policy: an
	// accepted escalation would run the test without any sandbox.
	var tools []map[string]any
	if p == WorkspaceWrite && approvalPolicy == "never" {
		tools = append(tools, worktreeGitTool())
	}
	if simulatorTests {
		tools = append(tools, simulatorTestTool())
	}
	if len(tools) > 0 {
		options["dynamicTools"] = tools
	}
	if settings.Model != "" {
		options["model"] = settings.Model
	}

	config := map[string]any{"features.default_mode_request_user_input": true}
	if projectToTrust != "" {
		config["projects"] = map[string]any{projectToTrust: map[string]string{"trust_level": "trusted"}}
	}
	if p == WorkspaceWrite {
		config["sandbox_workspace_write"] = map[string]any{
			"writable_roots": []string{checkout, private}, "network_access": false,
			"exclude_tmpdir_env_var": true, "exclude_slash_tmp": true,
		}
		// Builds and tests need a writable temporary directory and Go build
		// cache; the user's own stay outside the sandbox. Escalated commands
		// see the same variables, which then lead elsewhere.
		variables := map[string]string{}
		for _, entry := range sandbox.CacheEnvironment(environment) {
			name, value, _ := strings.Cut(entry, "=")
			variables[name] = value
		}
		config["shell_environment_policy"] = map[string]any{"set": variables}
	} else {
		configureReadOnlyShell(config)
	}
	if settings.Effort != "" {
		config["model_reasoning_effort"] = settings.Effort
	}
	options["config"] = config

	return options
}

func (p WorkerPolicy) approvalPolicy(askApprovals bool) string {
	if p == WorkspaceWrite && askApprovals {
		return "on-request"
	}
	return "never"
}

type configuredProjects map[string]struct {
	TrustLevel string `json:"trust_level"`
}

func (s *Session) projectToTrust(ctx context.Context) (string, error) {
	var current struct {
		Config *struct {
			Projects configuredProjects
		}
	}
	if err := s.call(ctx, "config/read", map[string]any{}, &current, nil); err != nil {
		return "", err
	}
	if current.Config == nil {
		return "", fmt.Errorf("Codex did not return the effective configuration")
	}
	return s.trustOverride(ctx, current.Config.Projects)
}

func (s *Session) trustOverride(ctx context.Context, projects configuredProjects) (string, error) {
	if projects[s.checkout].TrustLevel != "" {
		return "", nil
	}

	project, err := s.trustRoot(ctx)
	if err != nil || projects[project].TrustLevel != "" {
		return "", err
	}
	return project, nil
}

// Codex also consults the main checkout's trust decision for linked worktrees.
func (s *Session) trustRoot(ctx context.Context) (string, error) {
	common := s.git.CommonDir
	if common == "" {
		info, err := os.Stat(filepath.Join(s.checkout, ".git"))
		if os.IsNotExist(err) || (err == nil && info.IsDir()) {
			return s.checkout, nil
		}
		if err != nil {
			return "", err
		}

		cmd := exec.CommandContext(ctx, "git", "-C", s.checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
		cmd.Env = sandbox.RuntimeEnvironment("")
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("locate the worker's Git directory: %w", err)
		}
		common, err = filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
		if err != nil {
			return "", err
		}
	}

	if filepath.Base(common) == ".git" {
		return filepath.Dir(common), nil
	}
	return s.checkout, nil
}

func (p WorkerPolicy) verify(checkout, private, approvalPolicy string, effective effectiveWorkerPolicy) error {
	granted := effective.Sandbox
	effectiveCheckout, err := filepath.EvalSymlinks(effective.CWD)
	valid := err == nil && effectiveCheckout == checkout &&
		!granted.NetworkAccess && effective.ApprovalPolicy == approvalPolicy &&
		effective.ApprovalsReviewer == "user"
	if p == WorkspaceWrite {
		valid = valid && granted.Type == "workspaceWrite" && granted.ExcludeTmpdirEnvVar && granted.ExcludeSlashTmp
		for _, root := range granted.WritableRoots {
			path, err := filepath.EvalSymlinks(root)
			valid = valid && err == nil && (path == checkout || path == private)
		}
	} else {
		valid = valid && granted.Type == "readOnly"
	}

	if !valid {
		return fmt.Errorf("Codex did not apply the requested %s worker policy", p)
	}
	return nil
}
