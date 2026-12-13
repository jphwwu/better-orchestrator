package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/githubread"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// WorkerStartOptions are the inputs a launch preview can resolve without a
// checkout, a task or an open runtime.
type WorkerStartOptions struct {
	Profile      string            `json:"profile,omitempty" jsonschema:"User-local worker profile name"`
	Runtime      Runtime           `json:"runtime,omitempty" jsonschema:"Worker runtime: codex, opencode or claude-code"`
	Role         string            `json:"role,omitempty" jsonschema:"Worker role: read-only or writing"`
	Kind         string            `json:"kind,omitempty" jsonschema:"Descriptive worker kind"`
	Model        string            `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version"`
	Effort       *string           `json:"effort,omitempty" jsonschema:"Reasoning effort where supported"`
	AskApprovals bool              `json:"ask_approvals,omitempty" jsonschema:"Let a writing worker ask for approvals"`
	NoQuestions  *bool             `json:"no_questions,omitempty" jsonschema:"Tell the worker to proceed on its own and state assumptions in its reply"`
	Repository   string            `json:"repository,omitempty" jsonschema:"Git repository to resolve base against; required with base"`
	Base         string            `json:"base,omitempty" jsonschema:"Git ref a writing worker's worktree starts from; the preview shows its commit"`
	DiffBase     string            `json:"diff_base,omitempty" jsonschema:"Git ref a read-only worker reviews the checkout against; needs repository, and the preview shows the commits it resolves to"`
	Commit       worker.CommitMode `json:"commit,omitempty" jsonschema:"Writing workers only: auto (default) or never; the preview shows the resolved value"`
	GitHubRead   []string          `json:"github_read,omitzero" jsonschema:"GitHub repositories (OWNER/REPO) the worker may read through the service. An explicit list replaces a profile setting. An empty list disables the tool."`
	ReadPaths    []string          `json:"read_paths,omitzero" jsonschema:"Absolute directories outside the repository the worker may read but never write; overrides a profile's read paths, an empty list starts without them. External links must resolve outside home or into another named read path and pass the location rules. The preview shows the resolved paths, or names the path and the rule that refuses it. Codex workers gain nothing: their sandbox already reads every file"`

	StallAfterSeconds *int `json:"stall_after_seconds,omitempty" jsonschema:"Seconds the runtime may stay silent, with no command running and nothing waiting for the user, before the request is shown as stalled; 0 turns stalls off. Default: the service limit, 10 minutes or BETTER_ORCHESTRATOR_STALL_LIMIT"`

	CheckCommands []string `json:"check_commands,omitzero" jsonschema:"Writing workers only: shell commands run in the host sandbox after each request completes and before any review; overrides a profile's check commands, an empty list starts without them"`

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
	Profile      string  `json:"profile,omitempty"`
	Runtime      Runtime `json:"runtime"`
	Role         string  `json:"role"`
	Kind         string  `json:"kind,omitempty"`
	AskApprovals bool    `json:"ask_approvals"`
	NoQuestions  bool    `json:"no_questions,omitempty"`
	// Commit is a writing worker's resolved commit option, auto or never.
	Commit worker.CommitMode `json:"commit,omitempty"`
	// CommitConvention is the profile's commit message convention, shown for
	// a writer that commits (commit: auto).
	CommitConvention string `json:"commit_convention,omitempty"`
	BaseRef          string `json:"base_ref,omitempty"`
	BaseCommit       string `json:"base_commit,omitempty"`
	// base is what the worktree records: the full ref the base names, or no
	// ref when it names a bare commit.
	base worktreeBase
	// DiffBase shows the commits a read-only worker's diff snapshot compares.
	DiffBase   *DiffBase `json:"diff_base,omitempty"`
	GitHubRead []string  `json:"github_read,omitempty"`
	// ReadPaths are the resolved directories outside the repository the
	// worker may read.
	ReadPaths []string `json:"read_paths,omitempty"`
	// StallAfterSeconds is the worker's own stall limit; without it the
	// service's applies.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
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

func (input StartInput) Options() WorkerStartOptions {
	return WorkerStartOptions{
		Reviewer: input.Reviewer, NoReview: input.NoReview, Profile: input.Profile, Runtime: input.Runtime, Role: input.Role, Kind: input.Kind,
		Model: input.Model, Effort: input.Effort, AskApprovals: input.AskApprovals, NoQuestions: input.NoQuestions, Base: input.Base, DiffBase: input.DiffBase, Commit: input.Commit, Repository: input.Repository,
		ReadPaths: input.ReadPaths, GitHubRead: input.GitHubRead, StallAfterSeconds: input.StallAfterSeconds, CheckCommands: input.CheckCommands,
		EnvFile: input.EnvFile, AllowLocalhost: input.AllowLocalhost, SimulatorTests: input.SimulatorTests,
	}
}

// PreviewWorkerStart resolves the start settings and reports what a start
// would refuse, including a runtime that is not signed in.
func (s *Service) PreviewWorkerStart(options WorkerStartOptions) (WorkerStartPreview, error) {
	preview, err := s.previewWorkerStart(options, true)
	if err != nil {
		return preview, err
	}
	if err := s.checkSignedIn(s.context, preview); err != nil {
		return WorkerStartPreview{}, err
	}
	if err := s.resolveLaunchModels(s.context, &preview); err != nil {
		return WorkerStartPreview{}, err
	}

	return preview, nil
}

// previewWorkerStart resolves the start settings. resolveBase false skips the
// Git lookup of the base and diff_base refs, so Start can replay a retried submission before
// it depends on a ref that may be gone.
func (s *Service) previewWorkerStart(options WorkerStartOptions, resolveBase bool) (WorkerStartPreview, error) {
	if options.Profile != "" {
		profile, err := s.WorkerProfile(options.Profile)
		if err != nil {
			return WorkerStartPreview{}, err
		}

		options = options.withProfile(profile)
	}

	preview, err := s.resolveWorkerStart(options)
	if err == nil && resolveBase && options.Base != "" {
		err = resolvePreviewBase(&preview, options)
	}
	if err == nil && resolveBase && options.DiffBase != "" {
		err = resolvePreviewDiffBase(&preview, options)
	}
	if err == nil && resolveBase {
		preview.ReadPaths, err = s.resolveReadPaths(options.ReadPaths, options.Repository)
	}
	if err == nil && resolveBase {
		preview.EnvFile, err = s.resolveEnvFile(options.EnvFile)
	}
	if err != nil && options.Profile != "" {
		return WorkerStartPreview{}, fmt.Errorf("start with worker profile %q: %w; adjust the start options or edit the profile", options.Profile, err)
	}

	return preview, err
}

func (options WorkerStartOptions) withProfile(profile WorkerProfile) WorkerStartOptions {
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
	if options.StallAfterSeconds == nil && profile.StallAfterSeconds != nil {
		seconds := *profile.StallAfterSeconds
		options.StallAfterSeconds = &seconds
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

func resolvePreviewBase(preview *WorkerStartPreview, options WorkerStartOptions) error {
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
	preview.BaseRef, preview.BaseCommit, preview.base = options.Base, base.Commit, base

	return nil
}

func (s *Service) resolveWorkerStart(options WorkerStartOptions) (WorkerStartPreview, error) {
	if options.NoReview && (options.Reviewer.requested() || options.Reviewer.VerifyFindings != nil) {
		return WorkerStartPreview{}, errNoReviewWithReviewer
	}

	role := options.Role
	if role == "" {
		role = readOnly
	}
	if role != readOnly && role != writing {
		return WorkerStartPreview{}, fmt.Errorf("unsupported worker role %q: use read-only or writing", role)
	}
	runtime := options.Runtime.orDefault()
	var restrictions worker.StartRestrictions
	if restricted, ok := s.backends.Registered(worker.Runtime(runtime)).(worker.StartRestrictor); ok {
		restrictions = restricted.StartRestrictions(worker.Role(role))
	}
	if restrictions.Role != nil {
		if _, err := s.backendFor(runtime); err != nil {
			return WorkerStartPreview{}, err
		}
		return WorkerStartPreview{}, restrictions.Role
	}
	if options.Base != "" && role != writing {
		return WorkerStartPreview{}, errors.New("base applies only to writing workers; a read-only worker reviews a change with diff_base")
	}
	if options.DiffBase != "" && role != readOnly {
		return WorkerStartPreview{}, errors.New("diff_base applies only to read-only workers; base chooses where a writing worker's worktree starts")
	}
	if err := validateCommit(options.Commit); err != nil {
		return WorkerStartPreview{}, err
	}
	if options.Commit != "" && role != writing {
		return WorkerStartPreview{}, errors.New("commit applies only to writing workers; a read-only worker never commits")
	}
	if err := s.validateReviewers(options.Reviewer, role); err != nil {
		return WorkerStartPreview{}, err
	}
	checks, err := normalizeCheckCommands(options.CheckCommands)
	if err != nil {
		return WorkerStartPreview{}, err
	}
	if len(checks) > 0 && role != writing {
		return WorkerStartPreview{}, errors.New("check applies only to writing workers; a read-only worker never runs a check")
	}
	ports, err := normalizeLocalhostPorts(options.AllowLocalhost)
	if err != nil {
		return WorkerStartPreview{}, err
	}
	envFile := ""
	if options.EnvFile != nil {
		envFile = *options.EnvFile
	}
	simulatorTests := options.SimulatorTests != nil && *options.SimulatorTests
	if err := s.checkWriterOnlyOptions(role == writing, options.Runtime, envFile, ports, simulatorTests); err != nil {
		return WorkerStartPreview{}, err
	}
	if options.StallAfterSeconds != nil {
		if err := ValidateStallSeconds(*options.StallAfterSeconds); err != nil {
			return WorkerStartPreview{}, err
		}
	}

	if err := githubread.Validate(options.GitHubRead); err != nil {
		return WorkerStartPreview{}, err
	}
	if len(options.GitHubRead) > 0 && restrictions.GitHubRead != nil {
		return WorkerStartPreview{}, restrictions.GitHubRead
	}
	settings, err := s.startModelSettings(runtime, options.Model, options.Effort)
	if err != nil {
		return WorkerStartPreview{}, err
	}

	preview := WorkerStartPreview{
		Reviewer: options.Reviewer, Profile: options.Profile, Runtime: runtime, Role: role, Kind: workerLabel(options.Kind), ModelSettings: settings,
		AskApprovals: role == writing && options.AskApprovals,
		NoQuestions:  options.NoQuestions != nil && *options.NoQuestions,

		StallAfterSeconds: options.StallAfterSeconds,
		CheckCommands:     checks,
		GitHubRead:        options.GitHubRead,
		AllowLocalhost:    ports,
		SimulatorTests:    options.SimulatorTests != nil && *options.SimulatorTests,
	}
	if role == writing {
		preview.Commit = options.Commit
		if preview.Commit == "" {
			preview.Commit = worker.CommitAuto
		}
		if preview.Commit == worker.CommitAuto {
			preview.CommitConvention = options.commitConvention
		}
	}
	if s.needsReviewerModelLookup(ReviewerSpec{Runtime: runtime, Model: settings.Model, Effort: settings.Effort}) {
		preview.ModelCheck = ModelCheckAtStart
	}
	if options.Reviewer.requested() {
		preview.ReviewerModelChecks = s.reviewerModelChecksAtStart(options.Reviewer)
	}
	return preview, nil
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
			return codex.ModelSettings{}, err
		}
	}
	settings := codex.ModelSettings{Model: model}
	if effort != nil {
		settings.Effort = *effort
	}
	return settings, nil
}
