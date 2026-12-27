package core

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

var errProjectReview = errors.New("project_only cannot confine separate reviewers or verifiers, including read-only Codex workers. Request work without a review (--no-review)")

// checkProjectAccess validates the resolved start, including profile grants.
// Reject it before sign-in, model discovery or reading any imported files.
func (a askedStart) checkProjectAccess(rt Runtime) error {
	if rt.orDefault() == RuntimeCodex {
		return codex.ErrProjectOnly
	}
	if rt != RuntimeCopilot {
		return fmt.Errorf("project_only cannot verify a filesystem read boundary for %s; use isolated Copilot CLI %s on macOS or a separate account with only the required files", rt.Label(), copilot.Pin)
	}
	if a.Reviewer.requested() {
		return errProjectReview
	}
	access := worker.StartAccess{
		GitHubRead: a.GitHubRead, MCPServers: a.MCPServers, Skills: a.Skills, CopilotConfig: a.CopilotConfig,
		CheckCommands: a.CheckCommands, AllowLocalhost: a.AllowLocalhost,
		SimulatorTests: a.SimulatorTests != nil && *a.SimulatorTests,
	}
	if a.EnvFile != nil {
		access.EnvFile = *a.EnvFile
	}
	return copilot.CheckProjectAccess(access, a.AskApprovals)
}

// AccessRight describes an effective setting and how far its enforcement
// can be checked. The preflight precedes the runtime's answer.
type AccessRight struct {
	Scope        string `json:"scope"`
	Source       string `json:"source"`
	Verification string `json:"verification"`
}

// WorkerAccessReport is also kept on the accepted start for submission replay.
// A receipt is durable before a session opens, even if its policy later fails.
type WorkerAccessReport struct {
	Stage       string      `json:"stage"`
	Role        string      `json:"role"`
	ProjectOnly bool        `json:"project_only"`
	BroadAccess bool        `json:"broad_access"`
	Read        AccessRight `json:"read"`
	Write       AccessRight `json:"write"`
	Network     AccessRight `json:"network"`
	Git         AccessRight `json:"git"`
	MCP         AccessRight `json:"mcp"`
	Approvals   AccessRight `json:"approvals"`
	Tools       AccessRight `json:"tools"`
	Review      AccessRight `json:"review,omitzero"`
}

func (r resolvedStart) accessReport() *WorkerAccessReport {
	if r.Runtime != RuntimeCodex && r.Runtime != RuntimeCopilot {
		return nil
	}
	report := &WorkerAccessReport{
		Stage: "preflight", Role: r.Role, ProjectOnly: r.ProjectOnly,
		Git:       AccessRight{"read repository and shared Git metadata", "role and commit mode", "broker checks every supported Git write"},
		Network:   AccessRight{"command network blocked, runtime connects to provider", "runtime sandbox", "pending session check"},
		Approvals: AccessRight{"no escalation", "role and start options", "enforced by service"},
		MCP:       AccessRight{"no external servers", "isolated Copilot configuration", "service controls imports"},
	}
	if r.Runtime == RuntimeCodex {
		report.BroadAccess = true
		report.Read = AccessRight{"checkout and files outside the project, including other worktrees, home files, global instructions and potentially process environments", "Codex sandbox", "no verified read boundary even with an empty MCP selection. Use a separate account containing only the required files for isolation"}
		report.Write = AccessRight{"no command writes", "Codex sandbox", "pending thread check"}
		report.Tools = AccessRight{"shell and configured tools, trusted project hooks may run as the local account", "Codex configuration", "outside command sandbox for hooks"}
		report.MCP = AccessRight{"Codex defaults, including configured servers and connectors", "Codex configuration", "no isolation guarantee for servers"}
		if r.MCPServers != nil {
			report.MCP = AccessRight{fmt.Sprintf("%d selected servers", len(r.MCPServers)), "resolved start selection", "selection pending thread open, servers can run as the local account"}
			if len(r.MCPServers) == 0 {
				report.MCP.Scope = "all servers disabled"
			}
		}
		if len(r.GitHubRead) > 0 {
			report.Tools.Scope += fmt.Sprintf(", service GitHub reads for %d repositories", len(r.GitHubRead))
			report.Network.Scope += ", GitHub through service"
			report.Read.Scope += ", GitHub CLI configuration excluded by named profile"
		}
	} else {
		report.Read = AccessRight{"checkout, shared Git metadata, private session files and logs, bundled skills and system directories including Homebrew, system configuration and system libraries", "Copilot sandbox and system defaults", "pending command policy check, some system reads implicit, file tools rely on the trusted runtime"}
		if !r.ProjectOnly {
			report.Read.Scope += ", host toolchains and dependency caches"
		}
		report.Write = AccessRight{"private temporary, cache and session files", "Copilot sandbox", "pending policy check"}
		report.Tools = AccessRight{"file search and read, shell and edit requests refused", "Copilot CLI and permission table", "service checks permission requests, runtime process trusted"}
		if r.Role == writing {
			report.Tools.Scope = "file tools and sandboxed shell"
		}
		report.Tools.Scope += ", repository hooks (.github/hooks) can run sandboxed commands without a permission request"
		if r.CopilotConfig == "user" || len(r.MCPServers) > 0 {
			report.BroadAccess = true
			report.MCP = AccessRight{fmt.Sprintf("%d selected servers", len(r.MCPServers)), "resolved Copilot imports", "servers outside the sandbox can use account files and network"}
			if r.CopilotConfig == "user" {
				report.MCP.Scope = "all usable user servers"
			}
		}
		if r.CopilotConfig == "user" {
			report.Tools.Scope += ", user skills and instructions"
		}
		if len(r.Skills) > 0 {
			report.Tools.Scope += fmt.Sprintf(", %d imported skills", len(r.Skills))
		}
	}
	if len(r.ReadPaths) != 0 {
		report.Read.Scope += fmt.Sprintf(", %d additional read paths", len(r.ReadPaths))
		report.Read.Source += " and resolved read_paths"
	}
	if r.DiffBase != nil {
		report.Read.Scope += ", diff snapshot"
	}
	if r.Role == writing {
		if r.Reviewer.requested() {
			report.addReviewAccess(r)
		}
		report.Write.Scope = "assigned worktree except Git and protected agent settings, private temporary and cache files"
		if r.Runtime == RuntimeCopilot {
			report.Write.Scope += ", private session files"
			report.MCP.Scope += ", service worktree_git"
		}
		report.Git.Scope += ", stage via Git broker on assigned branch, no brokered push"
		if !r.Commit.NoCommit() {
			report.Git.Scope += ", commit and merge assigned base"
		} else {
			report.Git.Scope += ", commits and merges refused"
		}
		if r.AskApprovals {
			report.Approvals = AccessRight{"user can allow commands outside the sandbox with account rights and network, grants keep Codex commands sandboxed", "ask_approvals", "service checks each escalation"}
			report.Network.Scope += ", approved escalations can use network"
		}
		if r.SimulatorTests {
			report.Tools.Scope += ", listed simulator tests can run code with account rights and network"
			report.Network.Scope += ", simulator processes can use network"
		}
		if len(r.CheckCommands)+len(r.RequiredCases) > 0 {
			report.Tools.Scope += ", service runs host sandbox checks"
			if r.EnvFile != "" {
				report.Tools.Scope += ", checks receive env file values"
			}
			if len(r.AllowLocalhost) > 0 {
				report.Network.Scope += fmt.Sprintf(", host checks may reach local ports %v", r.AllowLocalhost)
			}
		}
	}
	return report
}

// Review workers use a separate snapshot and inherit the writer's read paths.
// Only a Codex-to-Codex review inherits the MCP selection (newReviewWorker).
func (report *WorkerAccessReport) addReviewAccess(r resolvedStart) {
	var scopes []string
	add := func(kind string, rt Runtime) {
		scope := kind + " (" + rt.Label() + ") "
		switch rt {
		case RuntimeCodex:
			report.BroadAccess = true
			scope += "can read outside the project, including other worktrees, home files, global instructions and potentially process environments. Use a separate account for isolation"
			if r.Runtime == RuntimeCodex && r.MCPServers != nil {
				scope += ". Inherits the writer's MCP selection"
			} else {
				scope += ". Uses Codex default MCP servers and connectors"
			}
		case RuntimeCopilot:
			scope += "uses file tools, system paths, toolchains and caches, sandboxed repository hooks and no external MCP servers"
		default:
			report.BroadAccess = true
			scope += "uses its own runtime permissions without a verified project read boundary"
		}
		scopes = append(scopes, scope)
	}
	panel := r.Reviewer.panel()
	for _, reviewer := range panel {
		add("reviewer", reviewer.Runtime)
	}
	if r.Reviewer.verifiesFindings() {
		rt := panel[0].Runtime
		if r.Reviewer.Verifier != nil {
			rt = r.Reviewer.Verifier.Runtime
		}
		add("verifier", rt)
	}
	report.Review = AccessRight{
		Scope:        "separate read-only workers with the review snapshot and inherited read paths. " + strings.Join(scopes, ". "),
		Source:       "resolved review settings",
		Verification: "each worker has its own runtime checks",
	}
}
