package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// A check is a list of shell commands, set on a writing worker with
// --check, that the service runs itself in the host sandbox after each of
// the worker's requests completes and before any review starts. A failed
// check goes back to the writer as a correction within the correction
// rounds; the review starts only after a passing check.
const (
	// DefaultCheckTimeout is the time limit of each check command. A
	// command that runs longer ends as failed and timed out.
	DefaultCheckTimeout = 10 * time.Minute
	// CheckOutputLimit is the most output of one command the service keeps
	// (stdout and stderr together). The command is not stopped for it; the
	// output ends with a notice, and the exit code still decides.
	CheckOutputLimit = 4 << 20
	// CheckTailLines and CheckTailBytes limit the output a request records
	// and a correction quotes: the last lines, at most that many bytes.
	CheckTailLines = 40
	CheckTailBytes = 8 << 10

	// MaxCheckCommands and MaxCheckCommandBytes limit a worker's list.
	MaxCheckCommands     = 8
	MaxCheckCommandBytes = 2048

	checkRunning = "running"
	checkPassed  = "passed"
	checkFailed  = "failed"
	// checkError means the service could not run a command, for a reason
	// the writer cannot fix.
	checkError = "error"
	// checkSkipped means the service did not run the check, because the
	// worktree must stay untouched meanwhile; the request is not reviewed.
	checkSkipped = "skipped"

	// Stop reasons of a correction loop whose latest check did not pass.
	correctionCheckFailed  = "check failed"
	correctionCheckError   = "check could not run"
	correctionCheckSkipped = "check skipped"
	// correctionCheckWorktree stops a loop whose writer, after a failed
	// check, found the worktree changed by something else than itself.
	correctionCheckWorktree = "worktree changed after the failed check"

	// maxChangedPaths limits the paths a check names as changed.
	maxChangedPaths = 20

	// checkDirectoriesParent holds the host sandbox directories of a check,
	// where the writer's own host sandbox directories are.
	checkDirectoriesParent = "/private/tmp"
)

// CheckRun is the outcome of a request's check: each command that ran, in
// order. A check stops at its first command that does not pass.
type CheckRun struct {
	// Revision is present only when both observations across the commands
	// identified the same checkout. A later finish cannot supply this proof.
	Revision RequestRevision `json:"revision,omitzero"`
	// Status is running, passed, failed, error, skipped, canceled or
	// interrupted.
	Status   string               `json:"status"`
	Commands []CheckCommandResult `json:"commands,omitempty"`
	// Error says why the service could not run the check (status error) or
	// did not run it (status skipped).
	Error string `json:"error,omitempty"`
	// ChangedPaths are the worktree paths the commands changed: a check
	// must not rewrite files, and its build output must be ignored by Git.
	// A directory of new files appears as the directory. The check failed.
	ChangedPaths []string `json:"changed_paths,omitempty"`
}

// CheckCommandResult is one command of a check.
type CheckCommandResult struct {
	Case       *RequiredCaseResult `json:"required_case,omitempty"`
	Command    string              `json:"command"`
	ExitCode   int                 `json:"exit_code"`
	DurationMS int64               `json:"duration_ms"`
	// TimedOut says the service ended the command at its time limit.
	TimedOut bool `json:"timed_out,omitempty"`
	// Output is the last lines of stdout and stderr, at most CheckTailBytes.
	Output          string `json:"output,omitempty"`
	OutputTruncated bool   `json:"output_truncated,omitempty"`
	// Denials are the operations the host sandbox refused and reported.
	Denials []string `json:"denials,omitempty"`
}

func (c *CheckRun) snapshot() *CheckRun {
	if c == nil {
		return nil
	}
	copy := *c
	copy.Commands = slices.Clone(c.Commands)
	copy.ChangedPaths = slices.Clone(c.ChangedPaths)
	for i := range copy.Commands {
		copy.Commands[i].Case = clonePtr(copy.Commands[i].Case)
		copy.Commands[i].Denials = slices.Clone(copy.Commands[i].Denials)
	}
	return &copy
}

// withoutPassedOutput drops the output of the commands that passed, which
// nobody needs, when a status has to stay small.
func (c *CheckRun) withoutPassedOutput() *CheckRun {
	c = c.snapshot()
	if c == nil {
		return nil
	}
	for i := range c.Commands {
		if !c.Commands[i].Failed() {
			c.Commands[i].Output = ""
		}
	}
	return c
}

// withShortOutput keeps only the last limit bytes of each command's output.
func (c *CheckRun) withShortOutput(limit int) *CheckRun {
	c = c.snapshot()
	if c == nil {
		return nil
	}
	for i := range c.Commands {
		if output := c.Commands[i].Output; len(output) > limit {
			output = output[len(output)-limit:]
			for len(output) > 0 && !utf8.RuneStart(output[0]) {
				output = output[1:]
			}
			c.Commands[i].Output = "[earlier output omitted]\n" + output
		}
	}
	return c
}

// notRun reports that the service could not run the check, or did not run
// it, for a reason the writer cannot fix.
func (c *CheckRun) notRun() bool {
	return c != nil && (c.Status == checkError || c.Status == checkSkipped)
}

// omitCheckDetails keeps the configured shell and its arguments in detail
// views. A running check still shows the command number and total.
func (w *Worker) omitCheckDetails() {
	if len(w.CheckCommands)+len(w.RequiredCases) > 0 && strings.HasPrefix(w.LatestActivity, "Running check ") {
		w.LatestActivity, _, _ = strings.Cut(w.LatestActivity, ":")
	}
	w.RequiredCases = nil
	w.CheckCommands = nil
}

// Warning is the short status shown when a completed request cannot be
// accepted without investigating its check.
func (c *CheckRun) Warning() string {
	if !c.blocksReview() {
		return ""
	}
	return "check " + c.Status
}

// blocksReview reports that the check did not pass, so no review starts.
func (c *CheckRun) blocksReview() bool {
	return c.notRun() || (c != nil && c.Status == checkFailed)
}

// blockText names a check that blocks the review in the places that say so.
type blockText struct {
	// stopReason is the stop reason of a correction loop whose request has
	// this check.
	stopReason string
	// label starts the one-line description of the check.
	label string
	// note says what became of the check when another reason stopped the loop.
	note string
}

func (c *CheckRun) blockText() blockText {
	switch c.Status {
	case checkError:
		return blockText{correctionCheckError, "Check could not run", "the check could not run"}
	case checkSkipped:
		return blockText{correctionCheckSkipped, "Check skipped", "the check was skipped"}
	}
	return blockText{correctionCheckFailed, "Check failed", "the check failed"}
}

func (c *CheckRun) stopReason() string { return c.blockText().stopReason }

// stoppedNote says why the review did not run, for a loop that stopped for
// another reason after the check did not pass.
func (c *CheckRun) stoppedNote() string { return c.blockText().note }

func isCheckStopReason(reason string) bool {
	switch reason {
	case correctionCheckFailed, correctionCheckError, correctionCheckSkipped, correctionCheckWorktree:
		return true
	}
	return false
}

// ChangedSummary names the paths the check changed.
func (c *CheckRun) ChangedSummary() string {
	return "the check changed the worktree: " + strings.Join(c.ChangedPaths, ", ")
}

// changedText is ChangedSummary with what the writer must do about it.
func (c *CheckRun) changedText() string {
	return c.ChangedSummary() + "; build output must be ignored by Git, and a check must not rewrite files"
}

// failure is the command that did not pass, or nil.
func (c *CheckRun) failure() *CheckCommandResult {
	if c == nil {
		return nil
	}
	for i := range c.Commands {
		if c.Commands[i].Failed() {
			return &c.Commands[i]
		}
	}
	return nil
}

// Failed also checks the independent comparison, even on a zero exit.
func (r CheckCommandResult) Failed() bool {
	return r.TimedOut || r.ExitCode != 0 || r.Case != nil && (r.Case.Status != checkPassed || r.OutputTruncated || r.Case.Expected != r.Case.Actual)
}

// Outcome says how the command ended, such as "exit 1".
func (r CheckCommandResult) Outcome() string {
	if r.TimedOut {
		return fmt.Sprintf("timed out (exit %d)", r.ExitCode)
	}
	if r.Case != nil && r.Failed() {
		return fmt.Sprintf("required case %q, input %q: expected %q, got %q (exit %d)", r.Case.Version, r.Case.Input, r.Case.Expected, r.Case.Actual, r.ExitCode)
	}
	return fmt.Sprintf("exit %d", r.ExitCode)
}

// summary names the command and how it ended. A limit above zero is the time
// limit a timed out command hit.
func (r CheckCommandResult) summary(limit time.Duration) string {
	if r.TimedOut && limit > 0 {
		return fmt.Sprintf("%s, timed out after %s (exit %d)", r.Command, limit, r.ExitCode)
	}
	return r.Command + ", " + r.Outcome()
}

// Describe is one line for a request that shows its check.
func (c *CheckRun) Describe() string {
	switch {
	case c == nil:
		return ""
	case c.notRun():
		return c.blockText().label + ": " + c.Error
	case c.Status == checkFailed:
		if failure := c.failure(); failure != nil {
			return c.blockText().label + ": " + failure.summary(0)
		}
		if len(c.ChangedPaths) > 0 {
			return c.blockText().label + ": " + c.changedText()
		}
	}
	return fmt.Sprintf("Check %s", c.Status)
}

// ReplyNotice is the extra text for a check that failed or did not run.
func (c *CheckRun) ReplyNotice() string {
	if !c.blocksReview() {
		return ""
	}
	notice := "\n\n[" + c.Describe()
	if failure := c.failure(); failure != nil && failure.Output != "" {
		notice += "\n" + failure.Output
	}
	return notice + "\n]"
}

// correctionText is the failure as the writer gets it.
func (c *CheckRun) correctionText(limit time.Duration) string {
	failure := c.failure()
	if failure == nil {
		if len(c.ChangedPaths) > 0 {
			return "The check failed: " + c.changedText() + ". If you edited the worktree while the check ran, those edits are among the paths."
		}
		return "The check failed."
	}
	text := "The check failed: " + failure.summary(limit) + "."
	if failure.Output != "" {
		text += "\n\nLast lines of its output:\n" + failure.Output
	}
	if len(failure.Denials) > 0 {
		text += "\n\nThe host sandbox refused: " + strings.Join(failure.Denials, "; ") + "."
	}
	if len(c.ChangedPaths) > 0 {
		text += "\n\nAlso, " + c.changedText() + "."
	}
	return text
}

// SetCheckTimeout changes the time limit of each check command. Zero or less
// restores DefaultCheckTimeout.
func (s *Service) SetCheckTimeout(limit time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = DefaultCheckTimeout
	}
	s.checkTimeout = limit
}

// normalizeCheckCommands trims the commands and refuses an unusable list.
func normalizeCheckCommands(commands []string) ([]string, error) {
	if len(commands) > MaxCheckCommands {
		return nil, fmt.Errorf("a check takes at most %d commands", MaxCheckCommands)
	}
	var result []string
	if commands != nil {
		result = make([]string, 0, len(commands))
	}
	for _, command := range commands {
		command = strings.TrimSpace(command)
		switch {
		case command == "":
			return nil, errors.New("a check command must not be empty")
		case len(command) > MaxCheckCommandBytes:
			return nil, fmt.Errorf("a check command takes at most %d bytes", MaxCheckCommandBytes)
		case strings.ContainsRune(command, 0):
			return nil, errors.New("a check command must not contain a NUL byte")
		}
		result = append(result, command)
	}
	return result, nil
}

// checkDecision says what happens to a request's check.
type checkDecision struct {
	run bool
	// skipped is the reason a check that is due is not run; the request is
	// not reviewed then.
	skipped string
	// interrupted says the service is stopping: the request stays unfinished.
	interrupted bool
}

// checkDecisionLocked decides whether the request's check runs now. A check
// runs only for a completed turn of a writing worker that still owns its
// worktree: never for a canceled or failed request, or a restarted one (its
// worktree goes to the new worker), or a worker being closed or removed. It
// is skipped, with a reason, while a correction hold is pending, because the
// worktree must stay untouched then. When the service is stopping, the
// request stays unfinished and recovery marks it interrupted.
func (s *Service) checkDecisionLocked(run *workerRun, request *requestRun, runError error) checkDecision {
	w := run.worker
	switch {
	case len(w.CheckCommands)+len(w.RequiredCases) == 0 || w.Role != writing || w.ReviewOf != "":
		return checkDecision{}
	case request.request.Check != nil:
		// It ran already: a second capture of the same request.
		return checkDecision{}
	case runError != nil || request.isCanceled():
		return checkDecision{}
	case w.Worktree == nil || w.WorktreeRemoved || w.Closed || w.WorktreeHandedTo != "" || s.removing[w.Worktree.Path]:
		return checkDecision{}
	case request.restart != nil || run.restarting != nil:
		return checkDecision{}
	case s.context.Err() != nil:
		return checkDecision{interrupted: true}
	case s.correctionHoldPendingLocked(run):
		return checkDecision{skipped: "a correction of this worker waits for dismissals and the worktree stays untouched until it starts, so the request was not reviewed on unchecked code"}
	default:
		return checkDecision{run: true}
	}
}

// checkLimitLocked is the time limit of each check command.
func (s *Service) checkLimitLocked() time.Duration {
	return cmp.Or(s.checkTimeout, DefaultCheckTimeout)
}

// correctionHoldPendingLocked reports that a correction of one of the
// worker's requests waits for dismissals. The check stays out of the
// worktree meanwhile.
func (s *Service) correctionHoldPendingLocked(run *workerRun) bool {
	for _, id := range run.worker.RequestIDs {
		if request := s.requests[id]; request != nil {
			if loop := request.request.Correction; loop != nil && loop.StopReason == "" && !loop.StartsAt.IsZero() {
				return true
			}
		}
	}
	return false
}

// checkOutcome is what runChecks leaves for the capture of the request's
// finished state.
type checkOutcome struct {
	// interrupted: the service stopped; the request must not finish.
	interrupted bool
	// revision, when set, is the finished revision of the request: the one
	// taken before the check, or after it when the check changed the
	// worktree.
	revision *RequestRevision
}

// runChecks runs the worker's check after a request's turn, before the
// request's final revision is captured. It records the outcome on the request
// and holds the request open meanwhile. It runs commands in the host sandbox
// like the writer's own, one after the other, and stops at the first that
// does not pass. A check never commits and must not change the worktree: the
// revision, and the files Git sees, are read before and after, and a check
// that changed them fails and names the paths. Build output belongs in files
// Git ignores.
func (s *Service) runChecks(run *workerRun, request *requestRun, runError error) checkOutcome {
	s.mu.Lock()
	decision := s.checkDecisionLocked(run, request, runError)
	switch {
	case decision.skipped != "":
		request.request.Check = &CheckRun{Status: checkSkipped, Error: decision.skipped}
	case decision.run:
		request.request.Check = &CheckRun{Status: checkRunning}
		stopSilenceWatchLocked(run, request)
		// A service that ends during the check must still know of it, so that
		// the restored request says its check was interrupted.
		if err := s.checkpoint(&request.request); err != nil {
			log.Printf("record the running check of request %s: %v", request.request.RequestID, err)
		}
	}
	if !decision.run {
		s.mu.Unlock()
		return checkOutcome{interrupted: decision.interrupted}
	}
	w := run.worker
	limit := s.checkLimitLocked()
	check := request.request.Check
	s.mu.Unlock()

	ctx, cancel := context.WithCancel(s.context)
	defer cancel()
	stop := context.AfterFunc(request.cancelContext, cancel)
	defer stop()

	descriptor := s.workerDescriptor(w)
	dirs, err := sandbox.NewHostDirs(checkDirectoriesParent, sandbox.RuntimeDirectoryPrefix+"check-")
	if err != nil {
		s.finishCheck(check, checkError, err.Error())
		return checkOutcome{}
	}
	defer dirs.Remove()
	dirs.HostAccess = descriptor.HostAccess()
	release, err := s.recordCheckProcesses(run, w, dirs)
	if err != nil {
		s.finishCheck(check, checkError, err.Error())
		return checkOutcome{}
	}
	// Deferred after the removal, so the first release runs while the
	// directories that name the processes still stand. A later retry makes
	// them again and removes them (recordCheckProcesses).
	defer release()

	before := readWorktreeState(ctx, w)
	if s.runCheckCommands(ctx, run, request, check, dirs, w, before.revision, limit) {
		return checkOutcome{interrupted: true}
	}

	s.mu.Lock()
	status := check.Status
	s.mu.Unlock()
	if status != checkRunning && status != checkFailed {
		return checkOutcome{}
	}

	// Compare the worktree with its state before the check.
	revision := before.revision
	after := readWorktreeState(ctx, w)
	var changed []string
	if before.comparable() && after.comparable() && !before.revision.sameCapture(after.revision) {
		changed = before.changedPaths(after)
		revision = after.revision
	}

	stable := before.comparable() && after.comparable() && before.revision.exactMatch(after.revision) == "verified" &&
		maps.Equal(before.entries, after.entries)
	s.mu.Lock()
	defer s.mu.Unlock()
	if stable {
		check.Revision = before.revision
	}
	if len(changed) > 0 {
		check.ChangedPaths, check.Status = changed, checkFailed
	} else if check.Status == checkRunning {
		check.Status = checkPassed
	}
	if !before.comparable() {
		return checkOutcome{}
	}
	return checkOutcome{revision: &revision}
}

// recordCheckProcesses records the check's sandbox before its first command
// runs, as a runtime records its own (runtimeowner): the commands of a service
// that ended during the check still run in the worktree, and the next service
// ends them before anything else uses it. release removes the record once
// nothing of the check runs; until then the worktree stays held. Where it
// fails, each later settling of the worktree tries again, after dirs were
// removed: the record's settling makes them again to look for the processes,
// and a retry that succeeds removes them once more.
func (s *Service) recordCheckProcesses(run *workerRun, w Worker, dirs sandbox.HostDirs) (release func(), err error) {
	// The host sandbox runs commands on macOS only, and only there can its
	// processes be found.
	if runtime.GOOS != "darwin" {
		return func() {}, nil
	}
	// The commands may write their temporary directory and not this one, which
	// tells their sandbox apart from every other one.
	protected := filepath.Join(dirs.Root, "protected")
	if err := os.Mkdir(protected, 0700); err != nil {
		return nil, fmt.Errorf("record the check's processes: %w", err)
	}
	marker := runtimeowner.Marker{Writable: dirs.Temp.Path(), Protected: protected}
	attempt, err := runtimeowner.Begin(runtimeowner.Directory(s.stateDir, w.ID), "check", &marker, false)
	if err != nil {
		return nil, fmt.Errorf("record the check's processes: %w", err)
	}
	s.mu.Lock()
	releaseIfEnded := s.releaseCheck
	s.mu.Unlock()
	if releaseIfEnded == nil {
		releaseIfEnded = (*runtimeowner.Attempt).ReleaseIfEnded
	}
	return func() {
		if err := releaseIfEnded(attempt); err != nil {
			log.Printf("worker %s: end the check's processes: %v", w.ID, err)
			s.mu.Lock()
			defer s.mu.Unlock()
			run.addLeftoversLocked(func(context.Context) error {
				if err := releaseIfEnded(attempt); err != nil {
					return err
				}
				dirs.Remove()
				return nil
			})
		}
	}, nil
}

// runCheckCommands runs the commands one after the other in the host sandbox
// and records each result on check, until one does not pass, the request is
// canceled or the service stops. It reports that the service stopped.
func (s *Service) runCheckCommands(ctx context.Context, run *workerRun, request *requestRun, check *CheckRun, dirs sandbox.HostDirs, w Worker, revision RequestRevision, limit time.Duration) (interrupted bool) {
	steps := checkInvocations(w.CheckCommands, w.RequiredCases)
	for i, step := range steps {
		command := step.command
		// Every check command is heavy. The slot comes first, so the wait
		// never counts toward the command's time limit.
		hold, waitErr := s.takeHeavySlot(ctx, run, request)
		if waitErr != nil {
			s.mu.Lock()
			switch {
			case request.isCanceled():
				check.Status = canceled
			case s.context.Err() != nil:
				interrupted = true
			default:
				check.Status, check.Error = checkError, fmt.Sprintf("%s: wait for a heavy-command slot: %v", command, waitErr)
			}
			s.mu.Unlock()
			break
		}

		s.mu.Lock()
		filter := request.output.Filter
		run.worker.LatestActivity = OneLineActivity(fmt.Sprintf("Running check %d of %d: %s", i+1, len(steps), command), MaxListedActivity)
		s.noteActivityLocked(run, run.worker.LatestActivity)
		s.mu.Unlock()

		host := dirs.Command(command, w.Worktree.Path)
		host.Timeout, host.OutputLimit = limit, CheckOutputLimit
		started := time.Now()
		var output sandbox.CommandRun
		var err error
		// A mutable test script might swap the implementation and make the
		// next command restore it before the final worktree observation.
		if step.required != nil && revision.exactMatch(worktreeRevision(ctx, w.Worktree, w.ID)) != "verified" {
			err = errors.New("worktree changed or unverifiable before required case")
		} else if step.required != nil {
			output, err = runIsolatedCase(ctx, host, revision, s.runCheckCommand, func(fresh sandbox.HostDirs) (func(), error) {
				return s.recordCheckProcesses(run, w, fresh)
			})
		} else {
			output, err = s.runCheckCommand(ctx, host)
		}
		s.releaseHold(hold)
		result := step.result(output, time.Since(started), filter)

		s.mu.Lock()
		switch {
		case request.isCanceled():
			check.Status = canceled
		case s.context.Err() != nil:
			// The check stays running: the service is stopping, and
			// recovery marks it interrupted with its request.
			interrupted = true
		case err != nil:
			check.Status, check.Error = checkError, fmt.Sprintf("%s: %v", command, filter.Error(err))
		default:
			check.Commands = append(check.Commands, result)
			if result.Failed() {
				check.Status = checkFailed
			}
		}
		done := interrupted || check.Status != checkRunning
		s.mu.Unlock()
		if done {
			break
		}
	}
	return interrupted
}

func (s *Service) finishCheck(check *CheckRun, status, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	check.Status, check.Error = status, reason
}

// worktreeState is a worktree's revision and, for each path Git reports, a
// digest of its entry and contents.
type worktreeState struct {
	revision RequestRevision
	entries  map[string]string
}

func (w worktreeState) comparable() bool { return w.revision.canMatch() && w.entries != nil }

// readWorktreeState reads the state of the worker's worktree; the result is
// not comparable when it cannot be read.
func readWorktreeState(ctx context.Context, w Worker) worktreeState {
	if w.Worktree == nil {
		return worktreeState{}
	}
	state := worktreeState{revision: worktreeRevision(ctx, w.Worktree, w.ID)}
	if !state.revision.canMatch() {
		return state
	}
	entries, err := worktreeEntries(ctx, w.Worktree.Path)
	if err != nil {
		return worktreeState{}
	}
	state.entries = entries
	return state
}

// worktreeEntries maps each path Git lists as changed or untracked (not
// ignored) to a digest of its status record and file contents.
func worktreeEntries(ctx context.Context, checkout string) (map[string]string, error) {
	env, err := reviewGitEnvironment(ctx, checkout)
	if err != nil {
		return nil, err
	}
	env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(checkout))
	status, err := reviewGit(ctx, checkout, env, "status", "--porcelain=v2", "-z", "--no-renames",
		"--ignore-submodules=dirty", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	entries := map[string]string{}
	for _, record := range splitGitRecords(status, "\x00") {
		if strings.HasPrefix(record, "# ") {
			continue
		}
		path := record
		if rest, ok := strings.CutPrefix(record, "? "); ok {
			path = rest
		} else {
			fieldCount := 9
			if strings.HasPrefix(record, "u ") {
				fieldCount = 11
			}
			fields := strings.SplitN(record, " ", fieldCount)
			if len(fields) != fieldCount {
				return nil, errors.New("unexpected Git status entry")
			}
			path = fields[fieldCount-1]
		}
		digest := sha256.New()
		if err := hashRevisionEntry(ctx, root, digest, record); err != nil {
			return nil, err
		}
		entries[path] = hex.EncodeToString(digest.Sum(nil))
	}
	return entries, nil
}

// changedPaths names what differs between two states, new untracked files
// collapsed to their top directory, at most maxChangedPaths of them. When the
// entries are equal, the revision still differs: HEAD or the index changed.
func (w worktreeState) changedPaths(after worktreeState) []string {
	seen := map[string]bool{}
	var paths []string
	add := func(path string, isNew bool) {
		if first, _, nested := strings.Cut(path, "/"); isNew && nested {
			path = first + "/"
		}
		if !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	for path, digest := range after.entries {
		if previous, ok := w.entries[path]; !ok {
			add(path, true)
		} else if previous != digest {
			add(path, false)
		}
	}
	for path := range w.entries {
		if _, ok := after.entries[path]; !ok {
			add(path, false)
		}
	}
	slices.Sort(paths)
	if len(paths) == 0 {
		return []string{"HEAD or the index"}
	}
	if len(paths) > maxChangedPaths {
		more := len(paths) - maxChangedPaths
		paths = append(paths[:maxChangedPaths], fmt.Sprintf("and %d more", more))
	}
	return paths
}

// checkResult records a command's run: stdout, then stderr after a marker as
// the writer's own commands report them, cut to its last lines.
func checkResult(command string, run sandbox.CommandRun, duration time.Duration) CheckCommandResult {
	output := run.Stdout
	if run.Stderr != "" {
		if output != "" && !strings.HasSuffix(output, "\n") {
			output += "\n"
		}
		output += "[stderr]\n" + run.Stderr
	}
	return CheckCommandResult{
		Command: command, ExitCode: sandbox.ExitStatus(run.ExitCode), DurationMS: duration.Milliseconds(),
		TimedOut: run.TimedOut, Output: outputTail(output), OutputTruncated: run.Truncated, Denials: run.DenialLines(),
	}
}

// outputTail keeps the last CheckTailLines lines and at most CheckTailBytes
// bytes of text, with a first line that says when it cut something.
func outputTail(text string) string {
	text = strings.TrimRight(text, "\r\n ")
	lines := strings.Split(text, "\n")
	cut := false
	if len(lines) > CheckTailLines {
		lines, cut = lines[len(lines)-CheckTailLines:], true
	}
	text = strings.Join(lines, "\n")
	if len(text) > CheckTailBytes {
		text, cut = text[len(text)-CheckTailBytes:], true
		for len(text) > 0 && !utf8.RuneStart(text[0]) {
			text = text[1:]
		}
	}
	if cut {
		return "[earlier output omitted]\n" + text
	}
	return text
}

// runCheckCommand runs one command; tests replace the sandbox.
func (s *Service) runCheckCommand(ctx context.Context, command sandbox.HostCommand) (sandbox.CommandRun, error) {
	s.mu.Lock()
	run := s.checkRunner
	s.mu.Unlock()
	if run == nil {
		run = sandbox.RunCommand
	}
	return run(ctx, command)
}

// failedCheckLocked is called with a completed request whose check did not
// pass, after its record is saved. Inside a correction loop it sends the
// failure back to the writer as the next round, unless the loop must stop.
// The review of the request did not run and does not start.
func (s *Service) failedCheckLocked(run *workerRun, request *requestRun, root *requestRun) {
	check := request.request.Check
	trigger := correctionTrigger{
		writerRequestID: request.request.RequestID,
		limit:           correctionCheckFailed,
		// The failure was reported for the finished revision, taken before
		// the check (after it, when the check changed the worktree).
		basis: correctionBasis{revision: request.request.FinishedRevision, stale: correctionCheckWorktree},
		task: func() (string, error) {
			limit := s.checkLimitLocked()
			original, _ := s.reviewTaskLocked(run.worker, request.request)
			return "Correct the failed check for the original task. The check ran after your last reply, in this worktree, in the host sandbox (" +
				sandbox.NetworkDescription(run.worker.AllowLocalhost) + "). " +
				"Fix the cause, run the failed command again, and reply when it passes. " +
				fmt.Sprintf(correctionCommitNote, "the failed check") +
				"Report skipped or blocked tests and the reason on a line beginning with \"Test limitations:\" (or say none).\n\n" +
				check.correctionText(limit) + "\n\nOriginal task:\n" + original, nil
		},
	}
	switch {
	case check.notRun():
		trigger.outcome = check.stopReason()
	case request.request.CorrectionRootID != "" && request.request.Revision.sameCapture(request.request.FinishedRevision):
		// A correction that changed nothing would fail the same check again.
		// The first request of the writer is different: its base may fail
		// the check already, and the writer has not seen the failure yet.
		trigger.outcome = "unchanged code"
	}
	s.nextCorrectionRoundLocked(root, run, trigger)
}
