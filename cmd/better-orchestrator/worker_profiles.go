package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type workerStarter interface {
	Start(context.Context, core.StartInput) (core.StartReceipt, error)
	PreviewWorkerStart(context.Context, core.WorkerStartOptions) (core.WorkerStartPreview, error)
}

const readPathUsage = "directory outside the repository the worker may read but never write (repeatable); " +
	"refused: the home directory and its parents, ~/.* directories, ~/Library/Keychains, the service's state " +
	"and directories that contain the repository"

const checkUsage = "shell command the service runs in the host sandbox after each request of the writing worker completes " +
	"and before any review (repeatable, at most 8, for example --check \"mvn -q test-compile\"); " +
	"a failed check goes back to the writer as a correction within --correction-rounds"

// checkFlags adds the repeatable --check option and --no-check, which makes
// the list explicit and empty, so it overrides or clears a profile's checks.
func checkFlags(flags *flag.FlagSet, usage string, list func() *[]string) {
	flags.Func("check", checkUsage+usage, func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("a check command must not be empty; use --no-check for none")
		}
		commands := list()
		if *commands == nil {
			*commands = []string{}
		}
		*commands = append(*commands, value)
		return nil
	})
	flags.BoolFunc("no-check", "run no check"+usage, func(value string) error {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return err
		}
		if !enabled {
			return nil
		}
		commands := list()
		if len(*commands) != 0 {
			return errors.New("--no-check cannot be combined with --check")
		}
		*commands = []string{}
		return nil
	})
}

const envFileUsage = "writing worker only: env file (KEY=VALUE lines) whose variables the commands the service runs itself get " +
	"(the check, and Claude Code's and OpenCode's host sandbox runs), read at each command, values of at least eight bytes and shorter credential words masked in their output"

const allowLocalhostUsage = "writing worker only: TCP port on localhost (1 to 65535) the commands the service runs itself may connect to, " +
	"for example 5432 for a test database (repeatable); the network stays closed otherwise"

// databaseFlags adds --env-file and the repeatable --allow-localhost. The
// env file becomes absolute against the command's working directory; an
// empty value of either makes it explicit and empty, so it overrides or
// clears a profile's.
func databaseFlags(flags *flag.FlagSet, usage string, envFile func() *string, ports func() *[]int) {
	flags.Func("env-file", envFileUsage+usage, func(value string) error {
		if value != "" {
			path, err := filepath.Abs(value)
			if err != nil {
				return err
			}
			value = path
		}
		*envFile() = value
		return nil
	})
	flags.Func("allow-localhost", allowLocalhostUsage+usage, func(value string) error {
		list := ports()
		if *list == nil {
			*list = []int{}
		}
		if value == "" {
			return nil
		}
		port, err := strconv.Atoi(value)
		if err != nil || !sandbox.ValidLocalhostPort(port) {
			return fmt.Errorf("--allow-localhost takes a port from 1 to 65535, not %q", value)
		}
		*list = append(*list, port)
		return nil
	})
}

func githubReadFlag(flags *flag.FlagSet, list func() *[]string) {
	flags.Func("github-read", "GitHub OWNER/REPO the worker may read (repeatable); an empty string clears the list", func(value string) error {
		repos := list()
		if value == "" {
			*repos = []string{}
		} else {
			*repos = append(*repos, value)
		}
		return nil
	})
}

func mcpServerFlag(flags *flag.FlagSet, list func() *[]string) {
	namedListFlag(flags, "mcp-server", "MCP server name (repeatable); an explicit list replaces profile settings, and an empty list disables all selected servers", list)
}

func namedListFlag(flags *flag.FlagSet, name, usage string, list func() *[]string) {
	flags.Func(name, usage, func(value string) error {
		servers := list()
		if *servers == nil {
			*servers = []string{}
		}
		if value != "" {
			*servers = append(*servers, value)
		}
		return nil
	})
}

// readPathFlag adds the repeatable --read-path option. Each value becomes
// absolute against the command's working directory, which the service does
// not share. An empty value adds nothing but makes the list explicit, so an
// empty list overrides or clears a profile's read paths.
func readPathFlag(flags *flag.FlagSet, usage string, list func() *[]string) {
	flags.Func("read-path", readPathUsage+usage, func(value string) error {
		paths := list()
		if *paths == nil {
			*paths = []string{}
		}
		if value == "" {
			return nil
		}
		path, err := filepath.Abs(value)
		if err != nil {
			return err
		}
		*paths = append(*paths, path)
		return nil
	})
}

func runStart(ctx context.Context, client workerStarter, args []string) error {
	var input core.StartInput
	flags, preview := startFlags(&input)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("start")
	}
	if err := readTaskFile(flags, &input.Task); err != nil {
		return err
	}
	if *preview {
		if input.RunBudget != nil {
			return errors.New("--run-budget applies only to actual starts")
		}
		if input.KeepRunOpen {
			return errors.New("--keep-run-open applies only to actual starts")
		}
		return printJSON(client.PreviewWorkerStart(ctx, input.Options()))
	}

	receipt, err := client.Start(ctx, input)
	return printJSON(startResult{StartReceipt: receipt, TUICommand: local.TUICommand("", repositoryRoot(input.Repository))}, err)
}

func startFlags(input *core.StartInput) (*flag.FlagSet, *bool) {
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	reviewerFlags(flags, &input.Reviewer)
	flags.BoolVar(&input.NoReview, "no-review", false, "start without the profile's review")
	flags.BoolVar(&input.ProjectOnly, "project-only", false, "require verified project access before the task (isolated Copilot CLI on macOS)")
	preview := flags.Bool("preview", false, "resolve worker settings without starting")
	flags.StringVar(&input.Profile, "profile", "", "user-local worker profile name")
	flags.StringVar(&input.Repository, "repo", "", "Git repository")
	flags.StringVar(&input.Task, "task", "", "task for the worker")
	flags.String("task-file", "", "read the task from a file (- for stdin)")
	flags.StringVar(&input.Name, "name", "", "display name for the worker (defaults to the repository directory name)")
	flags.StringVar(&input.Kind, "kind", "", "descriptive worker kind")
	flags.Func("run-budget", "shared run budget: ID,LIMIT_NANO_AIU,RESERVE_NANO_AIU; requires a submission ID", func(value string) error {
		fields := strings.Split(value, ",")
		if len(fields) != 3 {
			return errors.New("--run-budget requires ID,LIMIT_NANO_AIU,RESERVE_NANO_AIU")
		}
		limit, limitErr := strconv.ParseInt(fields[1], 10, 64)
		reserve, reserveErr := strconv.ParseInt(fields[2], 10, 64)
		if limitErr != nil || reserveErr != nil {
			return errors.New("--run-budget limit and reservation must be integers in nano-AIU")
		}
		input.RunBudget = &core.RunBudget{RunID: fields[0], LimitNanoAIU: limit, ReserveNanoAIU: reserve}
		return nil
	})
	flags.StringVar(&input.RunLabel, "run", "", "optional label shared by workers on the same run")
	flags.BoolVar(&input.KeepRunOpen, "keep-run-open", false, "writing worker with --run only: do not archive the writers of this run automatically")
	flags.StringVar(&input.ConversationLabel, "conversation-label", "", "label of your conversation in the TUI for all its workers (default: the directory name)")
	flags.StringVar(&input.Base, "base", "", "Git ref a writing worker's worktree starts from (default: the checkout's HEAD)")
	flags.StringVar(&input.DiffBase, "diff-base", "", "Git ref a read-only worker reviews the checkout against (the diff to HEAD, uncommitted changes and commit log become files it can read)")
	flags.BoolVar(&input.DiffCommitFiles, "diff-commit-files", false, "with --diff-base, list the changed paths under each commit in commits.txt, respecting --diff-paths")
	flags.Func("diff-paths", "Git pathspec that narrows the --diff-base diff, tracked and untracked files alike (repeatable): *.py includes, ':(exclude)data' excludes", func(value string) error {
		input.DiffPaths = append(input.DiffPaths, value)
		return nil
	})
	flags.Func("commit", "writing worker only: auto (default) lets the worker commit; never makes the Git broker refuse git commit and you commit from its worktree", func(value string) error {
		input.Commit = worker.CommitMode(value)
		return nil
	})
	githubReadFlag(flags, func() *[]string { return &input.GitHubRead })
	mcpServerFlag(flags, func() *[]string { return &input.MCPServers })
	namedListFlag(flags, "skill", "skill to import from the owner's configuration (repeatable); an empty string clears the profile's list", func() *[]string { return &input.Skills })
	flags.StringVar(&input.CopilotConfig, "copilot-config", "", "configuration import mode: isolated or user")
	readPathFlag(flags, "; an empty string starts without the profile's read paths", func() *[]string { return &input.ReadPaths })
	flags.Func("required-case", "independent writer case as JSON with version, command, input and expected (repeatable)", func(raw string) error {
		var c core.RequiredCase
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			return err
		}
		if decoder.Decode(new(json.RawMessage)) != io.EOF {
			return errors.New("expected a single required case")
		}
		input.RequiredCases = append(input.RequiredCases, c)
		return nil
	})
	checkFlags(flags, "; --check replaces the profile's checks, --no-check starts without them", func() *[]string { return &input.CheckCommands })
	databaseFlags(flags, "; overrides the profile's, an empty string starts without it", func() *string {
		if input.EnvFile == nil {
			input.EnvFile = new(string)
		}
		return input.EnvFile
	}, func() *[]int { return &input.AllowLocalhost })
	flags.StringVar(&input.Role, "role", "", "worker role: read-only (default) or writing")
	flags.BoolVar(&input.AskApprovals, "ask-approvals", false, "let a writing worker ask for approvals")
	noQuestionsFlag(flags, &input.NoQuestions)
	simulatorTestsFlag(flags, &input.SimulatorTests)
	stallAfterFlag(flags, &input.StallAfterSeconds, false)
	maxCreditsFlag(flags, &input.MaxCredits, false)
	flags.Func("max-steps", "read-only worker only: after N steps of a request, ask the worker once to answer with its result so far", func(value string) error {
		steps, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("max-steps needs a whole number: %w", err)
		}
		input.MaxSteps = &steps
		return nil
	})
	flags.Func("runtime", "worker runtime: codex (default), opencode, claude-code or copilot", func(value string) error {
		input.Runtime = core.Runtime(value)
		return nil
	})
	flags.StringVar(&input.Model, "model", "", "Codex family (preferred) or exact model ID where supported")
	flags.Func("effort", "reasoning effort where supported", func(value string) error {
		input.Effort = &value
		return nil
	})
	flags.StringVar(&input.SubmissionID, "submission-id", "", "reuse this unique ID to recover the receipt when retrying")
	return flags, preview
}

func reviewerFlags(flags *flag.FlagSet, reviewer *core.ReviewerOptions) {
	flags.Func("reviewer", "panel member: RUNTIME[,model=NAME][,effort=LEVEL][,focus=FOCUS] (repeat up to three times)", func(value string) error {
		member, err := parseReviewWorker(value, "reviewer")
		if err != nil {
			return err
		}
		reviewer.Reviewers = append(reviewer.Reviewers, member)
		return nil
	})
	flags.BoolFunc("verify-findings", "verify each finding against the reviewed snapshot", func(value string) error {
		verify, err := strconv.ParseBool(value)
		if err != nil {
			return err
		}
		reviewer.VerifyFindings = &verify
		return nil
	})
	flags.Func("verifier", "verifier settings: RUNTIME[,model=NAME][,effort=LEVEL]", func(value string) error {
		if reviewer.Verifier != nil {
			return errors.New("specify only one verifier")
		}
		spec, err := parseReviewWorker(value, "verifier")
		if err != nil {
			return err
		}
		reviewer.Verifier = &core.VerifierSpec{Runtime: spec.Runtime, Model: spec.Model, Effort: spec.Effort}
		return nil
	})
	flags.Func("reviewer-runtime", "start an independent read-only review with this runtime", func(value string) error {
		if value == "" {
			return errors.New("reviewer runtime is required")
		}
		reviewer.Runtime = core.Runtime(value)
		return nil
	})
	flags.Func("correction-rounds", "maximum number of automatic corrections after independent review (positive integer)", func(value string) error {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return errors.New("correction rounds must be a positive integer")
		}
		reviewer.CorrectionRounds = core.RoundLimit(limit)
		return nil
	})
	flags.StringVar(&reviewer.Model, "reviewer-model", "", "Codex family (preferred) or exact model ID for the reviewer")
	flags.StringVar(&reviewer.Effort, "reviewer-effort", "", "reasoning effort for the independent reviewer")
}

func parseReviewWorker(value, kind string) (core.ReviewerSpec, error) {
	parts := strings.Split(value, ",")
	spec := core.ReviewerSpec{Runtime: core.Runtime(parts[0])}
	if spec.Runtime == "" {
		return spec, fmt.Errorf("%s runtime is required", kind)
	}
	fields := map[string]*string{"model": &spec.Model, "effort": &spec.Effort}
	if kind == "reviewer" {
		fields["focus"] = &spec.Focus
	}
	for _, field := range parts[1:] {
		key, value, ok := strings.Cut(field, "=")
		target := fields[key]
		if !ok || value == "" || target == nil {
			return spec, fmt.Errorf("invalid %s setting %q", kind, field)
		}
		if *target != "" {
			return spec, fmt.Errorf("duplicate %s setting %q", kind, key)
		}
		*target = value
	}
	return spec, nil
}

func runProfile(ctx context.Context, client *local.Client, args []string) error {
	if len(args) == 1 && args[0] == "list" {
		return printJSON(client.ListWorkerProfiles(ctx))
	}
	if len(args) < 2 {
		return commandUsageError("profile")
	}

	command, name := args[0], args[1]
	switch command {
	case "show":
		if len(args) != 2 {
			return commandUsageError("profile")
		}
		return printJSON(client.WorkerProfile(ctx, name))
	case "remove":
		if len(args) != 2 {
			return commandUsageError("profile")
		}
		return printJSON(client.RemoveWorkerProfile(ctx, name))
	case "save", "edit":
		input := core.WorkerProfileInput{Name: name}
		flags := profileFlags(command, &input)
		if err := flags.Parse(args[2:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return commandUsageError("profile")
		}
		if command == "save" {
			return printJSON(client.SaveWorkerProfile(ctx, input))
		}

		return printJSON(client.EditWorkerProfile(ctx, input))
	default:
		return commandUsageError("profile")
	}
}

func profileFlags(command string, input *core.WorkerProfileInput) *flag.FlagSet {
	flags := flag.NewFlagSet("profile "+command, flag.ContinueOnError)
	reviewerFlags(flags, &input.Reviewer)
	noQuestionsFlag(flags, &input.NoQuestions)
	simulatorTestsFlag(flags, &input.SimulatorTests)
	stallAfterFlag(flags, &input.StallAfterSeconds, true)
	maxCreditsFlag(flags, &input.MaxCredits, command == "edit")
	if command == "edit" {
		flags.BoolVar(&input.NoReview, "no-review", false, "remove the saved review block")
	}
	flags.Func("runtime", "worker runtime: codex, opencode, claude-code or copilot", func(value string) error {
		runtime := core.Runtime(value)
		input.Runtime = &runtime
		return nil
	})
	flags.Func("role", "worker role: read-only or writing", func(value string) error {
		input.Role = &value
		return nil
	})
	flags.Func("kind", "descriptive worker kind", func(value string) error {
		input.Kind = &value
		return nil
	})
	flags.Func("model", "Codex family (preferred) or exact model ID where supported", func(value string) error {
		input.Model = &value
		return nil
	})
	flags.Func("effort", "reasoning effort where supported", func(value string) error {
		input.Effort = &value
		return nil
	})
	flags.Func("commit", "default commit option of a writing worker: auto or never", func(value string) error {
		mode := worker.CommitMode(value)
		input.Commit = &mode
		return nil
	})
	flags.Func("commit-convention", "free-text commit message convention for a writing worker that commits", func(value string) error {
		input.CommitConvention = &value
		return nil
	})
	githubReadFlag(flags, func() *[]string {
		if input.GitHubRead == nil {
			input.GitHubRead = new([]string)
		}
		return input.GitHubRead
	})
	mcpServerFlag(flags, func() *[]string {
		if input.MCPServers == nil {
			input.MCPServers = new([]string)
		}
		return input.MCPServers
	})
	namedListFlag(flags, "skill", "skill to import from the owner's configuration (repeatable); an empty string saves an empty list", func() *[]string {
		if input.Skills == nil {
			input.Skills = new([]string)
		}
		return input.Skills
	})
	flags.Func("copilot-config", "configuration import mode: isolated or user; an empty string clears the setting", func(value string) error {
		input.CopilotConfig = &value
		return nil
	})
	readPathFlag(flags, "; replaces the saved list, an empty string clears it", func() *[]string {
		if input.ReadPaths == nil {
			input.ReadPaths = &[]string{}
		}
		return input.ReadPaths
	})
	checkFlags(flags, "; --check replaces the saved list, --no-check clears it", func() *[]string {
		if input.CheckCommands == nil {
			input.CheckCommands = &[]string{}
		}
		return input.CheckCommands
	})
	databaseFlags(flags, "; replaces the saved value, an empty string clears it", func() *string {
		if input.EnvFile == nil {
			input.EnvFile = new(string)
		}
		return input.EnvFile
	}, func() *[]int {
		if input.AllowLocalhost == nil {
			input.AllowLocalhost = &[]int{}
		}
		return input.AllowLocalhost
	})
	return flags
}

func maxCreditsFlag(flags *flag.FlagSet, setting **int, edit bool) {
	usage := "Copilot CLI only: soft AI credit cap per session, minimum 30. The final model call may overshoot. The model sees its budget and may cut its task short"
	if edit {
		usage += "; -1 clears the saved cap"
	}
	flags.Func("max-credits", usage, func(value string) error {
		credits, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("max-credits needs a whole number: %w", err)
		}
		*setting = &credits
		return nil
	})
}

// stallAfterFlag reads --stall-after DURATION into whole seconds; 0 turns
// stalls off. A profile also takes "default", which removes its setting.
func stallAfterFlag(flags *flag.FlagSet, setting **int, profile bool) {
	usage := "stall limit: how long the runtime may stay silent before the request is shown as stalled, such as 15m; 0 turns stalls off"
	if profile {
		usage += "; default removes the setting"
	}
	flags.Func("stall-after", usage, func(value string) error {
		if profile && value == "default" {
			cleared := -1
			*setting = &cleared
			return nil
		}
		duration, err := time.ParseDuration(value)
		if err != nil || duration < 0 || duration > core.MaxStallLimit || duration%time.Second != 0 {
			return errors.New("use a whole number of seconds such as 90s or 15m, at most 24h, or 0 to turn stalls off")
		}
		seconds := int(duration / time.Second)
		*setting = &seconds
		return nil
	})
}

// simulatorTestsFlag adds --simulator-tests; =false makes it explicit, so
// it overrides or clears a profile's.
func simulatorTestsFlag(flags *flag.FlagSet, setting **bool) {
	flags.BoolFunc("simulator-tests", "Codex writing worker only: offer a tool through which the service runs the simulator tests "+
		".better-orchestrator/simulator-tests in the base commit lists, without network and writing only the worktree", func(value string) error {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return err
		}
		*setting = &enabled
		return nil
	})
}

func noQuestionsFlag(flags *flag.FlagSet, setting **bool) {
	flags.BoolFunc("no-questions", "tell the worker to proceed on its own and state assumptions in its reply", func(value string) error {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return err
		}
		*setting = &enabled
		return nil
	})
}
