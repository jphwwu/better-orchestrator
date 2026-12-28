package core

import "slices"

type startHint uint8

const (
	noStartHint startHint = iota + 1
	updateStartHint
)

type followUpOptions struct {
	profile      WorkerProfile
	worker       startSettings
	modelApplies bool
}

type profileComparison struct {
	differs func(followUpOptions) bool
	reason  string
}

func compareProfile(differs func(followUpOptions) bool) profileComparison {
	return profileComparison{differs: differs}
}

func skipProfileComparison(reason string) profileComparison {
	return profileComparison{reason: reason}
}

type startStatusDecision struct {
	// key names the existing request status field used for both outcomes.
	key    string
	reason string
}

func startStatusField(key string) startStatusDecision { return startStatusDecision{key: key} }
func omitStartStatus(reason string) startStatusDecision {
	return startStatusDecision{reason: reason}
}

type startOptionDecision struct {
	key      string
	hint     startHint
	mismatch profileComparison
	status   startStatusDecision
}

// Keep the order of the existing ignored_profile_fields names. New mismatch
// checks follow them, so adding a check does not reorder an existing receipt.
var startOptionDecisions = []startOptionDecision{
	{"required_cases", updateStartHint, skipProfileComparison("required cases are fixed at start only"), startStatusField("required_cases")},
	{"run_budget", updateStartHint, skipProfileComparison("a run budget is set on explicit starts only"), omitStartStatus("the owner sees the run budget position with the run totals in list")},
	{"project_only", updateStartHint, skipProfileComparison("a project restriction is requested at start only"), startStatusField("project_only")},
	{"runtime", noStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.Runtime != "" && o.profile.Runtime != o.worker.Runtime
	}), startStatusField("runtime")},
	{"role", noStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.Role != "" && o.profile.Role != o.worker.Role
	}), startStatusField("role")},
	{"kind", noStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.Kind != "" && o.profile.Kind != o.worker.Kind
	}), startStatusField("kind")},
	{"no_questions", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.NoQuestions && !o.worker.NoQuestions
	}), startStatusField("no_questions")},
	{"github_read", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return len(o.profile.GitHubRead) > 0 && !slices.Equal(o.profile.GitHubRead, o.worker.GitHubRead)
	}), startStatusField("github_read")},
	{"simulator_tests", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.SimulatorTests && !o.worker.SimulatorTests
	}), startStatusField("simulator_tests")},
	{"model", noStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.Model != "" && !o.modelApplies
	}), startStatusField("model")},
	{"effort", noStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.Effort != "" && !o.modelApplies
	}), startStatusField("effort")},
	{"read_paths", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return len(o.profile.ReadPaths) > 0 && !slices.Equal(o.profile.ReadPaths, o.worker.ReadPaths)
	}), startStatusField("read_paths")},
	{"check_commands", updateStartHint, compareProfile(func(o followUpOptions) bool {
		checks, _ := normalizeCheckCommands(o.profile.CheckCommands) // The loaded profile was validated.
		return len(checks) > 0 && !slices.Equal(checks, o.worker.CheckCommands)
	}), startStatusField("check_commands")},
	{"env_file", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.EnvFile != "" && o.profile.EnvFile != o.worker.EnvFile
	}), startStatusField("env_file")},
	{"allow_localhost", updateStartHint, compareProfile(func(o followUpOptions) bool {
		ports, _ := normalizeLocalhostPorts(o.profile.AllowLocalhost) // The loaded profile was validated.
		return len(ports) > 0 && !slices.Equal(ports, o.worker.AllowLocalhost)
	}), startStatusField("allow_localhost")},
	{"mcp_servers", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.MCPServers != nil && (o.worker.MCPServers == nil || !slices.Equal(o.profile.MCPServers, o.worker.MCPServers))
	}), startStatusField("mcp_servers")},
	{"skills", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.Skills != nil && (o.worker.Skills == nil || !slices.Equal(o.profile.Skills, o.worker.Skills))
	}), startStatusField("skills")},
	{"copilot_config", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.CopilotConfig != "" && o.profile.CopilotConfig != o.worker.CopilotConfig
	}), startStatusField("copilot_config")},
	{"profile", noStartHint, skipProfileComparison("selects defaults for this request"), startStatusField("profile")},
	{"repository", noStartHint, skipProfileComparison("a profile has no source checkout"), omitStartStatus("the worker list shows the source checkout")},
	{"ask_approvals", noStartHint, skipProfileComparison("a profile has no approval default"), startStatusField("ask_approvals")},
	{"base", noStartHint, skipProfileComparison("a profile has no Git base"), startStatusField("worktree")},
	{"diff_base", noStartHint, skipProfileComparison("a profile has no diff base"), startStatusField("diff_base")},
	{"diff_commit_files", updateStartHint, skipProfileComparison("a profile has no diff base"), startStatusField("diff_base")},
	{"diff_paths", noStartHint, skipProfileComparison("a profile has no diff base"), startStatusField("diff_base")},
	{"commit", noStartHint, skipProfileComparison("retain follow-up receipts for the writer's recorded commit policy"), startStatusField("commit")},
	{"commit_convention", noStartHint, skipProfileComparison("retain follow-up receipts for the writer's recorded convention"), omitStartStatus("the worker list and preview show the convention")},
	{"stall_after_seconds", updateStartHint, skipProfileComparison("the worker keeps its override or follows the service's limit"), startStatusField("stall_after_seconds")},
	{"max_credits", updateStartHint, compareProfile(func(o followUpOptions) bool {
		return o.profile.MaxCredits != nil && (o.worker.MaxCredits == nil || *o.profile.MaxCredits != *o.worker.MaxCredits)
	}), startStatusField("credit_cap")},
	{"reviewer", noStartHint, skipProfileComparison("the profile's review can apply to this request"), startStatusField("reviewer")},
	{"no_review", noStartHint, skipProfileComparison("controls review for this request"), omitStartStatus("the request shows the resulting review settings")},
	{"max_steps", updateStartHint, skipProfileComparison("a step limit is requested at start only"), startStatusField("max_steps")},
	{"keep_run_open", updateStartHint, skipProfileComparison("a run is kept open on explicit starts only"), omitStartStatus("the worker list shows the run the worker keeps open")},
}

// StartOptionNeedsServiceUpdate reports whether an unknown-field refusal for
// this key indicates that the shared service predates the start option.
func StartOptionNeedsServiceUpdate(key string) bool {
	for _, option := range startOptionDecisions {
		if option.key == key {
			return option.hint == updateStartHint
		}
	}
	return false
}

func (s *Service) ignoredFollowUpFields(profile WorkerProfile, w Worker) []string {
	options := followUpOptions{profile: profile, worker: w.startSettings(), modelApplies: s.profileModelSettingsApply(profile, w)}
	var ignored []string
	for _, option := range startOptionDecisions {
		if compare := option.mismatch.differs; compare != nil && compare(options) {
			ignored = append(ignored, option.key)
		}
	}
	return ignored
}
