package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/githubread"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// WorkerStartOptions are the inputs a launch preview can resolve before
// creating a worker.
type WorkerStartOptions struct {
	ProjectOnly  bool              `json:"project_only,omitempty" jsonschema:"Require verified project access before the task. Only measured Copilot CLI on macOS, with isolated configuration and explicitly listed read paths. No approvals, external MCP, user imports, reviews or host checks."`
	Profile      string            `json:"profile,omitempty" jsonschema:"User-local worker profile name"`
	Runtime      Runtime           `json:"runtime,omitempty" jsonschema:"Worker runtime: codex, opencode, claude-code or copilot"`
	Role         string            `json:"role,omitempty" jsonschema:"Worker role: read-only or writing"`
	Kind         string            `json:"kind,omitempty" jsonschema:"Descriptive worker kind"`
	Model        string            `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version"`
	Effort       *string           `json:"effort,omitempty" jsonschema:"Reasoning effort where supported"`
	AskApprovals bool              `json:"ask_approvals,omitempty" jsonschema:"Let a writing worker ask for approvals"`
	NoQuestions  *bool             `json:"no_questions,omitempty" jsonschema:"Tell the worker to proceed on its own and state assumptions in its reply"`
	Repository   string            `json:"repository,omitempty" jsonschema:"Git repository to resolve base against; required with base"`
	Base         string            `json:"base,omitempty" jsonschema:"Git ref a writing worker's worktree starts from; the preview shows its commit"`
	DiffBase     string            `json:"diff_base,omitempty" jsonschema:"Git ref a read-only worker reviews the checkout against; needs repository, and the preview shows the commits it resolves to. Includes staged, unstaged and untracked files (not ignored ones); the capture holds at most 8 MiB, past that the diff is incomplete and the note names the largest paths"`
	DiffPaths    []string          `json:"diff_paths,omitzero" jsonschema:"Git pathspecs that narrow the diff of diff_base, tracked and untracked files alike: patterns such as *.py include, :(exclude)data or :!data exclude. Only with diff_base; the preview and the result show the filter"`
	Commit       worker.CommitMode `json:"commit,omitempty" jsonschema:"Writing workers only: auto (default) or never; the preview shows the resolved value"`
	GitHubRead   []string          `json:"github_read,omitzero" jsonschema:"GitHub repositories (OWNER/REPO) the worker may read through the service. An explicit list replaces a profile setting. An empty list disables the tool."`
	ReadPaths    []string          `json:"read_paths,omitzero" jsonschema:"Absolute directories outside the repository the worker may read but never write; overrides a profile's read paths, an empty list starts without them. External links must resolve outside home or into another named read path and pass the location rules. The preview shows the resolved paths, or names the path and the rule that refuses it. Codex workers gain nothing: their sandbox already reads every file"`

	DiffCommitFiles bool `json:"diff_commit_files,omitempty" jsonschema:"Only with diff_base. List changed paths under each commit in commits.txt, narrowed by diff_paths. The 1 MiB log limit includes the paths."`

	MCPServers    []string `json:"mcp_servers,omitzero" jsonschema:"Names of MCP servers to select for a supported runtime. Replaces a profile's selection; an empty list disables all MCP servers. The names are checked against the effective Codex configuration at start and again when the thread opens."`
	Skills        []string `json:"skills,omitzero" jsonschema:"Names of skills to import when the selected runtime supports skill imports. An explicit list replaces the profile's list."`
	CopilotConfig string   `json:"copilot_config,omitempty" jsonschema:"Configuration import mode for runtimes that support it: isolated (default) or user. User mode excludes a server or skill selection."`

	StallAfterSeconds *int `json:"stall_after_seconds,omitempty" jsonschema:"Seconds the runtime may stay silent, with no command running and nothing waiting for the user, before the request is shown as stalled; 0 turns stalls off. Default: the service limit, 10 minutes or BETTER_ORCHESTRATOR_STALL_LIMIT"`
	MaxCredits        *int `json:"max_credits,omitempty" jsonschema:"Copilot CLI only: soft AI credit cap per session, minimum 30. The final model call may overshoot. The model sees its budget and may cut its task short."`
	MaxSteps          *int `json:"max_steps,omitempty" jsonschema:"Read-only workers only: after this many steps (tool calls) of a request, the service asks the worker once, through send now, to answer with its result so far; where the runtime cannot take a message mid-turn it records a notice instead. Nothing is canceled. At least 1; without it there is no limit. The request's step_limit shows what happened"`

	RequiredCases []RequiredCase `json:"required_cases,omitzero" jsonschema:"Writing workers only. Fixed independent stdout checks set before start and repeated on every completed turn and joint tree. At most eight commands including check_commands."`
	CheckCommands []string       `json:"check_commands,omitzero" jsonschema:"Writing workers only: shell commands run in the host sandbox after each request completes and before any review; overrides a profile's check commands, an empty list starts without them"`

	EnvFile        *string `json:"env_file,omitempty" jsonschema:"Writing workers only: absolute path of an env file for the commands the service runs itself; overrides a profile's env file, an empty string starts without it. The preview shows it resolved, or names the path and the rule that refuses it"`
	AllowLocalhost []int   `json:"allow_localhost,omitzero" jsonschema:"Writing workers only: TCP ports on localhost (1 to 65535) the commands the service runs itself may connect to; overrides a profile's ports, an empty list starts without them"`

	SimulatorTests *bool `json:"simulator_tests,omitempty" jsonschema:"Codex writing workers only: offer a tool through which the service runs the simulator tests .better-orchestrator/simulator-tests in the base commit lists; overrides a profile's setting, false starts without it"`

	// commitConvention is the profile's, resolved by withProfile; it is not a
	// start option.
	commitConvention string

	Reviewer ReviewerOptions `json:"reviewer,omitzero"`
	NoReview bool            `json:"no_review,omitempty" jsonschema:"Start without the profile's review"`
}

type WorkerStartPreview struct {
	ProjectOnly  bool                `json:"project_only,omitempty"`
	AccessReport *WorkerAccessReport `json:"access_report,omitempty"`
	Profile      string              `json:"profile,omitempty"`
	Runtime      Runtime             `json:"runtime"`
	Role         string              `json:"role"`
	Kind         string              `json:"kind,omitempty"`
	AskApprovals bool                `json:"ask_approvals"`
	NoQuestions  bool                `json:"no_questions,omitempty"`
	// Commit is a writing worker's resolved commit option, auto or never.
	Commit worker.CommitMode `json:"commit,omitempty"`
	// CommitConvention is the profile's commit message convention, shown for
	// a writer that commits (commit: auto).
	CommitConvention string `json:"commit_convention,omitempty"`
	BaseRef          string `json:"base_ref,omitempty"`
	BaseCommit       string `json:"base_commit,omitempty"`
	// DiffBase shows the commits a read-only worker's diff snapshot compares.
	DiffBase   *DiffBase `json:"diff_base,omitempty"`
	GitHubRead []string  `json:"github_read,omitempty"`
	// ReadPaths are the resolved directories outside the repository the
	// worker may read.
	ReadPaths     []string `json:"read_paths,omitempty"`
	MCPServers    []string `json:"mcp_servers,omitzero"`
	Skills        []string `json:"skills,omitzero"`
	CopilotConfig string   `json:"copilot_config,omitempty"`
	// StallAfterSeconds is the worker's own stall limit; without it the
	// service's applies.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
	MaxCredits        *int `json:"max_credits,omitempty"`
	// MaxSteps is the read-only worker's step limit.
	MaxSteps      *int           `json:"max_steps,omitempty"`
	RequiredCases []RequiredCase `json:"required_cases,omitzero"`
	// CheckCommands are the check commands the worker would start with.
	CheckCommands []string `json:"check_commands,omitempty"`
	// EnvFile is the resolved env file and AllowLocalhost the localhost
	// ports the worker would start with.
	EnvFile        string `json:"env_file,omitempty"`
	AllowLocalhost []int  `json:"allow_localhost,omitempty"`
	// SimulatorTests says whether the Codex writer would get the simulator
	// test tool.
	SimulatorTests bool `json:"simulator_tests,omitempty"`
	codex.ModelSettings
	// ModelCheck is "at start" for an OpenCode worker with a model or effort:
	// the preview opens no runtime, so OpenCode checks them when the worker
	// starts. Settings the preview checked carry no such note.
	ModelCheck string `json:"model_check,omitempty"`

	Reviewer ReviewerOptions `json:"reviewer,omitzero"`
	// ReviewerModelChecks lists the OpenCode reviewers and the verifier with a
	// model or effort whose settings OpenCode checks only at start.
	ReviewerModelChecks []ReviewerModelCheck `json:"reviewer_model_checks,omitempty"`
}

// ModelCheckAtStart is the note of a setting the preview could not check.
const ModelCheckAtStart = "at start"

// ReviewerModelCheck names a reviewer or verifier setting that is checked at
// start: "reviewer" for the single reviewer, "reviewers[i]" for a panel member
// and "verifier".
type ReviewerModelCheck struct {
	Setting    string `json:"setting"`
	ModelCheck string `json:"model_check"`
}

func (s *Service) reviewerModelChecksAtStart(options ReviewerOptions) []ReviewerModelCheck {
	var checks []ReviewerModelCheck
	for i, reviewer := range options.panel() {
		if !s.needsReviewerModelLookup(reviewer) {
			continue
		}
		setting := "reviewer"
		if options.Reviewers != nil {
			setting = fmt.Sprintf("reviewers[%d]", i)
		}
		checks = append(checks, ReviewerModelCheck{Setting: setting, ModelCheck: ModelCheckAtStart})
	}
	if options.Verifier != nil && s.needsReviewerModelLookup(options.Verifier.reviewerSpec()) {
		checks = append(checks, ReviewerModelCheck{Setting: "verifier", ModelCheck: ModelCheckAtStart})
	}
	return checks
}

// askedStart preserves the caller's presence information through profile
// merge and replay. Preview and start have distinct wire descriptions.
type askedStart WorkerStartOptions

// startSettings are the resolved options that live on a worker. The request
// owns its review, and a writer's Worktree records its actual base.
type startSettings struct {
	Profile          string
	Runtime          Runtime
	Role             string
	Kind             string
	CommitConvention string
	worker.StartPolicy
	worker.StartAccess
	RequiredCases []RequiredCase
	worker.ModelSettings
	DiffBase          *DiffBase
	StallAfterSeconds *int
	MaxCredits        *int
	MaxSteps          *int
}

type resolvedStart struct {
	startSettings
	base                worktreeBase
	baseRef             string
	Reviewer            ReviewerOptions
	ModelCheck          string
	ReviewerModelChecks []ReviewerModelCheck
}

// prepareStart forms the legacy replay key. A profiled retry must compare
// before looking up a profile that might have been edited or removed.
func (s *Service) prepareStart(asked askedStart, input StartInput, target string) (submission, *resolvedStart, error) {
	key := asked.submission(input, target)
	if asked.Profile != "" {
		return key, nil, nil
	}

	launch, err := s.resolveWorkerStart(asked)
	if err != nil {
		return submission{}, nil, err
	}
	key.Role, key.Runtime = launch.Role, launch.Runtime
	if !launch.NoQuestions {
		key.NoQuestions = nil
	}
	if !launch.SimulatorTests {
		key.SimulatorTests = nil
	}
	return key, &launch, nil
}

// PreviewWorkerStart resolves the start settings and reports what a start
// would refuse, including a runtime that is not signed in.
func (s *Service) PreviewWorkerStart(options WorkerStartOptions) (WorkerStartPreview, error) {
	launch, err := s.resolveStart(askedStart(options), nil)
	if err != nil {
		return launch.preview(), err
	}
	if err := s.checkStartRuntime(s.context, launch, options.Repository); err != nil {
		return WorkerStartPreview{}, err
	}
	if err := s.resolveLaunchModels(s.context, &launch); err != nil {
		return WorkerStartPreview{}, err
	}
	return launch.preview(), nil
}

// resolveStart is shared by preview and admission after a replay miss. An
// unprofiled admission already validated its options when it formed the key.
func (s *Service) resolveStart(options askedStart, prepared *resolvedStart) (resolvedStart, error) {
	if options.Profile != "" {
		profile, err := s.WorkerProfile(options.Profile)
		if err != nil {
			return resolvedStart{}, err
		}
		if options.ProjectOnly && options.ReadPaths == nil && len(profile.ReadPaths) > 0 {
			return resolvedStart{}, errors.New("project_only requires explicit read_paths: repeat the intended directories or pass an empty list to clear the profile")
		}
		options = options.withProfile(profile)
	}

	var launch resolvedStart
	var err error
	if prepared == nil {
		launch, err = s.resolveWorkerStart(options)
	} else {
		launch = *prepared
	}
	if err == nil && options.Base != "" {
		err = resolveStartBase(&launch, options)
	}
	if err == nil && options.DiffBase != "" {
		err = resolveStartDiffBase(&launch, options)
	}
	if err == nil {
		launch.ReadPaths, err = s.resolveReadPaths(options.ReadPaths, options.Repository)
		if err == nil && options.ProjectOnly {
			for _, path := range options.ReadPaths {
				resolved, resolveErr := filepath.EvalSymlinks(path)
				if resolveErr != nil || resolved != filepath.Clean(path) || !slices.Contains(launch.ReadPaths, resolved) {
					err = fmt.Errorf("project_only: name the canonical read directory directly instead of %q", path)
					break
				}
			}
		}
	}
	if err == nil {
		launch.EnvFile, err = s.resolveEnvFile(options.EnvFile)
	}
	if err != nil && options.Profile != "" {
		return resolvedStart{}, fmt.Errorf("start with worker profile %q: %w; adjust the start options or edit the profile", options.Profile, err)
	}
	return launch, err
}

func (options askedStart) withProfile(profile WorkerProfile) askedStart {
	if options.Runtime == "" {
		options.Runtime = profile.Runtime
	}
	if options.Role == "" {
		options.Role = profile.Role
	}
	if options.Kind == "" {
		options.Kind = profile.Kind
	}
	if options.Model == "" {
		options.Model = profile.Model
	}
	if options.Effort == nil && profile.Effort != "" {
		options.Effort = &profile.Effort
	}
	// The profile's commit settings are writer settings: a start that
	// overrides the profile's role with read-only keeps working without them.
	if options.Role == writing {
		if options.Commit == "" {
			options.Commit = profile.Commit
		}
		options.commitConvention = collapseWhitespace(profile.CommitConvention)
		if options.CheckCommands == nil {
			options.CheckCommands = profile.CheckCommands
		}
		if options.EnvFile == nil && profile.EnvFile != "" {
			envFile := profile.EnvFile
			options.EnvFile = &envFile
		}
		if options.AllowLocalhost == nil {
			options.AllowLocalhost = profile.AllowLocalhost
		}
	}
	if options.GitHubRead == nil {
		options.GitHubRead = profile.GitHubRead
	}
	if options.ReadPaths == nil {
		options.ReadPaths = profile.ReadPaths
	}
	if options.MCPServers == nil {
		options.MCPServers = profile.MCPServers
	}
	// Like the credit cap, they mean nothing to the runtime an explicit
	// --runtime chose over the profile's.
	if options.Runtime == RuntimeCopilot {
		if options.Skills == nil {
			options.Skills = profile.Skills
		}
		if options.CopilotConfig == "" {
			options.CopilotConfig = profile.CopilotConfig
		}
	}
	if options.StallAfterSeconds == nil && profile.StallAfterSeconds != nil {
		seconds := *profile.StallAfterSeconds
		options.StallAfterSeconds = &seconds
	}
	if options.MaxCredits == nil && options.Runtime == RuntimeCopilot {
		options.MaxCredits = clonePtr(profile.MaxCredits)
	}
	if options.NoQuestions == nil && profile.NoQuestions {
		options.NoQuestions = &profile.NoQuestions
	}
	if options.SimulatorTests == nil && profile.SimulatorTests {
		options.SimulatorTests = &profile.SimulatorTests
	}
	if !options.NoReview {
		options.Reviewer = options.Reviewer.withDefaults(profile.Reviewer)
	}

	return options
}

func resolveStartBase(launch *resolvedStart, options askedStart) error {
	if strings.TrimSpace(options.Repository) == "" {
		return errors.New("repository is required to resolve base")
	}
	repository, err := filepath.Abs(options.Repository)
	if err != nil {
		return err
	}

	base, err := resolveWorktreeBase(context.Background(), repository, options.Base)
	if err != nil {
		return err
	}
	launch.baseRef, launch.base = options.Base, base

	return nil
}

func resolveStartDiffBase(launch *resolvedStart, options askedStart) error {
	if strings.TrimSpace(options.Repository) == "" {
		return errors.New("repository is required to resolve diff_base")
	}
	repository, err := filepath.Abs(options.Repository)
	if err != nil {
		return err
	}

	diff, err := resolveDiffBase(context.Background(), repository, options.DiffBase)
	if err != nil {
		return err
	}
	diff.Paths = slices.Clone(options.DiffPaths)
	diff.CommitFiles = options.DiffCommitFiles
	launch.DiffBase = diff

	return nil
}

func (s *Service) resolveWorkerStart(options askedStart) (resolvedStart, error) {
	if options.NoReview && (options.Reviewer.requested() || options.Reviewer.VerifyFindings != nil) {
		return resolvedStart{}, errNoReviewWithReviewer
	}

	role := options.Role
	if role == "" {
		role = readOnly
	}
	if role != readOnly && role != writing {
		return resolvedStart{}, fmt.Errorf("unsupported worker role %q: use read-only or writing", role)
	}
	runtime := options.Runtime.orDefault()
	if options.ProjectOnly {
		if options.RequiredCases != nil {
			return resolvedStart{}, errors.New("project_only does not permit required_cases host checks")
		}
		if err := options.checkProjectAccess(runtime); err != nil {
			return resolvedStart{}, err
		}
		options.CopilotConfig = "isolated"
	}
	if err := s.checkStartApprovals(runtime, role, options.AskApprovals); err != nil {
		return resolvedStart{}, err
	}
	if err := validateMaxCredits(runtime, options.MaxCredits); err != nil {
		return resolvedStart{}, err
	}
	var restrictions worker.StartRestrictions
	if restricted, ok := s.backends.Registered(worker.Runtime(runtime)).(worker.StartRestrictor); ok {
		restrictions = restricted.StartRestrictions(worker.Role(role))
	}
	if options.Base != "" && role != writing {
		return resolvedStart{}, errors.New("base applies only to writing workers; a read-only worker reviews a change with diff_base")
	}
	if options.DiffBase != "" && role != readOnly {
		return resolvedStart{}, errors.New("diff_base applies only to read-only workers; base chooses where a writing worker's worktree starts")
	}
	if options.DiffCommitFiles && options.DiffBase == "" {
		return resolvedStart{}, errors.New("diff_commit_files requires diff_base")
	}
	if err := validateDiffPaths(options.DiffBase, options.DiffPaths); err != nil {
		return resolvedStart{}, err
	}
	if err := validateCommit(options.Commit); err != nil {
		return resolvedStart{}, err
	}
	if options.Commit != "" && role != writing {
		return resolvedStart{}, errors.New("commit applies only to writing workers; a read-only worker never commits")
	}
	if err := s.validateReviewers(options.Reviewer, role); err != nil {
		return resolvedStart{}, err
	}
	checks, err := normalizeCheckCommands(options.CheckCommands)
	if err != nil {
		return resolvedStart{}, err
	}
	if err := validateRequiredCases(options.RequiredCases, len(checks)); err != nil {
		return resolvedStart{}, err
	}
	if (len(checks) > 0 || options.RequiredCases != nil) && role != writing {
		return resolvedStart{}, errors.New("check applies only to writing workers; a read-only worker never runs a check")
	}
	ports, err := normalizeLocalhostPorts(options.AllowLocalhost)
	if err != nil {
		return resolvedStart{}, err
	}
	envFile := ""
	if options.EnvFile != nil {
		envFile = *options.EnvFile
	}
	simulatorTests := options.SimulatorTests != nil && *options.SimulatorTests
	if err := s.checkWriterOnlyOptions(role == writing, options.Runtime, envFile, ports, simulatorTests); err != nil {
		return resolvedStart{}, err
	}
	if options.StallAfterSeconds != nil {
		if err := ValidateStallSeconds(*options.StallAfterSeconds); err != nil {
			return resolvedStart{}, err
		}
	}
	if err := validateMaxSteps(role, options.MaxSteps); err != nil {
		return resolvedStart{}, err
	}

	if err := githubread.Validate(options.GitHubRead); err != nil {
		return resolvedStart{}, err
	}
	if len(options.GitHubRead) > 0 && restrictions.GitHubRead != nil {
		return resolvedStart{}, restrictions.GitHubRead
	}
	if options.MCPServers != nil {
		if err := s.checkMCPServerSelection(runtime, worker.Role(role)); err != nil {
			return resolvedStart{}, err
		}
	}
	if options.Skills != nil || options.CopilotConfig != "" {
		if runtime != RuntimeCopilot {
			return resolvedStart{}, fmt.Errorf("skills and copilot_config are unavailable for %s", runtime)
		}
		if err := copilot.CheckConfigurationOptions(worker.StartAccess{
			MCPServers: options.MCPServers, Skills: options.Skills, CopilotConfig: options.CopilotConfig,
		}); err != nil {
			return resolvedStart{}, err
		}
	}
	settings, err := s.startModelSettings(runtime, options.Model, options.Effort)
	if err != nil {
		return resolvedStart{}, err
	}

	launch := resolvedStart{
		Reviewer: options.Reviewer,
		startSettings: startSettings{
			RequiredCases: slices.Clone(options.RequiredCases), Profile: options.Profile, Runtime: runtime, Role: role, Kind: workerLabel(options.Kind), ModelSettings: settings,
			StartPolicy: worker.StartPolicy{
				AskApprovals: role == writing && options.AskApprovals,
				NoQuestions:  options.NoQuestions != nil && *options.NoQuestions,
			},
			StartAccess: worker.StartAccess{
				ProjectOnly:   options.ProjectOnly,
				CheckCommands: checks, GitHubRead: options.GitHubRead, AllowLocalhost: ports, SimulatorTests: simulatorTests,
				MCPServers: options.MCPServers, Skills: options.Skills, CopilotConfig: options.CopilotConfig,
			},
			StallAfterSeconds: options.StallAfterSeconds,
			MaxCredits:        clonePtr(options.MaxCredits),
			MaxSteps:          clonePtr(options.MaxSteps),
		},
	}
	if role == writing {
		launch.Commit = options.Commit
		if launch.Commit == "" {
			launch.Commit = worker.CommitAuto
		}
		if launch.Commit == worker.CommitAuto {
			launch.CommitConvention = options.commitConvention
		}
	}
	if s.needsReviewerModelLookup(ReviewerSpec{Runtime: runtime, Model: settings.Model, Effort: settings.Effort}) {
		launch.ModelCheck = ModelCheckAtStart
	}
	if options.Reviewer.requested() {
		launch.ReviewerModelChecks = s.reviewerModelChecksAtStart(options.Reviewer)
	}
	return launch, nil
}

// validateCommit accepts the values of the commit option; empty means auto.
func validateCommit(commit worker.CommitMode) error {
	if !commit.Valid() {
		return fmt.Errorf("unsupported commit value %q: use auto or never", commit)
	}

	return nil
}

func (s *Service) startModelSettings(runtime Runtime, model string, effort *string) (codex.ModelSettings, error) {
	backend, err := s.backendFor(runtime)
	if err != nil {
		return codex.ModelSettings{}, err
	}
	if validator, ok := backend.(worker.StartModelValidator); ok {
		if err := validator.ValidateStartModel(model, effort); err != nil {
			return codex.ModelSettings{}, s.withFamilyModels(s.context, runtime, model, err)
		}
	}
	settings := codex.ModelSettings{Model: model}
	if effort != nil {
		settings.Effort = *effort
	}
	return settings, nil
}

// Match the submitted path first so a retry works even after the checkout moves.
func (original submission) matches(input submission) bool {
	original.ResolvedReviewer = nil
	original.ResolvedAccess = nil
	if reflect.DeepEqual(original, input) {
		return true
	}
	if !filepath.IsAbs(original.Target) || !filepath.IsAbs(input.Target) {
		return false
	}

	target := input.Target
	input.Target = original.Target
	if !reflect.DeepEqual(original, input) {
		return false
	}

	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return false
	}
	if resolved == original.Target {
		return true
	}

	previous, err := filepath.EvalSymlinks(original.Target)
	return err == nil && resolved == previous
}
