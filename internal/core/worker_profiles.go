package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
	"golang.org/x/sys/unix"
)

const workerProfilesFile = "worker-profiles.json"

// maxCommitConventionBytes caps a profile's commit message convention: it
// goes into the charter, which Claude Code passes as an argument.
const maxCommitConventionBytes = 2048

// collapseWhitespace turns every run of whitespace, newlines included, into
// one space, so a text stays one line wherever it goes.
func collapseWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

var workerProfileName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type WorkerProfile struct {
	Name        string  `json:"name"`
	Runtime     Runtime `json:"runtime,omitempty"`
	Role        string  `json:"role,omitempty"`
	Kind        string  `json:"kind,omitempty"`
	Model       string  `json:"model,omitempty"`
	Effort      string  `json:"effort,omitempty"`
	NoQuestions bool    `json:"no_questions,omitempty"`
	// Commit is the default commit option of a writing worker: auto or never.
	Commit worker.CommitMode `json:"commit,omitempty"`
	// CommitConvention is free text for a writer that commits (commit: auto);
	// it goes into the writer's charter.
	CommitConvention string   `json:"commit_convention,omitempty"`
	GitHubRead       []string `json:"github_read,omitempty"`
	// ReadPaths are checked when a worker starts with the profile.
	ReadPaths     []string `json:"read_paths,omitempty"`
	MCPServers    []string `json:"mcp_servers,omitzero"`
	Skills        []string `json:"skills,omitzero"`
	CopilotConfig string   `json:"copilot_config,omitempty"`
	// CheckCommands are the check of the profile's writing workers.
	CheckCommands []string `json:"check_commands,omitempty"`
	// EnvFile and AllowLocalhost are the env file and localhost ports of
	// the profile's writing workers; the env file is checked at start.
	EnvFile        string `json:"env_file,omitempty"`
	AllowLocalhost []int  `json:"allow_localhost,omitempty"`
	// SimulatorTests gives the profile's Codex writers the simulator test
	// tool.
	SimulatorTests bool `json:"simulator_tests,omitempty"`
	// StallAfterSeconds is the stall limit of the profile's workers; a
	// profile without it saves no field.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
	MaxCredits        *int `json:"max_credits,omitempty"`

	Reviewer ReviewerOptions `json:"reviewer,omitzero"`
}

type WorkerProfileInput struct {
	Name    string             `json:"name" jsonschema:"Name of the worker profile"`
	Runtime *Runtime           `json:"runtime,omitempty" jsonschema:"Worker runtime: codex, opencode or claude-code"`
	Role    *string            `json:"role,omitempty" jsonschema:"Worker role: read-only or writing"`
	Kind    *string            `json:"kind,omitempty" jsonschema:"Descriptive worker kind"`
	Model   *string            `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra. Each start resolves the saved family to the newest catalog version"`
	Effort  *string            `json:"effort,omitempty" jsonschema:"Reasoning effort where supported"`
	Commit  *worker.CommitMode `json:"commit,omitempty" jsonschema:"Default commit option of a writing worker: auto or never"`

	CommitConvention *string `json:"commit_convention,omitempty" jsonschema:"Free-text commit message convention given to a writing worker that commits, for example Conventional Commits; the ticket key belongs in the task"`
	NoQuestions      *bool   `json:"no_questions,omitempty" jsonschema:"Default to proceeding on assumptions for new workers; false clears the setting"`
	SimulatorTests   *bool   `json:"simulator_tests,omitempty" jsonschema:"Give the profile's Codex writing workers the tool through which the service runs the simulator tests .better-orchestrator/simulator-tests in the base commit lists; false clears the setting"`

	GitHubRead *[]string `json:"github_read,omitempty" jsonschema:"GitHub repositories (OWNER/REPO) the worker may read through the service. An explicit list replaces a profile setting. An empty list disables the tool."`
	// ReadPaths replaces the saved list when set; an empty list clears it.
	ReadPaths *[]string `json:"read_paths,omitempty" jsonschema:"Absolute directories outside the repository the worker may read but never write; replaces the saved list, an empty list clears it. External links must resolve outside home or into another named read path and pass the location rules when a worker starts. Codex workers gain nothing: their sandbox already reads every file"`

	MCPServers    *[]string `json:"mcp_servers,omitempty" jsonschema:"Names of MCP servers to select for a supported runtime. Replaces the saved selection; an empty list disables all configured MCP servers."`
	Skills        *[]string `json:"skills,omitempty" jsonschema:"Names of skills to import when the selected runtime supports skill imports. An explicit list replaces the saved list."`
	CopilotConfig *string   `json:"copilot_config,omitempty" jsonschema:"Configuration import mode for runtimes that support it: isolated (default) or user. An empty string clears the setting."`

	// CheckCommands replaces the saved list when set; an empty list clears it.
	CheckCommands *[]string `json:"check_commands,omitempty" jsonschema:"Shell commands the service runs in the host sandbox after each request of a writing worker completes and before any review; replaces the saved list, an empty list clears it. A start with check_commands replaces the profile's list. At most 8 commands"`

	// EnvFile and AllowLocalhost replace the saved value when set; an empty
	// value clears it.
	EnvFile        *string `json:"env_file,omitempty" jsonschema:"Absolute path of an env file for the commands the service runs itself for a writing worker (check, host sandbox runs); replaces the saved path, an empty string clears it. Checked when a worker starts"`
	AllowLocalhost *[]int  `json:"allow_localhost,omitempty" jsonschema:"TCP ports on localhost (1 to 65535) the commands the service runs itself for a writing worker may connect to; replaces the saved list, an empty list clears it"`

	StallAfterSeconds *int `json:"stall_after_seconds,omitempty" jsonschema:"Stall limit of the profile's workers in seconds: how long the runtime may stay silent before the request is shown as stalled; 0 turns stalls off, -1 removes the setting"`
	MaxCredits        *int `json:"max_credits,omitempty" jsonschema:"Copilot CLI only (workers not enabled yet): soft AI credit cap per session, minimum 30. Use -1 on edit to clear the cap."`

	Reviewer ReviewerOptions `json:"reviewer,omitzero" jsonschema:"Review defaults for a writing request"`
	NoReview bool            `json:"no_review,omitempty" jsonschema:"Remove the saved review block (edit only)"`
}

type WorkerProfileName struct {
	Name string `json:"name" jsonschema:"Name of the worker profile"`
}

type WorkerProfileList struct {
	Profiles []WorkerProfile `json:"profiles"`
}

// profileModelSettingsApply reports whether a follow-up takes the profile's model
// and effort. The worker must support in-session changes, and the profile
// must target that worker's runtime.
func (s *Service) profileModelSettingsApply(profile WorkerProfile, worker Worker) bool {
	runtime := worker.Runtime.orDefault()
	return profile.Runtime.orDefault() == runtime && s.runtimeModelChange(runtime).InSession
}

// SetWorkerProfilesDirectory selects the user state root before the service
// accepts requests. All sessions under that root share these defaults.
func (s *Service) SetWorkerProfilesDirectory(dir string) {
	s.workerProfilesDirectory = dir
	// A private session's records live in this root, not in its own directory.
	s.pruneRuntimeRecordsNow()
}

func (s *Service) ListWorkerProfiles() (WorkerProfileList, error) {
	profiles, err := s.readWorkerProfiles(filepath.Join(s.workerProfilesDirectory, workerProfilesFile))
	return WorkerProfileList{Profiles: profiles}, err
}

func (s *Service) WorkerProfile(name string) (WorkerProfile, error) {
	if err := validateWorkerProfileName(name); err != nil {
		return WorkerProfile{}, err
	}

	list, err := s.ListWorkerProfiles()
	if err != nil {
		return WorkerProfile{}, err
	}
	if index := profileIndex(list.Profiles, name); index >= 0 {
		return list.Profiles[index], nil
	}

	return WorkerProfile{}, unknownWorkerProfile(name)
}

func (s *Service) SaveWorkerProfile(input WorkerProfileInput) (WorkerProfile, error) {
	if input.NoReview {
		return WorkerProfile{}, errors.New("no_review can only be used when editing a worker profile")
	}

	return s.changeWorkerProfiles(input.Name, func(profiles []WorkerProfile, index int) ([]WorkerProfile, WorkerProfile, error) {
		if index >= 0 {
			return nil, WorkerProfile{}, fmt.Errorf("worker profile %q already exists; use profile edit or edit_worker_profile", input.Name)
		}

		profile, err := s.applyWorkerProfile(input, WorkerProfile{Name: input.Name})
		return append(profiles, profile), profile, err
	})
}

func (s *Service) EditWorkerProfile(input WorkerProfileInput) (WorkerProfile, error) {
	return s.changeWorkerProfiles(input.Name, func(profiles []WorkerProfile, index int) ([]WorkerProfile, WorkerProfile, error) {
		if index < 0 {
			return nil, WorkerProfile{}, unknownWorkerProfile(input.Name)
		}

		current := profiles[index]
		if input.MaxCredits != nil && *input.MaxCredits == -1 {
			current.MaxCredits, input.MaxCredits = nil, nil
		}
		profile, err := s.applyWorkerProfile(input, current)
		profiles[index] = profile
		return profiles, profile, err
	})
}

func (s *Service) RemoveWorkerProfile(name string) (WorkerProfile, error) {
	return s.changeWorkerProfiles(name, func(profiles []WorkerProfile, index int) ([]WorkerProfile, WorkerProfile, error) {
		if index < 0 {
			return nil, WorkerProfile{}, unknownWorkerProfile(name)
		}

		removed := profiles[index]
		return slices.Delete(profiles, index, index+1), removed, nil
	})
}

func (s *Service) changeWorkerProfiles(name string, change func([]WorkerProfile, int) ([]WorkerProfile, WorkerProfile, error)) (WorkerProfile, error) {
	if err := validateWorkerProfileName(name); err != nil {
		return WorkerProfile{}, err
	}

	path := filepath.Join(s.workerProfilesDirectory, workerProfilesFile)
	// Serialize read, validation and replacement across service processes.
	lock, err := openPrivateProfileFile(path+".lock", unix.O_CREAT|unix.O_RDWR)
	if err != nil {
		return WorkerProfile{}, fmt.Errorf("open worker profiles lock: %w", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return WorkerProfile{}, fmt.Errorf("lock worker profiles: %w", err)
	}

	profiles, err := s.readWorkerProfiles(path)
	if err != nil {
		return WorkerProfile{}, err
	}
	revised, profile, err := change(profiles, profileIndex(profiles, name))
	if err != nil {
		return WorkerProfile{}, err
	}
	if err := writeWorkerProfiles(path, revised); err != nil {
		return WorkerProfile{}, fmt.Errorf("save worker profiles to %s: %w", path, err)
	}

	return profile, nil
}

func (s *Service) readWorkerProfiles(path string) ([]WorkerProfile, error) {
	profiles := []WorkerProfile{}
	file, err := openPrivateProfileFile(path, unix.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return profiles, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open worker profiles %s: %w", path, err)
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profiles); err != nil {
		return nil, fmt.Errorf("read worker profiles %s: %w", path, err)
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF || profiles == nil {
		return nil, fmt.Errorf("worker profiles %s must contain a single JSON array", path)
	}

	seen := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		if seen[profile.Name] {
			return nil, fmt.Errorf("duplicate worker profile %q in %s; keep one definition", profile.Name, path)
		}
		if err := s.validateWorkerProfile(profile); err != nil {
			return nil, fmt.Errorf("invalid worker profiles in %s: %w", path, err)
		}

		seen[profile.Name] = true
	}

	slices.SortFunc(profiles, func(a, b WorkerProfile) int { return strings.Compare(a.Name, b.Name) })
	return profiles, nil
}

func openPrivateProfileFile(path string, flags int) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}

	file := os.NewFile(uintptr(fd), path)
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		file.Close()
		return nil, err
	}
	if int(info.Uid) != os.Geteuid() || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0777 != 0600 || info.Nlink > 1 {
		file.Close()
		return nil, fmt.Errorf("%s must be a private regular file owned by the current account with permissions 0600", path)
	}

	return file, nil
}

func writeWorkerProfiles(path string, profiles []WorkerProfile) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".worker-profiles-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := json.NewEncoder(file).Encode(profiles); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}

	return os.Rename(file.Name(), path)
}

func validateWorkerProfileName(name string) error {
	if !workerProfileName.MatchString(name) {
		return fmt.Errorf("invalid worker profile name %q: use 1–64 ASCII letters, digits, hyphens or underscores, starting with a letter or digit", name)
	}

	return nil
}

func profileIndex(profiles []WorkerProfile, name string) int {
	return slices.IndexFunc(profiles, func(profile WorkerProfile) bool { return profile.Name == name })
}

func unknownWorkerProfile(name string) error {
	return fmt.Errorf("unknown worker profile %q; use profile list or list_worker_profiles", name)
}

func (s *Service) applyWorkerProfile(input WorkerProfileInput, profile WorkerProfile) (WorkerProfile, error) {
	if input.Runtime != nil {
		profile.Runtime = *input.Runtime
	}
	if input.Role != nil {
		profile.Role = *input.Role
	}
	if input.Kind != nil {
		profile.Kind = workerLabel(*input.Kind)
	}
	if input.Model != nil {
		profile.Model = *input.Model
	}
	if input.Effort != nil {
		profile.Effort = *input.Effort
	}
	if input.NoQuestions != nil {
		profile.NoQuestions = *input.NoQuestions
	}
	if input.SimulatorTests != nil {
		profile.SimulatorTests = *input.SimulatorTests
	}
	if input.Commit != nil {
		profile.Commit = *input.Commit
	}
	if input.StallAfterSeconds != nil {
		profile.StallAfterSeconds = nil
		if seconds := *input.StallAfterSeconds; seconds != -1 {
			profile.StallAfterSeconds = &seconds
		}
	}
	if input.MaxCredits != nil {
		profile.MaxCredits = clonePtr(input.MaxCredits)
	}
	if input.CommitConvention != nil {
		profile.CommitConvention = collapseWhitespace(*input.CommitConvention)
	}
	if input.GitHubRead != nil {
		profile.GitHubRead = slices.Clone(*input.GitHubRead)
	}
	if input.ReadPaths != nil {
		profile.ReadPaths = slices.Clone(*input.ReadPaths)
		if len(profile.ReadPaths) == 0 {
			profile.ReadPaths = nil
		}
	}
	if input.MCPServers != nil {
		profile.MCPServers = slices.Clone(*input.MCPServers)
	}
	if input.Skills != nil {
		profile.Skills = slices.Clone(*input.Skills)
	}
	if input.CopilotConfig != nil {
		profile.CopilotConfig = *input.CopilotConfig
	}
	if input.CheckCommands != nil {
		checks, err := normalizeCheckCommands(*input.CheckCommands)
		if err != nil {
			return WorkerProfile{}, fmt.Errorf("worker profile %q: %w", profile.Name, err)
		}
		profile.CheckCommands = checks
		if len(checks) == 0 {
			profile.CheckCommands = nil
		}
	}
	if input.EnvFile != nil {
		profile.EnvFile = *input.EnvFile
	}
	if input.AllowLocalhost != nil {
		ports, err := normalizeLocalhostPorts(*input.AllowLocalhost)
		if err != nil {
			return WorkerProfile{}, fmt.Errorf("worker profile %q: %w", profile.Name, err)
		}
		profile.AllowLocalhost = ports
	}

	profile.Reviewer = input.Reviewer.withDefaults(profile.Reviewer)
	if input.NoReview {
		if input.Reviewer.requested() || input.Reviewer.VerifyFindings != nil {
			return WorkerProfile{}, errNoReviewWithReviewer
		}
		profile.Reviewer = ReviewerOptions{}
	}
	if err := s.validateWorkerProfile(profile); err != nil {
		return WorkerProfile{}, err
	}
	if profile.Reviewer.requested() {
		profile.Reviewer.Reviewers = profile.Reviewer.panel()
		profile.Reviewer.Runtime, profile.Reviewer.Model, profile.Reviewer.Effort = "", "", ""
	}

	return profile, nil
}

func (s *Service) validateWorkerProfile(profile WorkerProfile) error {
	if err := validateWorkerProfileName(profile.Name); err != nil {
		return err
	}
	if profile.Model != strings.TrimSpace(profile.Model) || strings.ContainsAny(profile.Model, " \r\n\t") {
		return fmt.Errorf("worker profile %q: enter an exact model name without whitespace", profile.Name)
	}

	for _, path := range profile.ReadPaths {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("worker profile %q: read path %q must be an absolute path", profile.Name, path)
		}
	}

	options := askedStart{Runtime: profile.Runtime, Role: profile.Role, Model: profile.Model, GitHubRead: profile.GitHubRead, MCPServers: profile.MCPServers, Skills: profile.Skills, CopilotConfig: profile.CopilotConfig, MaxCredits: profile.MaxCredits}
	if profile.Effort != "" {
		options.Effort = &profile.Effort
	}
	if _, err := s.resolveWorkerStart(options); err != nil {
		return fmt.Errorf("worker profile %q: %w", profile.Name, err)
	}
	if err := validateCommit(profile.Commit); err != nil {
		return fmt.Errorf("worker profile %q: %w", profile.Name, err)
	}
	if profile.StallAfterSeconds != nil {
		if err := ValidateStallSeconds(*profile.StallAfterSeconds); err != nil {
			return fmt.Errorf("worker profile %q: %w", profile.Name, err)
		}
	}
	if len(profile.CommitConvention) > maxCommitConventionBytes {
		return fmt.Errorf("worker profile %q: commit_convention is %d bytes; keep it under %d", profile.Name, len(profile.CommitConvention), maxCommitConventionBytes)
	}
	// A profile without a role serves any start; its commit settings apply
	// when the start is a writer. An explicit read-only role cannot use them.
	if profile.Role == readOnly && profile.Commit != "" {
		return fmt.Errorf("worker profile %q: commit applies only to writing workers; remove it or set the role to writing", profile.Name)
	}
	if profile.Role == readOnly && profile.CommitConvention != "" {
		return fmt.Errorf("worker profile %q: commit_convention applies only to writing workers; remove it or set the role to writing", profile.Name)
	}
	if _, err := normalizeCheckCommands(profile.CheckCommands); err != nil {
		return fmt.Errorf("worker profile %q: %w", profile.Name, err)
	}
	if profile.Role == readOnly && len(profile.CheckCommands) > 0 {
		return fmt.Errorf("worker profile %q: check commands apply only to writing workers; remove them or set the role to writing", profile.Name)
	}
	if profile.EnvFile != "" && !filepath.IsAbs(profile.EnvFile) {
		return fmt.Errorf("worker profile %q: env file %q must be an absolute path", profile.Name, profile.EnvFile)
	}
	if _, err := normalizeLocalhostPorts(profile.AllowLocalhost); err != nil {
		return fmt.Errorf("worker profile %q: %w", profile.Name, err)
	}
	if err := s.checkWriterOnlyOptions(profile.Role != readOnly, profile.Runtime, profile.EnvFile, profile.AllowLocalhost, profile.SimulatorTests); err != nil {
		return fmt.Errorf("worker profile %q: %w", profile.Name, err)
	}
	if err := s.validateReviewers(profile.Reviewer, writing); err != nil {
		return fmt.Errorf("worker profile %q: %w", profile.Name, err)
	}

	return nil
}
