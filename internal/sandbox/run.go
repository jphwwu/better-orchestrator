package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const sandboxExecutable = "/usr/bin/sandbox-exec"

// RunTimeout bounds RunGit.
const RunTimeout = time.Minute

// outputLimit caps the output RunGit returns.
const outputLimit = 8 << 10

// afterNestedCheck lets a test act between RunGit's nested repository check
// and its git commands, as a concurrent process of the worker could.
var afterNestedCheck = func() {}

// duringStep lets a test act while a step of a line runs.
var duringStep = func() {}

// GitRun is the outcome of RunGit.
type GitRun struct {
	Output   string
	ExitCode int
}

// CommitGuidance tells a runtime worker how to submit a supported Git write.
const CommitGuidance = "The Git broker requires foreground commands at the worktree root on your assigned branch. " +
	"Run git add <paths>, then use git commit -F <file in $TMPDIR> or git commit -m 'message'. During a merge conflict, edit the file, git add it, git commit; or git merge --abort."

// ResetGuidance tells a runtime worker the one reset the Git broker runs.
const ResetGuidance = "The only reset the broker runs is git reset --soft HEAD~1, as a command of its own, " +
	"and only while HEAD is the WIP commit the service made on your branch: it drops that commit and keeps its changes staged."

// The descriptions of the tool through which a runtime's model hands the
// broker a command, and of the tool's one argument.
const (
	GitToolDescription = "Stage, rename, remove or commit files on your assigned branch, or merge your assigned base when the task requests it. " +
		"It also dissolves the WIP commit Better Orchestrator made when it stopped an earlier run: git reset --soft HEAD~1, once and only while HEAD is that commit, keeps its changes staged."
	GitToolCommandDescription = "The whole command line, starting with git: a git add, mv, rm, commit or assigned-base merge command at the worktree root, or git reset --soft HEAD~1 for the service's WIP commit."
)

// The reasons the request history gives for a Git write the broker did not run.
const (
	GitWriteDeclinedReason = "The Git broker declined this Git write."
	CommitRefusedReason    = "The Git broker refused git commit: this worker runs with commit: never."
)

// CommitRefusal tells a worker started with commit: never that the broker
// refused a command that commits. It names the subcommand and the option.
func CommitRefusal() string {
	return "The Git broker refused `git commit`: this worker runs with commit: never (start option --commit never), " +
		"so it does not commit. Leave your changes in the worktree, staged or not; the coordinating agent commits them. " +
		"Nothing in this command ran. git add still works as a command of its own."
}

// CommitRefusedError is RunGit's refusal of a line that commits, for a worker
// started with commit: never.
type CommitRefusedError struct{}

func (e *CommitRefusedError) Error() string { return CommitRefusal() }

// GitRefusedError is RunGit's refusal of a command line the broker never
// runs. Nothing of the line ran.
type GitRefusedError struct{ reason string }

func (e *GitRefusedError) Error() string { return e.reason }

// DeclinedGit is what a worker is told when the broker declines a Git write
// it cannot run: the subcommand of the first Git write in command, then the
// guidance for the ones it supports.
func DeclinedGit(command string) string {
	if write := ShellGitWrite(command); write != "" {
		return "The Git broker declined " + write + ". " + gitGuidance(command)
	}
	return CommitGuidance
}

func gitGuidance(command string) string {
	segments, _ := scanShell(unwrapShell(command))
	for _, part := range segments {
		sub := gitSubcommand(part.words)
		if sub == "mv" || sub == "rm" {
			return "Use git " + sub + " [--] <paths inside the worktree>. " + CommitGuidance
		}
		if sub == "reset" {
			return ResetGuidance + " " + CommitGuidance
		}
		if slices.Contains([]string{"merge", "rebase", "cherry-pick"}, sub) {
			return "Only when the task requests it and commits are enabled, use git merge <base> with the base named in the worker charter, or git merge --abort for a pending merge. " + CommitGuidance
		}
	}
	return CommitGuidance
}

// RunGitReport supplies the model with the outcome when the adapter
// declines the runtime's original shell operation.
func RunGitReport(ctx context.Context, command, checkout string, metadata GitMetadata) string {
	report, _ := RunGitWithResult(ctx, command, checkout, metadata)
	return report
}

// RunGitWithResult runs the Git command once and returns the report for the
// model and the result for the request history. A run that stopped without a
// Git exit code has the report as its output and exit code 1.
func RunGitWithResult(ctx context.Context, command, checkout string, metadata GitMetadata) (string, GitRun) {
	result, err := RunGit(ctx, command, checkout, metadata)
	report := gitRunReport(command, result, err)
	if err != nil {
		result = GitRun{Output: report, ExitCode: 1}
	}

	return report, result
}

func gitRunReport(command string, result GitRun, err error) string {
	const runtimeStatus = "The runtime's declined/error status only means the runtime did not run the command itself."
	var refused *CommitRefusedError
	if errors.As(err, &refused) {
		return fmt.Sprintf("Better Orchestrator did not run the Git command. %s\nCommand: %q\n%v", runtimeStatus, command, refused)
	}
	if err != nil {
		return fmt.Sprintf("Better Orchestrator stopped without a final Git exit code. %s\nCommand: %q\n%v\n%s",
			runtimeStatus, command, err, gitGuidance(command))
	}

	outcome := "success"
	if result.ExitCode != 0 {
		outcome = "failure"
	}
	return fmt.Sprintf("Better Orchestrator ran the Git command. Git exit code %d (%s). %s\nCommand: %q. Do not repeat it.\nOutput:\n%s",
		result.ExitCode, outcome, runtimeStatus, command, result.Output)
}

// GitBrokerReport is the broker's result for a runtime that shows it as the
// command's own tool result (Claude Code's display command, ADR 0009): the
// report and the exit status to give it, Git's own or 1 if the broker
// stopped before Git finished.
func GitBrokerReport(command string, result GitRun, err error) (string, int) {
	var refused *CommitRefusedError
	if errors.As(err, &refused) {
		return fmt.Sprintf("%v\nCommand: %q\n", refused, command), 1
	}
	if err != nil {
		return fmt.Sprintf("Better Orchestrator's Git broker stopped without a final Git exit code.\nCommand: %q\n%v\n%s\n",
			command, err, gitGuidance(command)), 1
	}
	output := result.Output
	if output != "" && !strings.HasSuffix(output, "\n") {
		output += "\n"
	}
	return fmt.Sprintf("%s[Better Orchestrator ran %q through its Git broker on your branch: Git exit code %d.]\n",
		output, command, result.ExitCode), ExitStatus(result.ExitCode)
}

// RunGit validates the complete argv sequence before running any step. Only
// Git executes, without network access, with writes limited to the assigned
// branch metadata. The runtime cannot supply an executable or environment.
func RunGit(ctx context.Context, command, checkout string, recorded GitMetadata) (GitRun, error) {
	return RunGitUntil(ctx, ctx, command, checkout, recorded)
}

// RunGitUntil is RunGit that starts no further step of the line once next
// ended. The step that runs goes on until ctx ends.
func RunGitUntil(ctx, next context.Context, command, checkout string, recorded GitMetadata) (GitRun, error) {
	// A worker with commit: never keeps staging, but no line that commits
	// runs, not even its staging steps.
	if recorded.NoCommit && refusesCommit(command) {
		return GitRun{}, &CommitRefusedError{}
	}
	if runtime.GOOS != "darwin" {
		return GitRun{}, errors.New("own-branch commits outside the worker sandbox require macOS")
	}

	steps, err := validatedBrokerSteps(command, Scope{Checkout: checkout, GitWritePolicy: recorded.GitWritePolicy, NoCommit: recorded.NoCommit})
	if err != nil {
		return GitRun{}, err
	}

	result, _, err := runBrokerSteps(ctx, next, steps, checkout, recorded)
	return result, err
}

// runBrokerSteps runs validated steps in the worktree and returns the broker
// that ran them, for the results a step keeps.
func runBrokerSteps(ctx, next context.Context, steps []brokerStep, checkout string, recorded GitMetadata) (GitRun, *gitBroker, error) {
	metadata, err := WorktreeMetadata(checkout, recorded.CommonDir, recorded.GitDir, recorded.Branch)
	if err != nil {
		return GitRun{}, nil, err
	}

	metadata.GitWritePolicy = recorded.GitWritePolicy
	if nested := NestedRepository(checkout); nested != "" {
		return GitRun{}, nil, fmt.Errorf("the worktree contains the nested repository %s", nested)
	}
	afterNestedCheck()

	ctx, cancel := context.WithTimeout(ctx, RunTimeout)
	defer cancel()
	broker, err := newGitBroker(ctx, checkout, metadata)
	if err != nil {
		return GitRun{}, nil, err
	}

	if err := checkDriverConfig(broker.query); err != nil {
		return GitRun{}, nil, err
	}

	if err := broker.allowConfiguredInputReads(); err != nil {
		return GitRun{}, nil, err
	}

	result := GitRun{}
	for i, step := range steps {
		if i > 0 && steps[i-1].next == "&&" && result.ExitCode != 0 {
			continue
		}
		if next.Err() != nil && ctx.Err() == nil {
			return GitRun{}, nil, fmt.Errorf("the request was stopped, so the Git broker ran %d of the %d commands of this line", i, len(steps))
		}

		duringStep()
		result.ExitCode, err = broker.runStep(step)
		if err != nil {
			return GitRun{}, nil, err
		}
	}

	result.Output = broker.output.buffer.String()
	return result, broker, nil
}

func newGitBroker(ctx context.Context, checkout string, metadata GitMetadata) (*gitBroker, error) {
	git, profile, err := gitProfile(ctx, checkout, metadata)
	if err != nil {
		return nil, err
	}
	commandIn := func(ctx context.Context) func(string, []string) *exec.Cmd {
		return func(profile string, args []string) *exec.Cmd {
			return exec.CommandContext(ctx, sandboxExecutable, append([]string{"-p", profile, git}, args...)...)
		}
	}
	return &gitBroker{
		checkout: checkout, metadata: metadata, profile: profile,
		command: commandIn(ctx), commandIn: commandIn,
		env:    append(gitRunEnvironment(), "GIT_DIR="+metadata.GitDir, "GIT_COMMON_DIR="+metadata.CommonDir, "GIT_WORK_TREE="+checkout),
		output: &limitedWriter{new(bytes.Buffer)},
	}, nil
}

func validatedBrokerSteps(command string, scope Scope) ([]brokerStep, error) {
	segments, ok := gitShellSegments(command, scope.MessageTemp)
	if !ok {
		if reason := brokerRefusalReason(command, segments, scope); reason != "" {
			return nil, &GitRefusedError{reason}
		}
		return nil, &GitRefusedError{"the command cannot be run without a shell"}
	}

	steps, ok := brokerSteps(segments, scope)
	if !ok {
		if reason := brokerRefusalReason(command, segments, scope); reason != "" {
			return nil, &GitRefusedError{reason}
		}
		refused := refusedStep(segments, scope)
		if refused == "" {
			refused = "the command"
		}
		return nil, &GitRefusedError{fmt.Sprintf("the Git broker refused %s: only supported own-branch Git writes, "+
			"as foreground commands at the worktree root, can run through it", refused)}
	}
	return steps, nil
}

type gitBroker struct {
	checkout string
	metadata GitMetadata
	command  func(profile string, args []string) *exec.Cmd
	// commandIn makes command for another context: what a stopped step leaves
	// is looked at after its own ended.
	commandIn func(ctx context.Context) func(profile string, args []string) *exec.Cmd
	profile   string
	env       []string
	output    *limitedWriter
	stepState *brokerStepState
	// wipCommit is the commit a commitWIP step made, empty when it had nothing
	// to commit. wipCommitted is set once Git committed, wipHeadErr when it
	// could not name the commit afterwards.
	wipCommit    string
	wipCommitted bool
	// wipAuthors are the author and the committer of the WIP commit, set right
	// before its Git starts (keepWIPCommit).
	wipAuthors string
	wipHeadErr error
	// wipUncertain is set when Git was stopped and the branch has a new tip that
	// is not certainly the WIP commit.
	wipUncertain bool
	// wipRecordErr is why the commit could not be recorded for the worker to
	// dissolve (dissolveWIPCommit).
	wipRecordErr error
}

// Only paths returned by Git with includes disabled may extend the profile.
func (b *gitBroker) allowConfiguredInputReads() error {
	config, err := b.query([]string{"config", "--no-includes", "--type=path", "--null", "--get-regexp", `^core\.(excludesfile|attributesfile)$`}, 0, 1)
	if err != nil {
		return err
	}

	for _, entry := range strings.Split(config, "\x00") {
		_, path, ok := strings.Cut(entry, "\n")
		if !ok {
			continue
		}

		if filepath.IsAbs(path) {
			b.profile += "(allow file-read-data (literal " + strconv.Quote(filepath.Clean(path)) + "))\n"
		} else if !filepath.IsLocal(path) {
			return errors.New("a configured Git input leaves the worktree")
		}
	}

	return nil
}

// Ordinary Git writers respect index.lock while the broker works on its
// private copy. The process record and lock outlast this service if needed.
func (b *gitBroker) runStep(step brokerStep) (code int, err error) {
	state, lease, err := beginBrokerStep(b.metadata.GitDir)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, unlockBrokerState(lease)) }()
	state.process.Kind = step.kind
	b.stepState = state
	private := filepath.Join(b.metadata.GitDir, brokerIndex)
	savedEnv := b.env
	b.env = append(b.env, "GIT_INDEX_FILE="+private)
	defer func() {
		b.env, b.stepState = savedEnv, nil
		if state.running != nil {
			err = state.running
		} else {
			err = errors.Join(err, state.clear())
		}
	}()

	index := filepath.Join(b.metadata.GitDir, "index")
	file, err := os.OpenFile(private, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	if code, err := b.copyIndex(index, file); err != nil || code != 0 {
		return code, err
	}

	head, err := b.query([]string{"symbolic-ref", "HEAD"}, 0)
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(head) != "refs/heads/"+b.metadata.Branch {
		return 0, errors.New("the worktree is no longer on the assigned branch")
	}

	if step.kind == mergeBase {
		return b.merge(index, private)
	}

	var expected expectedCommit
	if step.commits() {
		expected = b.expectCommit(step)
	}
	code, err = b.execute(step)
	if state.running != nil {
		return 0, state.running
	}
	if code != 0 || err != nil {
		if !step.commits() {
			return code, err
		}
		stopped := b.lookAfterStop(expected, index, private)
		if state.running != nil {
			return 0, state.running
		}
		if step.kind == commitWIP && stopped.commit != "" {
			b.keepWIPCommit(step, stopped)
			return 0, nil
		}
		if stopped.notice != "" && err != nil {
			err = fmt.Errorf("%w; %s", err, stopped.notice)
		} else if stopped.notice != "" {
			b.output.appendNotice("Better Orchestrator: " + stopped.notice)
		}
		return code, err
	}

	if step.kind == abortMerge {
		// Keep the private index until the journal is cleared. Recovery can
		// repeat publication if the service dies after installing the copy.
		return code, publishMergeIndex(index, private)
	}
	if err := os.Rename(private, index); err != nil {
		return 0, fmt.Errorf("publish the worktree index: %w", err)
	}
	return code, err
}

// commits reports whether the step makes a commit of the index.
func (s brokerStep) commits() bool {
	switch s.kind {
	case finishMerge, stageTrackedAndCommit, commitIndex, commitWIP:
		return true
	default:
		return false
	}
}

// tip is the commit of HEAD, or "" on a branch without one.
func (b *gitBroker) tip() (string, error) {
	tip, err := b.query([]string{"rev-parse", "--verify", "--quiet", "HEAD^{commit}"}, 0, 1)
	return strings.TrimSpace(tip), err
}

// parents are the parents of a commit, in their order.
func (b *gitBroker) parents(commit string) ([]string, error) {
	parents, err := b.query([]string{"rev-parse", commit + "^@"}, 0)
	return strings.Fields(parents), err
}

// expectedCommit is what a commit step does to the branch: from the tip before
// to a commit with exactly these parents. err is why that is not known.
type expectedCommit struct {
	before  string
	parents []string
	err     error
}

func (b *gitBroker) expectCommit(step brokerStep) (expected expectedCommit) {
	if expected.before, expected.err = b.tip(); expected.err != nil || expected.before == "" {
		return expected
	}
	if step.amend {
		expected.parents, expected.err = b.parents(expected.before)
		return expected
	}
	expected.parents = []string{expected.before}
	merged, err := os.ReadFile(filepath.Join(b.metadata.GitDir, "MERGE_HEAD"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		expected.err = err
	}
	expected.parents = append(expected.parents, strings.Fields(string(merged))...)
	return expected
}

// stoppedCommit is what a commit step left that did not succeed: the new tip
// if it moved the branch, whether the index of that commit is the worktree's
// now, and what the caller should know.
type stoppedCommit struct {
	commit    string
	published bool
	notice    string
	// text is the commit's author, committer and message (commitText).
	text string
}

// stopRepairLimit bounds lookAfterStop.
const stopRepairLimit = 10 * time.Second

// lookAfterStop handles a commit step that did not succeed although Git moved
// the branch: a Git that is killed right after that. Without the private index,
// the worktree's own would show the commit's changes as staged to be undone. It
// becomes the worktree's index if the new tip is the commit the step makes, by
// all its parents and its content; otherwise the notice says what to do. The
// caller holds index.lock.
func (b *gitBroker) lookAfterStop(expected expectedCommit, index, lockPath string) (stopped stoppedCommit) {
	looker := *b
	if b.commandIn != nil {
		// The context of the step has usually ended.
		ctx, cancel := context.WithTimeout(context.Background(), stopRepairLimit)
		defer cancel()
		looker.command = b.commandIn(ctx)
	}
	after, err := looker.tip()
	if err == nil {
		err = expected.err
	}
	if err != nil {
		return stoppedCommit{notice: "Git did not finish, and the Git broker could not look whether the commit was made; check git log and git status before you commit again"}
	}
	if after == "" || after == expected.before {
		return stoppedCommit{}
	}

	parents, err := looker.parents(after)
	if err == nil && !slices.Equal(parents, expected.parents) {
		err = errors.New("it has other parents")
	}
	if err == nil {
		err = looker.compareIndex(after)
	}
	if err == nil {
		err = os.Rename(lockPath, index)
	}
	if err != nil {
		return stoppedCommit{commit: after, notice: "Git was stopped after the branch moved to " + after + ", and the index does not belong to that commit, " +
			"so git status can show its changes as staged to be undone; run git add on the files of the commit before you commit again"}
	}
	stopped = stoppedCommit{commit: after, published: true, notice: "Git was stopped after it had made the commit " + after + "; the index belongs to that commit"}
	// Without it the commit only stays unclaimed.
	stopped.text, _ = looker.query([]string{"log", "-1", "--no-show-signature", "--format=%an <%ae>%n%cn <%ce>%n%B", after}, 0)
	return stopped
}

func (b *gitBroker) compareIndex(head string) error {
	_, err := b.query([]string{"diff-index", "--cached", "--quiet", "--ita-invisible-in-index", "--ignore-submodules=none", head}, 0)
	return err
}

// commitText is what lookAfterStop reads of a commit with these authors (the
// author and the committer, a line each) and message.
func commitText(authors, message string) string {
	return authors + "\n" + strings.TrimSpace(message)
}

// authors are the author and the committer of a commit Git makes now, a line
// each, or "" when Git does not say.
func (b *gitBroker) authors() string {
	var lines []string
	for _, name := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		identity, err := b.query([]string{"var", name}, 0)
		end := strings.LastIndex(identity, ">")
		if err != nil || end < 0 {
			return ""
		}
		lines = append(lines, identity[:end+1])
	}
	return strings.Join(lines, "\n")
}

func (b *gitBroker) copyIndex(index string, lock *os.File) (int, error) {
	current, err := os.Open(index)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := lock.Close(); err != nil {
			return 0, err
		}
		return b.run([]string{"read-tree", "--empty"}, nil, io.Discard, b.output)
	case err != nil:
		lock.Close()
		return 0, fmt.Errorf("open the worktree index: %w", err)
	default:
		_, err = io.Copy(lock, current)
		current.Close()
		if err = errors.Join(err, lock.Close()); err != nil {
			return 0, err
		}
	}
	return 0, nil
}

func (b *gitBroker) execute(step brokerStep) (int, error) {
	switch step.kind {
	case finishMerge:
		if _, err := b.checkMerge(); err != nil {
			return 0, err
		}
		return b.commit(brokerStep{args: []string{"commit", "--no-edit"}})
	case abortMerge, stageWorktreePaths:
		rules, err := b.metadata.checkoutWriteRules(b.checkout, step.kind)
		if err != nil {
			return 0, err
		}
		writer := *b
		writer.profile += rules
		if step.kind == abortMerge {
			merge, err := writer.checkMerge()
			if err != nil {
				return 0, err
			}
			if err := writer.prepareInterruptedAbort(); err != nil {
				return 0, err
			}
			writer.stepState.process.Merge = merge
			code, err := writer.run([]string{"merge", "--abort"}, nil, writer.output, writer.output)
			if err == nil && code == 0 {
				writer.removeMergeParents()
			}
			return code, err
		}
		return writer.stage(step.args)
	case stagePaths:
		return b.stage(step.args)
	case stageTrackedAndCommit:
		if code, err := b.stage([]string{"add", "--update"}); err != nil || code != 0 {
			return code, err
		}
		return b.commit(step)
	case commitIndex:
		return b.commit(step)
	case commitWIP:
		return b.commitWorktreeAsWIP(step)
	case resetWIP:
		return b.dissolveWIPCommit()
	default:
		return 0, errors.New("unknown Git broker step")
	}
}

// Ask Git which indexed sources the command selects before it can move or
// unlink any worktree files. rm uses pathspecs and mv uses literal paths.
func (b *gitBroker) checkWorktreeGitlinks(args, links []string) error {
	if len(links) == 0 {
		return nil
	}

	paths := args[slices.Index(args, "--")+1:]
	query := []string{"ls-files", "--stage", "-z", "--"}
	if args[0] == "mv" {
		query = append([]string{"--literal-pathspecs"}, query...)
		dest := paths[len(paths)-1]
		paths = paths[:len(paths)-1]
		if err := b.checkMoveDestinations(dest, paths, links); err != nil {
			return err
		}
	}
	listing, err := b.query(append(query, paths...), 0)
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(listing, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			return errors.New("the broker cannot move or remove gitlinks")
		}
	}
	return nil
}

func (b *gitBroker) checkMoveDestinations(dest string, sources, links []string) error {
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(b.checkout, dest)
	}
	dest = filepath.Clean(dest)
	resolved, err := resolveExisting(dest)
	if err != nil {
		return err
	}
	info, err := os.Stat(resolved)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	for _, source := range sources {
		target, resolvedTarget := dest, resolved
		if info != nil && info.IsDir() {
			target = filepath.Join(dest, filepath.Base(source))
			resolvedTarget = filepath.Join(resolved, filepath.Base(source))
		}
		for _, entry := range links {
			_, name, _ := strings.Cut(entry, "\t")
			link := filepath.Join(b.checkout, name)
			if pathsOverlapping(link, target) || pathsOverlapping(link, resolvedTarget) {
				return errors.New("the move destination overlaps a gitlink")
			}
		}
	}
	return nil
}

func (b *gitBroker) stage(args []string) (int, error) {
	before, err := b.gitlinks()
	if err != nil {
		return 0, err
	}

	if args[0] == "mv" || args[0] == "rm" {
		if err := b.checkWorktreeGitlinks(args, before); err != nil {
			return 0, err
		}
	}
	code, err := b.run(args, nil, b.output, b.output)
	if err != nil || code != 0 {
		return code, err
	}

	after, err := b.gitlinks()
	if err != nil {
		return 0, err
	}
	if !slices.Equal(after, before) {
		return 0, errors.New("the staged gitlinks could not be verified; the worktree index was preserved")
	}
	return 0, nil
}

func (b *gitBroker) gitlinks() ([]string, error) {
	listing, err := b.query([]string{"ls-files", "--stage", "-z"}, 0)
	if err != nil {
		return nil, err
	}

	var links []string
	for _, entry := range strings.Split(listing, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			links = append(links, entry)
		}
	}
	return links, nil
}

func (b *gitBroker) commit(step brokerStep) (int, error) {
	_, statErr := os.Lstat(filepath.Join(b.metadata.GitDir, "MERGE_HEAD"))
	var merge *brokerMergeRecord
	if statErr == nil {
		var err error
		if merge, err = b.checkMerge(); err != nil {
			return 0, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return 0, statErr
	}
	var message *os.File
	if step.messageFile != "" {
		var err error
		temp := b.metadata.MessageTemp
		if temp.Path() != "" && filepath.IsAbs(step.messageFile) && within(temp.Path(), step.messageFile) {
			message, err = temp.openMessage(step.messageFile)
		} else {
			message, err = openCommitMessage(b.checkout, step.messageFile)
		}
		if err != nil {
			return 0, fmt.Errorf("cannot read commit message: %w; use git commit -m 'message' or -F with a readable file in the worktree or $TMPDIR", err)
		}
		defer message.Close()
	}

	var stderr bytes.Buffer
	if b.stepState != nil {
		before, err := b.tip()
		if err != nil {
			return 0, err
		}
		b.stepState.process.Before = &before
		if b.stepState.process.Merge == nil {
			b.stepState.process.Merge = merge
		}
	}
	committer := *b
	committer.profile += b.metadata.mergeCleanupRules()
	code, err := committer.run(step.args, message, b.output, &limitedWriter{&stderr})
	if err != nil || code != 0 {
		b.output.Write(stderr.Bytes())
		return code, err
	}

	if statErr == nil {
		b.removeMergeParents()
	}
	b.writeCommitNotices(stderr.String())
	return 0, nil
}

func (b *gitBroker) writeCommitNotices(stderr string) {
	// Git can try to lock packed-refs to clean up AUTO_MERGE after
	// committing. Drop only that exact diagnostic on success.
	notice := "error: Unable to create '" + filepath.Join(b.metadata.CommonDir, "packed-refs.lock") + "': Operation not permitted\n"
	for line := range strings.SplitAfterSeq(stderr, "\n") {
		if line != notice {
			io.WriteString(b.output, line)
		}
	}
}

func (b *gitBroker) query(args []string, allowedCodes ...int) (string, error) {
	var stdout, stderr bytes.Buffer
	code, err := b.run(args, nil, &stdout, &limitedWriter{&stderr})
	if err != nil {
		return "", err
	}
	if !slices.Contains(allowedCodes, code) {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			detail = ": " + detail
		}
		return "", fmt.Errorf("git %s failed with exit code %d%s", args[0], code, detail)
	}
	return stdout.String(), nil
}

func (b *gitBroker) run(args []string, stdin *os.File, stdout, stderr io.Writer) (int, error) {
	process := b.command(b.profile, args)
	// Give Git time to release the locks it owns on cancellation.
	process.Cancel = func() error { return process.Process.Signal(syscall.SIGTERM) }
	process.WaitDelay = 2 * time.Second
	process.Dir = b.checkout
	process.Env = b.env
	if stdin != nil {
		process.Stdin = stdin
	}
	process.Stdout, process.Stderr = stdout, stderr
	var err error
	if b.stepState != nil {
		err = b.stepState.run(process)
	} else {
		err = process.Run()
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal()), nil
		}
		return exit.ExitCode(), nil
	case err != nil:
		return 0, fmt.Errorf("run git in the worker sandbox: %w", err)
	}
	return 0, nil
}

// Pin the input below the checkout even if the worker swaps a symlink
// between classification and execution. A FIFO must not stall the service.
func openCommitMessage(checkout, path string) (*os.File, error) {
	if filepath.IsAbs(path) {
		relative, err := filepath.Rel(checkout, path)
		if err != nil {
			return nil, err
		}
		path = relative
	}

	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	return readMessageFile(root, path)
}

func (d PrivateDir) openMessage(path string) (*os.File, error) {
	root, err := os.OpenRoot(d.Path())
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(info, d.info) {
		return nil, errors.New("the private temporary directory changed")
	}
	relative, err := filepath.Rel(d.Path(), path)
	if err != nil {
		return nil, err
	}
	return readMessageFile(root, relative)
}

func readMessageFile(root *os.Root, path string) (*os.File, error) {
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		file.Close()
		return nil, errors.New("the commit message must be a regular file with one link inside the worktree or private temporary directory")
	}
	return file, nil
}

func gitRunEnvironment() []string {
	env := []string{"PATH=/usr/bin:/bin", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=false"}
	for _, name := range []string{
		"HOME", "XDG_CONFIG_HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ",
		"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_AUTHOR_DATE",
		"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_COMMITTER_DATE",
	} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env, ScopedGitEnvironment()...)
}

// gitProfile resolves the Git executable and builds the initial Git broker
// profile. allowConfiguredInputReads adds literal ignore and attribute files.
func gitProfile(ctx context.Context, checkout string, metadata GitMetadata) (string, string, error) {
	rules, err := metadata.Rules()
	if err != nil {
		return "", "", err
	}
	// /usr/bin/git is a launcher on macOS. Resolve the developer tool
	// outside the worker's environment; only that executable may run.
	locate := exec.CommandContext(ctx, "/usr/bin/xcrun", "--find", "git")
	locate.Dir = "/"
	locate.Env = []string{"PATH=/usr/bin:/bin", "xcrun_nocache=1"}
	path, err := locate.Output()
	if err != nil {
		return "", "", fmt.Errorf("locate the developer tools' git: %w", err)
	}
	git, err := filepath.EvalSymlinks(strings.TrimSpace(string(path)))
	if err != nil {
		return "", "", err
	}

	// The runtime can change a worktree path after classification. Keep Git
	// from following it into another worker's state or unrelated user files.
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	config := os.Getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}
	var reads []string
	for _, dir := range []string{checkout, metadata.CommonDir, filepath.Dir(filepath.Dir(git)), "/System/Library", "/usr/lib", "/usr/share"} {
		reads = append(reads, "(subpath "+strconv.Quote(dir)+")")
	}
	// Apple Git reads the root directory during startup. A literal grants
	// access to that directory alone.
	for _, path := range []string{"/", "/dev/null", "/dev/urandom", "/dev/random", "/private/etc/gitconfig",
		filepath.Join(home, ".gitconfig"), filepath.Join(config, "git", "config"),
		filepath.Join(config, "git", "ignore"), filepath.Join(config, "git", "attributes")} {
		reads = append(reads, "(literal "+strconv.Quote(path)+")")
	}

	profile := `(version 1)
(allow default)
(deny network*)
(deny process-fork)
(deny process-exec*)
(allow process-exec* (literal ` + strconv.Quote(git) + `))
(deny file-read-data)
(allow file-read-data ` + strings.Join(reads, " ") + `)
(deny file-write*)
(allow file-write* (literal "/dev/null"))
` + ProcessRules() + rules
	return git, profile, nil
}

type limitedWriter struct{ buffer *bytes.Buffer }

// Keep recovery instructions visible even after Git fills the output limit.
func (w *limitedWriter) appendNotice(notice string) {
	line := "\n" + notice + "\n"
	w.buffer.Truncate(min(w.buffer.Len(), max(0, outputLimit-len(line))))
	io.WriteString(w, line)
}

func (w *limitedWriter) Write(data []byte) (int, error) {
	if room := outputLimit - w.buffer.Len(); room > 0 {
		w.buffer.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}
