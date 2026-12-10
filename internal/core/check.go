package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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

	// Stop reasons of a correction loop whose latest check did not pass.
	correctionCheckFailed = "check failed"
	correctionCheckError  = "check could not run"

	// checkDirectoriesParent holds the host sandbox directories of a check,
	// where the writer's own host sandbox directories are.
	checkDirectoriesParent = "/private/tmp"
)

// CheckRun is the outcome of a request's check: each command that ran, in
// order. A check stops at its first command that does not pass.
type CheckRun struct {
	// Status is running, passed, failed, error, canceled or interrupted.
	Status   string               `json:"status"`
	Commands []CheckCommandResult `json:"commands,omitempty"`
	// Error says why the service could not run the check (status error).
	Error string `json:"error,omitempty"`
}

// CheckCommandResult is one command of a check.
type CheckCommandResult struct {
	Command    string `json:"command"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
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
	for i := range copy.Commands {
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
		if !c.Commands[i].failed() {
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

// blocksReview reports that the check did not pass, so no review starts.
func (c *CheckRun) blocksReview() bool {
	return c != nil && (c.Status == checkFailed || c.Status == checkError)
}

// failure is the command that did not pass, or nil.
func (c *CheckRun) failure() *CheckCommandResult {
	if c == nil {
		return nil
	}
	for i := range c.Commands {
		if c.Commands[i].failed() {
			return &c.Commands[i]
		}
	}
	return nil
}

func (r CheckCommandResult) failed() bool { return r.TimedOut || r.ExitCode != 0 }

// summary names the failure: the command, and why it did not pass.
func (r CheckCommandResult) summary(limit time.Duration) string {
	if r.TimedOut {
		return fmt.Sprintf("%s, timed out after %s (exit %d)", r.Command, limit, r.ExitCode)
	}
	return fmt.Sprintf("%s, exit %d", r.Command, r.ExitCode)
}

// Describe is one line for a request that shows its check.
func (c *CheckRun) Describe() string {
	switch {
	case c == nil:
		return ""
	case c.Status == checkError:
		return "Check could not run: " + c.Error
	case c.Status == checkFailed:
		if failure := c.failure(); failure != nil {
			if failure.TimedOut {
				return fmt.Sprintf("Check failed: %s, timed out (exit %d)", failure.Command, failure.ExitCode)
			}
			return fmt.Sprintf("Check failed: %s, exit %d", failure.Command, failure.ExitCode)
		}
	}
	return fmt.Sprintf("Check %s", c.Status)
}

// ReplyNotice is what wait --reply appends to a reply when the check did not
// pass, so a reader of the reply alone sees it.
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
		return "The check failed."
	}
	text := "The check failed: " + failure.summary(limit) + "."
	if failure.Output != "" {
		text += "\n\nLast lines of its output:\n" + failure.Output
	}
	if len(failure.Denials) > 0 {
		text += "\n\nThe host sandbox refused: " + strings.Join(failure.Denials, "; ") + "."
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

// checkDueLocked reports whether the request's check runs now. A check runs
// only for a completed turn of a writing worker that still owns its worktree:
// never for a canceled or failed request, a restarted one (its worktree goes
// to the new worker), a worker being closed or removed, or while a
// correction hold is pending.
func (s *Service) checkDueLocked(run *workerRun, request *requestRun, runError error) bool {
	w := run.worker
	switch {
	case len(w.CheckCommands) == 0 || w.Role != writing || w.ReviewOf != "":
		return false
	case request.request.Check != nil:
		// It ran already: a second capture of the same request.
		return false
	case runError != nil || request.isCanceled() || s.context.Err() != nil:
		return false
	case w.Worktree == nil || w.WorktreeRemoved || w.Closed || w.WorktreeHandedTo != "" || s.removing[w.Worktree.Path]:
		return false
	case request.restart != nil || run.restarting != nil:
		return false
	case s.correctionHoldPendingLocked(run):
		return false
	}
	return true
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

// runChecks runs the worker's check after a request's turn, before the
// request's final revision is captured, so the review and the revision match
// the worktree the check left. It records the outcome on the request and
// holds the request open meanwhile. It runs commands in the host sandbox like
// the writer's own, one after the other, and stops at the first that does not
// pass. A check never commits and changes the worktree only as its commands
// do: build output belongs in ignored files.
func (s *Service) runChecks(run *workerRun, request *requestRun, runError error) {
	s.mu.Lock()
	if !s.checkDueLocked(run, request, runError) {
		s.mu.Unlock()
		return
	}
	w := run.worker
	commands := slices.Clone(w.CheckCommands)
	limit := cmpDuration(s.checkTimeout, DefaultCheckTimeout)
	check := &CheckRun{Status: checkRunning}
	request.request.Check = check
	stopSilenceWatchLocked(run, request)
	s.mu.Unlock()

	ctx, cancel := context.WithCancel(s.context)
	defer cancel()
	stop := context.AfterFunc(request.cancelContext, cancel)
	defer stop()

	descriptor := s.workerDescriptor(w)
	dirs, err := sandbox.NewHostDirs(checkDirectoriesParent, sandbox.RuntimeDirectoryPrefix+"check-")
	if err != nil {
		s.finishCheck(check, checkError, err.Error())
		return
	}
	defer dirs.Remove()
	dirs.CommonGitDir = descriptor.CommonGitDir
	dirs.ReadPaths = descriptor.ReadDirectories
	dirs.StateDirectories = descriptor.StateDirectories

	for i, command := range commands {
		s.mu.Lock()
		run.worker.LatestActivity = OneLineActivity(fmt.Sprintf("Running check %d of %d: %s", i+1, len(commands), command), MaxListedActivity)
		s.mu.Unlock()

		host := dirs.Command(command, w.Worktree.Path)
		host.Timeout, host.OutputLimit = limit, CheckOutputLimit
		started := time.Now()
		output, err := s.runCheckCommand(ctx, host)
		result := checkResult(command, output, time.Since(started))

		s.mu.Lock()
		switch {
		case ctx.Err() != nil:
			check.Status = canceled
		case err != nil:
			check.Status, check.Error = checkError, fmt.Sprintf("%s: %v", command, err)
		default:
			check.Commands = append(check.Commands, result)
			if result.failed() {
				check.Status = checkFailed
			}
		}
		done := check.Status != checkRunning
		s.mu.Unlock()
		if done {
			return
		}
	}

	s.finishCheck(check, checkPassed, "")
}

func (s *Service) finishCheck(check *CheckRun, status, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	check.Status, check.Error = status, reason
}

func cmpDuration(value, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}
	return value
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
	loop := root.request.Correction
	check := request.request.Check
	var reason string
	switch {
	case s.context.Err() != nil:
		reason = interrupted
	case check.Status == checkError:
		reason = correctionCheckError
	case run.worker.Closed || run.worker.WorktreeRemoved || run.worker.Worktree == nil || s.removing[run.worker.Worktree.Path]:
		reason = "writer unavailable"
	case run.worker.OwnerID != root.correctionOwner:
		reason = "ownership changed"
	case run.worker.LatestRequestID != request.request.RequestID || run.active != nil || len(run.queue) > 0:
		reason = "intervening request"
	case loop.Round >= int(loop.Limit):
		reason = correctionCheckFailed
	}
	if reason != "" {
		s.stopCorrectionLocked(root, reason)
		return
	}

	limit := cmpDuration(s.checkTimeout, DefaultCheckTimeout)
	original, _ := s.reviewTaskLocked(run.worker, request.request)
	task := "Correct the failed check for the original task. The check ran after your last reply, in this worktree, in the host sandbox (no network). " +
		"Fix the cause, run the failed command again, and reply when it passes. " +
		"Report skipped or blocked tests and the reason on a line beginning with \"Test limitations:\" (or say none).\n\n" +
		check.correctionText(limit) + "\n\nOriginal task:\n" + original
	if err := s.dispatchCorrectionLocked(root, run, task); err != nil {
		s.stopCorrectionLocked(root, "correction failed: "+err.Error())
	}
}
