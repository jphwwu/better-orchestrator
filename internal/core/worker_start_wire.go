package core

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func (input StartInput) Options() WorkerStartOptions {
	return WorkerStartOptions{
		RequiredCases: input.RequiredCases, ProjectOnly: input.ProjectOnly,
		Reviewer: input.Reviewer, NoReview: input.NoReview, Profile: input.Profile, Runtime: input.Runtime, Role: input.Role, Kind: input.Kind,
		Model: input.Model, Effort: input.Effort, AskApprovals: input.AskApprovals, NoQuestions: input.NoQuestions, Base: input.Base, DiffBase: input.DiffBase, DiffPaths: input.DiffPaths, DiffCommitFiles: input.DiffCommitFiles, Commit: input.Commit, Repository: input.Repository,
		ReadPaths: input.ReadPaths, GitHubRead: input.GitHubRead, MCPServers: input.MCPServers, Skills: input.Skills, CopilotConfig: input.CopilotConfig, StallAfterSeconds: input.StallAfterSeconds, CheckCommands: input.CheckCommands,
		EnvFile: input.EnvFile, AllowLocalhost: input.AllowLocalhost, SimulatorTests: input.SimulatorTests, MaxCredits: input.MaxCredits, MaxSteps: input.MaxSteps,
	}
}

func (a askedStart) submission(input StartInput, target string) submission {
	key := submission{
		GuidePlan:     input.guidePlan,
		RequiredCases: slices.Clone(a.RequiredCases), ProjectOnly: a.ProjectOnly,
		ID: input.SubmissionID, Target: target, Profile: a.Profile, Runtime: a.Runtime, Role: a.Role,
		AskApprovals: a.AskApprovals, NoQuestions: a.NoQuestions, Base: a.Base, DiffBase: a.DiffBase, DiffPaths: a.DiffPaths, DiffCommitFiles: a.DiffCommitFiles,
		Commit: a.Commit, GitHubRead: a.GitHubRead, ReadPaths: a.ReadPaths, CheckCommands: a.CheckCommands, MCPServers: a.MCPServers, Skills: a.Skills, CopilotConfig: a.CopilotConfig,
		EnvFile: a.EnvFile, AllowLocalhost: a.AllowLocalhost, SimulatorTests: a.SimulatorTests,
		StallAfterSeconds: a.StallAfterSeconds, Reviewer: a.Reviewer, NoReview: a.NoReview,
		MaxCredits: clonePtr(a.MaxCredits), MaxSteps: clonePtr(a.MaxSteps),
		RunBudget: input.RunBudget, BudgetOwner: input.budgetOwner(), KeepRunOpen: input.KeepRunOpen,
		WorkerIdentity: WorkerIdentity{Name: input.Name, Kind: a.Kind, RunLabel: input.RunLabel},
	}
	// Omitted commit and auto share the legacy key even for a profiled start.
	if key.Commit == worker.CommitAuto {
		key.Commit = ""
	}
	key.Model = a.Model
	if a.Effort != nil {
		key.Effort = *a.Effort
	}
	return key
}

func (r resolvedStart) preview() WorkerStartPreview {
	return WorkerStartPreview{
		RequiredCases: r.RequiredCases, ProjectOnly: r.ProjectOnly, AccessReport: r.accessReport(),
		Profile: r.Profile, Runtime: r.Runtime, Role: r.Role, Kind: r.Kind,
		AskApprovals: r.AskApprovals, NoQuestions: r.NoQuestions, Commit: r.Commit, CommitConvention: r.CommitConvention,
		BaseRef: r.baseRef, BaseCommit: r.base.Commit, DiffBase: r.DiffBase, GitHubRead: r.GitHubRead, ReadPaths: r.ReadPaths, MCPServers: r.MCPServers, Skills: r.Skills, CopilotConfig: r.CopilotConfig,
		StallAfterSeconds: r.StallAfterSeconds, MaxCredits: r.MaxCredits, MaxSteps: r.MaxSteps, CheckCommands: r.CheckCommands, EnvFile: r.EnvFile,
		AllowLocalhost: r.AllowLocalhost, SimulatorTests: r.SimulatorTests, ModelSettings: r.ModelSettings,
		ModelCheck: r.ModelCheck, Reviewer: r.Reviewer, ReviewerModelChecks: r.ReviewerModelChecks,
	}
}

func (r resolvedStart) newWorker(id, repository string, input StartInput) Worker {
	if input.restartOf != "" {
		r.Profile = cmp.Or(r.Profile, input.profileName)
		r.CommitConvention = cmp.Or(r.CommitConvention, input.commitConvention)
	}
	var keepsRunOpen string
	if input.KeepRunOpen {
		keepsRunOpen = workerLabel(input.RunLabel)
	}
	return Worker{
		RequiredCases: slices.Clone(r.RequiredCases), KeepsRunOpen: keepsRunOpen,
		ID: id, Repository: repository, Role: r.Role, Profile: r.Profile, Runtime: r.Runtime, RunBudget: input.RunBudget,
		Status: queued, StartupPending: true, LatestActivity: "Starting " + r.Runtime.Label(),
		WorkerIdentity: WorkerIdentity{Name: workerName(input.Name), Kind: r.Kind, RunLabel: workerLabel(input.RunLabel)},
		ModelSettings:  r.ModelSettings, StartPolicy: r.StartPolicy, StartAccess: r.StartAccess.Clone(),
		CommitConvention: r.CommitConvention, DiffBase: r.DiffBase, StallAfterSeconds: r.StallAfterSeconds,
		MaxCredits: r.MaxCredits, MaxSteps: clonePtr(r.MaxSteps),
	}
}

// Keep the interleaved legacy records flat, with the original field order.
// The contiguous policy, access and model groups travel as whole values.
func (w Worker) startSettings() startSettings {
	return startSettings{
		RequiredCases: w.RequiredCases, Profile: w.Profile, Runtime: w.Runtime.orDefault(), Role: w.Role, Kind: w.Kind, CommitConvention: w.CommitConvention,
		ModelSettings: w.ModelSettings, StartPolicy: w.StartPolicy, StartAccess: w.StartAccess,
		DiffBase: w.DiffBase, StallAfterSeconds: w.StallAfterSeconds, MaxCredits: w.MaxCredits, MaxSteps: w.MaxSteps,
	}
}

func (w Worker) startStatus() RequestWorkerStatus {
	r := w.startSettings()
	// A reviewer that never started must not show the writer's read paths.
	if w.ReviewOf != "" && (w.StartupPending || w.StartupFailed) {
		r.ReadPaths = nil
	}
	return RequestWorkerStatus{RequiredCases: r.RequiredCases,
		Profile: r.Profile, Runtime: r.Runtime, Role: r.Role, WorkerIdentity: w.displayIdentity(),
		ModelSettings: r.ModelSettings, StartPolicy: r.StartPolicy, StartAccess: r.StartAccess,
		DiffBase: r.DiffBase, StallAfterSeconds: r.StallAfterSeconds, MaxSteps: r.MaxSteps,
		Worktree: w.Worktree, WorktreeRemoved: w.WorktreeRemoved,
	}
}

func (r startSettings) receipt(workerID, requestID string) Receipt {
	receipt := Receipt{WorkerID: workerID, RequestID: requestID, Runtime: r.Runtime}
	if r.Runtime == RuntimeCodex {
		receipt.Model = r.Model
	}
	return receipt
}

func (r startSettings) descriptor() worker.Descriptor {
	access := r.StartAccess
	// A strict opener must compare the original grants against the paths
	// checked for this request. Ordinary backends only need ReadDirectories.
	if !access.ProjectOnly {
		access.ReadPaths, access.CheckCommands = nil, nil
	}
	if r.Role != writing {
		r.Commit, r.CommitConvention = "", ""
		access.EnvFile, access.AllowLocalhost, access.SimulatorTests = "", nil, false
	}
	descriptor := worker.Descriptor{
		Runtime: worker.Runtime(r.Runtime), Role: worker.Role(r.Role), CommitConvention: r.CommitConvention,
		ModelSettings: r.ModelSettings, StartPolicy: r.StartPolicy, StartAccess: access.Clone(),
	}
	if r.MaxCredits != nil {
		descriptor.MaxCredits = *r.MaxCredits
	}
	return descriptor
}

// restartInput carries the worker's recorded settings, including the profile
// name as provenance. Only a new start consults the current profile.
func (r startSettings) restartInput(change RestartInput, reviewer ReviewerOptions) (StartInput, error) {
	if change.Model == "" && change.Effort == nil && change.Runtime == "" {
		return StartInput{}, fmt.Errorf("%w: name a model, an effort or a runtime for the new worker", ErrRestartRefused)
	}

	access := r.StartAccess.Clone()
	start := StartInput{
		RequiredCases: slices.Clone(r.RequiredCases), ProjectOnly: access.ProjectOnly,
		Runtime: r.Runtime, Model: r.Model, Role: r.Role, AskApprovals: r.AskApprovals,
		Commit: r.Commit, ReadPaths: access.ReadPaths, GitHubRead: access.GitHubRead, CheckCommands: access.CheckCommands, MCPServers: access.MCPServers, Skills: access.Skills, CopilotConfig: access.CopilotConfig,
		EnvFile: &access.EnvFile, AllowLocalhost: access.AllowLocalhost,
		Reviewer: reviewer, NoReview: !reviewer.requested(), StallAfterSeconds: r.StallAfterSeconds,
		MaxCredits: clonePtr(r.MaxCredits), MaxSteps: clonePtr(r.MaxSteps),
		profileName: r.Profile, commitConvention: r.CommitConvention,
	}
	if r.NoQuestions {
		start.NoQuestions = &r.NoQuestions
	}
	if r.SimulatorTests {
		start.SimulatorTests = &r.SimulatorTests
	}
	if r.Effort != "" {
		start.Effort = &r.Effort
	}
	if r.DiffBase != nil {
		start.DiffBase = r.DiffBase.Ref
		start.DiffPaths = slices.Clone(r.DiffBase.Paths)
		start.DiffCommitFiles = r.DiffBase.CommitFiles
	}
	if r.Role != writing {
		start.Commit = ""
	}
	if change.Runtime != "" && change.Runtime.orDefault() != start.Runtime {
		if start.ProjectOnly {
			if change.Runtime == RuntimeCodex {
				return StartInput{}, fmt.Errorf("%w: %w", ErrRestartRefused, codex.ErrProjectOnly)
			}
			return StartInput{}, fmt.Errorf("%w: project_only cannot change runtime; start a new isolated worker", ErrRestartRefused)
		}
		// The same server name can select a different program in another
		// runtime. A new start is required to make that choice explicit.
		if (start.Runtime == RuntimeCopilot || change.Runtime == RuntimeCopilot) &&
			(start.MCPServers != nil || start.Skills != nil || start.CopilotConfig != "") {
			return StartInput{}, fmt.Errorf("%w: start a new worker to change runtime when a configuration or server selection is recorded", ErrRestartRefused)
		}
		// Another runtime knows other models and efforts.
		start.Runtime, start.Model, start.Effort, start.MaxCredits = change.Runtime, "", nil, nil
	}
	start.Model = cmp.Or(change.Model, start.Model)
	if change.Effort != nil {
		effort := *change.Effort
		start.Effort = &effort
	}
	return start, nil
}
