package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/keychain"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/mcptools"
	"github.com/jphwwu/better-orchestrator/internal/tui"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:]); err != nil {
		if !errors.Is(err, errReported) {
			fmt.Fprintln(os.Stderr, err)
		}
		if errors.Is(err, local.ErrUpdateBusy) {
			os.Exit(2)
		}
		if errors.Is(err, errStalled) {
			os.Exit(stalledExitCode)
		}
		os.Exit(1)
	}
}

func codexBinary() string {
	if binary := os.Getenv("BETTER_ORCHESTRATOR_CODEX"); binary != "" {
		return binary
	}
	return "codex"
}

func run(ctx context.Context, args []string) error {
	if handled, err := runHelp(os.Stdout, args); handled {
		return err
	}
	if len(args) == 0 {
		return tui.Run(ctx, "", os.Getenv("BETTER_ORCHESTRATOR_REPO"))
	}

	command, args := args[0], args[1:]
	if command == "serve" {
		if len(args) == 1 && args[0] == checkHistoryOption {
			return runHistoryCheck(ctx, os.Stdout)
		}
		if len(args) == 1 && args[0] == busyWorkersOption {
			return runBusyWorkers(os.Stdin, os.Stdout)
		}
		if len(args) == 3 && args[0] == "--activate-checkout-build" && (args[2] == "true" || args[2] == "false") {
			return local.ActivateCheckoutBuild(ctx, args[1], args[2] == "true", os.Stdout, runHistoryCheck)
		}
		if len(args) != 0 {
			return commandUsageError(command)
		}
		return local.Serve(ctx, codexBinary())
	}

	switch command {
	case "update":
		return runUpdate(ctx, args, os.Stdout)
	case "version":
		return runVersion(args, os.Stdout, buildinfo.Current())
	case "tui":
		flags, session, repository := tuiFlags()
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return commandUsageError(command)
		}
		return tui.Run(ctx, *session, *repository)
	case "demo":
		if len(args) != 0 {
			return commandUsageError(command)
		}
		return tui.RunDemo(ctx)
	case "sessions":
		if len(args) != 0 {
			return commandUsageError(command)
		}
		sessions, err := local.Sessions()
		return printJSON(struct {
			Sessions []local.SessionInfo `json:"sessions"`
		}{Sessions: append([]local.SessionInfo{}, sessions...)}, err)
	case "ps":
		// ps reads the sessions' TUI sockets only, so it must not reach the
		// coordinator client below, which starts the shared service.
		return runPS(ctx, args, os.Stdout, time.Now)
	case "wait-worktree":
		if len(args) != 1 || args[0] == "" {
			return commandUsageError(command)
		}
		// Full worker IDs start with worker_ followed by a random token.
		if len([]rune(args[0])) == shortIDCells && !strings.HasPrefix(args[0], "worker_") {
			return errors.New("ps shows short IDs. Run better-orchestrator list and pass the full workers[].id to wait-worktree")
		}
		client, err := sharedClient(ctx)
		if err != nil {
			return err
		}
		return printJSON(client.WaitForWorktree(ctx, args[0]))
	case "models":
		// models talks to OpenCode itself, so like ps it starts no service.
		return runModels(ctx, args, os.Stdout, openCodeCatalog{})
	case "capabilities":
		client, err := sharedClient(ctx)
		if err != nil {
			return err
		}
		return runCapabilities(ctx, args, os.Stdout, client)
	case "quotas":
		if len(args) > 0 && args[0] == reportClaudeCommand {
			// A statusline runs it often; it needs no service and never fails.
			runReportClaude(os.Stdin, time.Now())
			return nil
		}
		// The keys live in the Keychain of this Mac; no service is involved.
		if len(args) > 0 && args[0] == setKeyCommand {
			return runSetKey(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr, keychain.New())
		}
		if len(args) > 0 && args[0] == removeKeyCommand {
			return runRemoveKey(ctx, args[1:], os.Stdout, keychain.New())
		}
		client, err := sharedClient(ctx)
		if err != nil {
			return err
		}
		return runQuotas(ctx, args, os.Stdout, client)
	case "doctor":
		// doctor only reads, so it must not reach the coordinator client below,
		// which starts the shared service.
		return runDoctor(ctx, args, os.Stdout)
	case "mcp":
		return runMCP(ctx, args)
	case "ack":
		id, rest := splitRequestArgs(args)
		if id == "" || len(rest) != 0 {
			return commandUsageError("ack")
		}
		client, err := sharedClient(ctx)
		if err != nil {
			return err
		}
		return printJSON(client.AckDelivery(ctx, core.DeliveryAck{AckID: id}))
	case "wait":
		return runWait(ctx, args)
	case "reply":
		return runReply(ctx, args)
	case "answer":
		return runAnswer(ctx, args)
	case "dismiss":
		return runDismiss(ctx, args)
	case "status":
		return runStatus(ctx, args)
	case "changes":
		return runChanges(ctx, args)
	case "guide":
		return runGuide(ctx, args, os.Stdin, os.Stdout)
	case "joint-check":
		return runJointCheckClient(ctx, args, os.Stdout)
	case jointCheckRunnerCommand:
		return runJointCheckRunner(ctx, args, os.Stdin, os.Stdout)
	case "diagnose":
		return runDiagnose(ctx, args)
	case "submit":
		input, err := parseSubmitArgs(args)
		if err != nil {
			return err
		}
		client, err := sharedClient(ctx)
		if err != nil {
			return err
		}
		if input.RunLabel != "" {
			result, err := client.SubmitRun(ctx, input)
			return writeRunSubmitResult(os.Stdout, result, err)
		}
		return printJSON(client.Submit(ctx, input))
	case "hook":
		if len(args) != 1 || args[0] != "claude" {
			return commandUsageError(command)
		}

		if err := local.RecordClaudeHook(os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "record Claude subagent event:", err)
		}

		return nil
	}

	if _, ok := commandPages[command]; !ok {
		return unknownCommandError(command)
	}

	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}

	switch command {
	case "start":
		return runStart(ctx, client, args)
	case "profile":
		return runProfile(ctx, client, args)
	case "list":
		var all, closed bool
		var label string
		var costs bool
		var changes []string
		flags := listFlags(&all, &closed, &label, &costs, &changes)
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return commandUsageError(command)
		}
		if costs || len(changes) > 0 {
			if closed || label != "" {
				return errors.New("cost attribution covers full runs and cannot filter to closed workers")
			}
			return printJSON(client.ListWorkerCosts(ctx, all, changes))
		}
		if closed {
			return printJSON(client.ListClosedWorkers(ctx, all, label))
		}
		if label != "" {
			return errors.New("--run requires --closed")
		}
		return printJSON(client.List(ctx, all))
	case "rename":
		var input core.RenameInput
		flags := renameFlags(&input)
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 || input.WorkerID == "" || (input.Name == nil && input.RunLabel == nil) {
			return commandUsageError(command)
		}

		return printJSON(client.RenameWorker(ctx, input))
	case "claim":
		if len(args) != 1 || args[0] == "" {
			return commandUsageError(command)
		}
		return printJSON(client.ClaimWorker(ctx, args[0]))
	case "close":
		workerID, wait, err := parseCloseArgs(args)
		if err != nil {
			return err
		}

		result, err := closeOwnedWorker(ctx, client.CloseOwnedWorker, workerID, wait, closeWaitLimit, 200*time.Millisecond)
		return printJSON(result, closeGuidance(err))
	case "cancel":
		var options core.CancelOptions
		flags := cancelFlags(&options)
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return commandUsageError(command)
		}
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return commandUsageError(command)
		}

		return printJSON(client.Cancel(ctx, args[0], options))
	case "restart":
		var input core.RestartInput
		flags := restartFlags(&input)
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return commandUsageError(command)
		}
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || (input.Model == "" && input.Effort == nil && input.Runtime == "") {
			return commandUsageError(command)
		}
		input.RequestID = args[0]

		return printJSON(client.Restart(ctx, input))
	case "review":
		var input core.ReviewRequestInput
		flags := reviewFlags(&input)
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return commandUsageError(command)
		}
		input.RequestID = args[0]
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || (input.Profile == "" && input.Reviewer.Runtime == "" && len(input.Reviewer.Reviewers) == 0) {
			return commandUsageError(command)
		}

		return printJSON(client.StartIndependentReview(ctx, input))
	case "github-pr":
		return runGitHubPR(ctx, client, args)
	case "github-feedback":
		return runGitHubFeedback(ctx, client, args)
	}

	return fmt.Errorf("missing handler for documented command %q", command)
}

func sharedClient(ctx context.Context) (*local.Client, error) {
	client, err := local.CoordinatorClient()
	if err != nil {
		return nil, err
	}
	if err := client.EnsureSharedService(ctx); err != nil {
		return nil, err
	}

	return client, nil
}

func runStatus(ctx context.Context, args []string) error {
	requestID, flagArgs := splitRequestArgs(args)
	flags, includeToolGroups, fullTask := statusFlags()
	if err := flags.Parse(flagArgs); err != nil || flags.NArg() != 0 || requestID == "" {
		return commandUsageError("status")
	}

	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}

	request, err := client.Status(ctx, requestID, *includeToolGroups)
	return printJSON(request.WithTaskLimit(*fullTask), err)
}

func statusFlags() (*flag.FlagSet, *bool, *bool) {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	includeToolGroups := flags.Bool("tool-groups", false, "include full tool groups and review history")
	fullTask := flags.Bool("full", false, "include the whole task text")
	return flags, includeToolGroups, fullTask
}

func runReply(ctx context.Context, args []string) error {
	requestID, rest := splitRequestArgs(args)
	if requestID == "" || len(rest) != 0 {
		return commandUsageError("reply")
	}

	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}

	result, err := client.ReadReply(ctx, requestID)
	if err != nil {
		return err
	}

	return printTextReply(os.Stdout, os.Stderr, requestID, result)
}

// stalledExitCode ends a wait that returned a stalled request, so a script
// tells it from a finished one.
const stalledExitCode = 3

// errStalled marks a wait that printed a stalled request; main exits with
// stalledExitCode and prints nothing more.
var errStalled = fmt.Errorf("%w: the request is stalled", errReported)

func runWait(ctx context.Context, args []string) error {
	requestIDs, options, err := parseWaitArgs(args)
	if err != nil {
		return err
	}

	client, err := local.CoordinatorClient()
	if err != nil {
		return err
	}

	debounce := time.Duration(options.debounceSeconds) * time.Second
	if options.anyResult {
		bundle, err := client.WaitAny(ctx, options.includeToolGroups, options.ack, debounce)
		if err != nil {
			return err
		}

		return printBundle(os.Stdout, bundle, options.fullTask)
	}
	if options.runLabel != "" {
		bundle, err := client.WaitRun(ctx, core.RunWaitInput{RunLabel: options.runLabel, UntilQuiescent: options.untilQuiescent,
			DebounceSeconds: options.debounceSeconds, TimeoutSeconds: options.timeoutSeconds, Ack: options.ack, Brief: options.brief})
		if err != nil {
			return err
		}

		return printRunBundle(os.Stdout, os.Stderr, bundle, options.brief)
	}

	if err := client.EnsureSharedService(ctx); err != nil {
		return err
	}

	timeout := time.Duration(options.timeoutSeconds) * time.Second
	if !options.replyOnly {
		result, err := local.WaitForRequests(ctx, client, requestIDs, options.includeToolGroups, options.stall, timeout, options.ack)
		if err := printJSON(result.WithTaskLimit(options.fullTask), err); err != nil {
			return err
		}
		// A wait that timed out did not return for the stall, so it is no error.
		if result.Stalled != nil && !result.WaitTimedOut && !core.RequestFinished(result.Status) {
			return errStalled
		}
		return nil
	}
	requestID := requestIDs[0]
	result, err := waitForTextReply(ctx, client, requestID, options, timeout)
	if err != nil {
		return err
	}
	return printReplyOrStall(os.Stdout, os.Stderr, requestID, result)
}

type textReplyClient interface {
	WaitReply(context.Context, string, *time.Duration, string) (local.WaitReplyResult, error)
	ReadReply(context.Context, string) (local.WaitReplyResult, error)
}

func waitForTextReply(ctx context.Context, client textReplyClient, requestID string, options waitOptions, timeout time.Duration) (local.WaitReplyResult, error) {
	waitCtx, cancel := context.WithCancel(ctx)
	if timeout > 0 {
		cancel()
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	result, err := client.WaitReply(waitCtx, requestID, options.stall, options.ack)
	if err == nil || ctx.Err() != nil || !errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return result, err
	}

	// Re-read the reply so a request that finished at the deadline is printed.
	result, err = client.ReadReply(ctx, requestID)
	if err != nil {
		return result, err
	}
	if !core.RequestFinished(result.Status) {
		if hint := pendingDecision(requestID, result); hint != "" {
			return result, fmt.Errorf("%w after %s: %s", local.ErrWaitTimeout, timeout, hint)
		}
		return result, fmt.Errorf("%w after %d seconds: request %s is still running; wait again later", local.ErrWaitTimeout, options.timeoutSeconds, requestID)
	}
	return result, nil
}

// bundledRequest is one line of wait --any: a result with the bundle it
// came in.
type bundledRequest struct {
	core.CoordinatorRequest
	BundleID string `json:"bundle_id,omitempty"`
	Repeat   bool   `json:"repeat,omitempty"`
}

// printBundle prints a delivery bundle: its ID on the first line, then each
// result as a JSON line that names the bundle too.
func printBundle(stdout io.Writer, bundle local.WaitAnyResult, fullTask bool) error {
	if bundle.BundleID != "" {
		if _, err := fmt.Fprintf(stdout, "bundle: %s\n", bundle.BundleID); err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(stdout)
	for _, result := range bundle.Results {
		line := bundledRequest{CoordinatorRequest: result.WithTaskLimit(fullTask), BundleID: bundle.BundleID, Repeat: bundle.Repeat}
		if err := encoder.Encode(line); err != nil {
			return err
		}
	}
	return nil
}

// printRunBundle prints a wait for a run: the bundle ID on the first line,
// as wait --any does, then JSON or one line per entry. A return without
// entries has no ID line. Brief waits put the metadata before the entries.
func printRunBundle(stdout, stderr io.Writer, bundle core.RunBundle, brief bool) error {
	if bundle.Repeat {
		fmt.Fprintf(stderr, "Run bundle is a repeat. Pass --ack %s on the next wait to confirm it.\n", bundle.BundleID)
	}
	if bundle.BundleID != "" {
		if _, err := fmt.Fprintf(stdout, "bundle: %s\n", bundle.BundleID); err != nil {
			return err
		}
	}
	if brief {
		busy := bundle.Busy
		if busy == nil {
			busy = []core.RunBusy{}
		}
		workers, err := json.Marshal(busy)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stdout, "woke_for: %s | more: %t | repeat: %t | busy: %s\n", bundle.WokeFor, bundle.More, bundle.Repeat, workers); err != nil {
			return err
		}
		for _, line := range bundle.BriefLines() {
			if _, err := fmt.Fprintln(stdout, line); err != nil {
				return err
			}
		}
		return nil
	}
	return json.NewEncoder(stdout).Encode(bundle)
}

func printTextReply(stdout, stderr io.Writer, requestID string, result local.WaitReplyResult) error {
	if hint := pendingDecision(requestID, result); hint != "" {
		return errors.New(hint)
	}
	printReplyNotices(stderr, result)
	return printReply(stdout, result)
}

func pendingDecision(requestID string, result local.WaitReplyResult) string {
	switch {
	case core.RequestFinished(result.Status):
		return ""
	case result.PendingApproval:
		decision := "approval"
		if result.PendingQuestion {
			decision = "an answer and approval"
		}
		return "request " + requestID + " is awaiting " + decision + ". F5 in the TUI opens the oldest approval. Verify the worker and command before deciding"
	case result.PendingQuestion:
		return "request is awaiting an answer. Inspect it with better-orchestrator status " + requestID + " and answer in the TUI"
	}
	return ""
}

// printReplyOrStall prints the reply of a finished request, or for a request
// that stalled one line on stderr, with the ack ID that confirms the stall,
// and ends with the stall exit code.
func printReplyOrStall(stdout, stderr io.Writer, requestID string, result local.WaitReplyResult) error {
	if result.Stalled == nil || core.RequestFinished(result.Status) {
		return printTextReply(stdout, stderr, requestID, result)
	}

	stall := result.Stalled
	ack := ""
	if result.AckID != "" {
		ack = " Pass --ack " + result.AckID + " on the next wait to confirm this stall; until then the next wait returns it again."
	}
	_, err := fmt.Fprintf(stderr, "request %s is stalled since %s: its runtime sent nothing for %s (limit %s). The worker keeps running: "+
		"wait again, cancel it, send a follow-up or restart it with another model.%s\n",
		requestID, stall.Since.Local().Format("15:04"), silenceLength(stall.Seconds), silenceLength(stall.LimitSeconds), ack)
	if err != nil {
		return err
	}

	return errStalled
}

// silenceLength writes seconds as "45 s" below a minute and as whole minutes
// after, like the interface does.
func silenceLength(seconds int) string {
	if seconds < 60 {
		return fmt.Sprintf("%d s", seconds)
	}
	return fmt.Sprintf("%d min", seconds/60)
}

// printReplyNotices writes to stderr, one line each, what the coordinating
// agent must know beside the reply of a finished request: what became of the
// worker's step limit, and that an interrupt left the worker without the
// stopped request's conversation.
func printReplyNotices(stderr io.Writer, result local.WaitReplyResult) {
	if !core.RequestFinished(result.Status) {
		return
	}
	if limit := result.StepLimit; limit != nil {
		fmt.Fprintf(stderr, "The request reached its step limit of %d steps (%s): %s\n", limit.MaxSteps, limit.Outcome, limit.Note)
	}
	if loss := result.ContextLoss; loss != nil {
		fmt.Fprintf(stderr, "Context loss: %s\n", loss.Notice)
	}
}

// incompleteReplyMarker ends the partial reply of a canceled or interrupted
// request on stdout, so a reader of the reply alone sees that it stops early.
const incompleteReplyMarker = "\n\n[Incomplete reply: the request stopped before the worker finished.]\n"

// printReply writes the reply of a finished request to stdout. A canceled or
// interrupted request's partial reply is printed too, marked incomplete, and
// its status, cancel source and diagnostic go to stderr through the error.
func printReply(stdout io.Writer, result local.WaitReplyResult) error {
	if !core.RequestFinished(result.Status) {
		return fmt.Errorf("request is still running (%s); try again later", result.Status)
	}

	message, _, _ := strings.Cut(result.Error, "\n")
	if result.ModelRefused && message != "" {
		message += ". " + core.RefusalRetryNote
	}
	if result.Status == "completed" && result.Reply != "" {
		_, err := io.WriteString(stdout, result.Reply)
		return err
	}

	incomplete := result.Incomplete || result.Status == "canceled" || result.Status == "interrupted"
	if !incomplete || result.Reply == "" {
		// A failed writer's partial changes may be saved as a WIP commit.
		note := (core.Request{WIPCommit: result.WIPCommit, WIPMessage: result.WIPMessage}).WIPSummary()
		switch {
		case message != "" && note != "":
			return fmt.Errorf("request %s: %s; %s", result.Status, message, note)
		case message != "":
			return fmt.Errorf("request %s: %s", result.Status, message)
		case note != "":
			return fmt.Errorf("request %s without a reply; %s", result.Status, note)
		}
		return fmt.Errorf("request %s without a reply", result.Status)
	}

	if _, err := io.WriteString(stdout, result.Reply+incompleteReplyMarker); err != nil {
		return err
	}
	status := "request " + result.Status
	if summary := (core.Request{Status: result.Status, CanceledBy: result.CanceledBy, InterruptedBy: result.InterruptedBy}).CancelSummary(); summary != "" {
		status += " (" + summary + ")"
	}
	status += "; its reply is incomplete"
	if note := (core.Request{WIPCommit: result.WIPCommit, WIPMessage: result.WIPMessage}).WIPSummary(); note != "" {
		status += "; " + note
	}
	if message != "" {
		status += ": " + message
	}
	return errors.New(status)
}

type waitOptions struct {
	anyResult         bool
	replyOnly         bool
	includeToolGroups bool
	// fullTask returns the whole task text instead of its first characters.
	fullTask       bool
	timeoutSeconds int
	// stall overrides the stall limit for this wait; nil keeps the workers'.
	stall *time.Duration
	// ack confirms the bundle or wait whose ID a previous wait printed.
	ack string
	// runLabel names the run a wait --run waits for; untilQuiescent makes
	// it wait until the run is quiescent.
	runLabel       string
	untilQuiescent bool
	brief          bool
	// debounceSeconds holds finished requests of wait --any and wait --run
	// for one return; this build sends local.DefaultDebounceSeconds.
	debounceSeconds int
}

// stallFlag is the --stall duration of a wait; set only when given.
type stallFlag struct{ value **time.Duration }

func (f stallFlag) String() string {
	if f.value == nil || *f.value == nil {
		return ""
	}
	return (**f.value).String()
}

func (f stallFlag) Set(text string) error {
	duration, err := time.ParseDuration(text)
	if err != nil || duration < 0 || duration > core.MaxStallLimit {
		return local.ErrStallLimit
	}
	*f.value = &duration
	return nil
}

func parseWaitArgs(args []string) ([]string, waitOptions, error) {
	var requestIDs []string
	for len(args) != 0 && !strings.HasPrefix(args[0], "-") {
		requestIDs, args = append(requestIDs, args[0]), args[1:]
	}
	var options waitOptions
	options.debounceSeconds = -1
	flags := waitFlags(&options)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return nil, waitOptions{}, commandUsageError("wait")
	}
	given := make(map[string]bool)
	flags.Visit(func(flag *flag.Flag) { given[flag.Name] = true })
	run := given["run"]
	if options.replyOnly && len(requestIDs) > 1 && !options.anyResult && !run {
		return nil, waitOptions{}, errors.New("wait --reply accepts exactly one request ID. Use wait ID1 --reply for text or wait ID1 ID2 for the first result as JSON.")
	}

	if options.anyResult && (len(requestIDs) != 0 || options.replyOnly || options.stall != nil) ||
		!options.anyResult && !run && len(requestIDs) == 0 ||
		options.replyOnly && (options.includeToolGroups || options.fullTask || len(requestIDs) != 1) ||
		options.timeoutSeconds < 0 || options.timeoutSeconds > local.MaxWaitTimeoutSeconds ||
		options.anyResult && options.timeoutSeconds != 0 ||
		run && (options.runLabel == "" || options.anyResult || len(requestIDs) != 0 || options.replyOnly || options.stall != nil ||
			options.includeToolGroups || options.fullTask) ||
		(options.untilQuiescent || options.brief) && !run ||
		given["debounce"] && (!options.anyResult && !run || options.debounceSeconds < 0 || options.debounceSeconds > core.MaxRunDebounceSeconds) {
		return nil, waitOptions{}, commandUsageError("wait")
	}

	switch {
	case !options.anyResult && !run:
		options.debounceSeconds = 0
	case !given["debounce"]:
		options.debounceSeconds = local.DefaultDebounceSeconds
	}
	if options.untilQuiescent && !given["timeout"] {
		options.timeoutSeconds = local.DefaultRunWaitTimeoutSeconds
	}

	return requestIDs, options, nil
}

func splitRequestArgs(args []string) (string, []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", args
	}

	return args[0], args[1:]
}

func waitFlags(options *waitOptions) *flag.FlagSet {
	flags := flag.NewFlagSet("wait", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&options.anyResult, "any", false, "wait for any undelivered results")
	flags.BoolVar(&options.replyOnly, "reply", false, "print only the reply for one request")
	flags.BoolVar(&options.includeToolGroups, "tool-groups", false, "include full tool groups and review history")
	flags.BoolVar(&options.fullTask, "full", false, "include the whole task text")
	flags.IntVar(&options.timeoutSeconds, "timeout", 0, "stop waiting after this many seconds")
	flags.Var(stallFlag{&options.stall}, "stall", "return a request whose runtime stays silent this long; 0 waits without stall returns")
	flags.StringVar(&options.ack, "ack", "", "confirm the bundle or wait with this ID before waiting")
	flags.StringVar(&options.runLabel, "run", "", "wait for the workers with this run label")
	flags.BoolVar(&options.untilQuiescent, "until-quiescent", false, "with --run, return once the run is quiescent")
	flags.BoolVar(&options.brief, "brief", false, "with --run, print one line per entry")
	flags.IntVar(&options.debounceSeconds, "debounce", options.debounceSeconds, "hold finished requests this many seconds after the first for one return")
	return flags
}

func runChanges(ctx context.Context, args []string) error {
	requestID, patch, err := parseChangesArgs(args)
	if err != nil {
		return err
	}

	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}

	return printJSON(client.InspectRequestChanges(ctx, requestID, patch))
}

func parseChangesArgs(args []string) (string, bool, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", false, commandUsageError("changes")
	}

	flags, patch := changesFlags()
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return "", false, commandUsageError("changes")
	}

	return args[0], *patch, nil
}

func changesFlags() (*flag.FlagSet, *bool) {
	flags := flag.NewFlagSet("changes", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	patch := flags.Bool("patch", false, "include bounded patches")
	return flags, patch
}

func runMCP(ctx context.Context, args []string) error {
	flags, shared, sessionID, label := mcpFlags()
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("mcp")
	}

	if *shared {
		client, err := sharedClient(ctx)
		if err != nil {
			return err
		}
		// This process outlives the service: a later call starts it again.
		client.RestartServiceOnLoss()
		info := local.SessionInfo{ID: local.SharedSessionID, Label: "shared", Shared: true, PID: os.Getpid(), StartedAt: time.Now().UTC()}
		info.StateDir, _ = local.StateDirectory()
		describe := func(ctx context.Context) mcptools.SessionInfo {
			result := mcptools.SessionInfo{SessionInfo: info, TUICommand: info.TUICommand(),
				Isolation: "Shared service: every coordinating agent under this account can address its workers. list_workers shows only this conversation's workers by default; all lists every conversation's."}
			return result.WithServiceBuild(ctx, client.ServiceIdentity)
		}
		return mcptools.Serve(ctx, client, describe, nil)
	}

	directory, _ := os.Getwd()
	options := local.SessionOptions{
		ID: *sessionID, Label: *label, Directory: directory,
	}
	return local.ServeSession(ctx, codexBinary(), options, func(ctx context.Context, service *core.Service, session *local.Session) error {
		describe := func(context.Context) mcptools.SessionInfo {
			info := session.Info()
			build := buildinfo.Current()
			return mcptools.SessionInfo{SessionInfo: info, TUICommand: info.TUICommand(), ServiceBuild: &build, InstalledBuild: local.InstalledBuild(),
				Isolation: "Private session: only this MCP connection can start and address its workers. The user supervises them in the TUI."}
		}
		return mcptools.Serve(ctx, mcptools.InProcess{Service: service, ConversationLabel: session.Info().Label, SessionID: session.Info().ID}, describe, session.SetClient)
	})
}

func tuiFlags() (*flag.FlagSet, *string, *string) {
	flags := flag.NewFlagSet("tui", flag.ContinueOnError)
	session := flags.String("session", "", "show one tab at a time, starting with this session")
	repository := flags.String("repo", os.Getenv("BETTER_ORCHESTRATOR_REPO"), "show only the workers of this Git repository")
	return flags, session, repository
}

func mcpFlags() (*flag.FlagSet, *bool, *string, *string) {
	flags := flag.NewFlagSet("mcp", flag.ContinueOnError)
	shared := flags.Bool("shared", false, "use the shared service started with 'serve'")
	sessionID := flags.String("session", os.Getenv("BETTER_ORCHESTRATOR_SESSION"), "resume this session")
	label := flags.String("name", os.Getenv("BETTER_ORCHESTRATOR_SESSION_NAME"), "session label shown in the TUI")
	return flags, shared, sessionID, label
}

// closeWaitLimit bounds how long close --wait waits for a canceling worker.
const closeWaitLimit = 30 * time.Second

func closeFlags(wait *bool) *flag.FlagSet {
	flags := flag.NewFlagSet("close", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(wait, "wait", false, "wait up to 30 seconds for a canceling worker to become ready, or for a restart to hand it over")
	return flags
}

func parseCloseArgs(args []string) (string, bool, error) {
	workerID, rest := splitRequestArgs(args)
	var wait bool
	flags := closeFlags(&wait)
	if err := flags.Parse(rest); err != nil || flags.NArg() != 0 || workerID == "" {
		return "", false, commandUsageError("close")
	}

	return workerID, wait, nil
}

func closeGuidance(err error) error {
	if !errors.Is(err, core.ErrWorkerCloseRefused) {
		return err
	}

	// The close protocol sends these reasons as text, including on older services.
	switch strings.TrimPrefix(err.Error(), core.ErrWorkerCloseRefused.Error()+": ") {
	case "worker has no owning conversation", "close requires a conversation identity":
		return fmt.Errorf("%w. To archive the worker, open the TUI with better-orchestrator tui, "+
			"select the worker, press F1, and confirm with Enter when you are done with it", err)
	default:
		return err
	}
}

// closeOwnedWorker closes the worker. With wait, a worker that is still
// canceling, or that a restart is handing over, is retried every interval
// until the close goes through or the limit passes.
func closeOwnedWorker(ctx context.Context, closeWorker func(context.Context, string) (core.CloseResult, error),
	workerID string, wait bool, limit, interval time.Duration) (core.CloseResult, error) {
	deadline := time.Now().Add(limit)
	for {
		result, err := closeWorker(ctx, workerID)
		restarting := core.IsWorkerRestarting(err)
		if err == nil || !wait || (!core.IsWorkerCanceling(err) && !restarting) {
			return result, err
		}
		if !time.Now().Before(deadline) {
			if restarting {
				return result, fmt.Errorf("a restart is still handing worker %s over after %d seconds; try again later", workerID, int(limit.Seconds()))
			}
			return result, fmt.Errorf("worker %s is still canceling after %d seconds; try again later", workerID, int(limit.Seconds()))
		}

		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(interval):
		}
	}
}

func parseSubmitArgs(args []string) (core.SubmitInput, error) {
	workerID, args := splitRequestArgs(args)
	var input core.SubmitInput
	flags := submitFlags(&input)
	if err := flags.Parse(args); err != nil {
		return core.SubmitInput{}, err
	}

	var hasWorker, hasRun bool
	flags.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "worker":
			hasWorker = true
		case "run":
			hasRun = true
		}
	})
	if hasRun && (hasWorker || workerID != "") {
		return core.SubmitInput{}, errors.New("a worker ID and --run exclude each other")
	}
	if workerID != "" {
		if hasWorker {
			return core.SubmitInput{}, commandUsageError("submit")
		}
		input.WorkerID = workerID
	}
	if flags.NArg() != 0 || (hasRun && strings.TrimSpace(input.RunLabel) == "") ||
		(!hasRun && input.WorkerID == "") {
		return core.SubmitInput{}, commandUsageError("submit")
	}
	if err := readTaskFile(flags, &input.Task); err != nil {
		return core.SubmitInput{}, err
	}
	if input.Task == "" {
		return core.SubmitInput{}, commandUsageError("submit")
	}
	return input, nil
}

func submitFlags(input *core.SubmitInput) *flag.FlagSet {
	flags := flag.NewFlagSet("submit", flag.ContinueOnError)
	reviewerFlags(flags, &input.Reviewer)
	flags.StringVar(&input.Profile, "profile", "", "user-local worker profile for this request")
	flags.BoolVar(&input.NoReview, "no-review", false, "send without the profile's review")
	flags.StringVar(&input.WorkerID, "worker", "", "worker ID")
	flags.StringVar(&input.RunLabel, "run", "", "follow up with each worker of your conversation with this run label")
	flags.StringVar(&input.Task, "task", "", "task or follow-up for the worker")
	flags.String("task-file", "", "read the task from a file (- for stdin)")
	flags.Func("model", "Codex family (preferred) or exact model ID for this request; other runtimes accept only the worker's own model", func(value string) error {
		input.Model = &value
		return nil
	})
	flags.Func("effort", "reasoning effort supported by the selected model; other runtimes accept only the worker's own effort", func(value string) error {
		input.Effort = &value
		return nil
	})
	flags.StringVar(&input.SubmissionID, "submission-id", "", "reuse this unique ID to recover the receipt when retrying")
	// One flag per delivery mode other than the default; each sets the mode.
	delivery := func(mode core.DeliveryMode) func(string) error {
		return func(string) error {
			if input.Delivery != "" && input.Delivery != mode {
				return errors.New("--interrupt and --now exclude each other")
			}
			input.Delivery = mode
			return nil
		}
	}
	flags.BoolFunc("interrupt", "stop the worker's running request and start this message at once", delivery(core.DeliveryInterrupt))
	flags.BoolFunc("now", "send this message into the worker's running turn, which goes on", delivery(core.DeliveryNow))
	return flags
}

func listFlags(all, closed *bool, label *string, costs *bool, changes *[]string) *flag.FlagSet {
	flags := flag.NewFlagSet("list", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(all, "all", false, "list the workers of every conversation")
	flags.BoolVar(costs, "costs", false, "reconcile run costs including aborted requests")
	flags.Func("adopted-change", "adopted writer request ID followed by comma-separated contributing IDs", func(value string) error {
		*changes = append(*changes, value)
		return nil
	})
	flags.BoolVar(closed, "closed", false, "list closed workers, newest first")
	flags.StringVar(label, "run", "", "with --closed, show only the workers of this run label")
	return flags
}

func renameFlags(input *core.RenameInput) *flag.FlagSet {
	flags := flag.NewFlagSet("rename", flag.ContinueOnError)
	flags.StringVar(&input.WorkerID, "worker", "", "worker ID")
	flags.Func("name", "new display name, or empty to use the repository directory name", func(value string) error {
		input.Name = &value
		return nil
	})
	flags.Func("run", "new run label, or empty to clear the label", func(value string) error {
		input.RunLabel = &value
		return nil
	})
	return flags
}

func cancelFlags(options *core.CancelOptions) *flag.FlagSet {
	flags := flag.NewFlagSet("cancel", flag.ContinueOnError)
	flags.BoolVar(&options.NoWIP, "no-wip", false, "leave a writer's partial changes uncommitted instead of saving them as a WIP commit")
	return flags
}

func restartFlags(input *core.RestartInput) *flag.FlagSet {
	flags := flag.NewFlagSet("restart", flag.ContinueOnError)
	flags.StringVar(&input.Model, "model", "", "Codex family (preferred) or exact model ID for the new worker")
	flags.Func("effort", "reasoning effort of the new worker; without --model the model stays", func(value string) error {
		input.Effort = &value
		return nil
	})
	flags.Func("runtime", "runtime of the new worker: codex, opencode, claude-code or copilot (default: the worker's)", func(value string) error {
		input.Runtime = core.Runtime(value)
		return nil
	})
	return flags
}

func reviewFlags(input *core.ReviewRequestInput) *flag.FlagSet {
	flags := flag.NewFlagSet("review", flag.ContinueOnError)
	reviewerFlags(flags, &input.Reviewer)
	flags.StringVar(&input.SubmissionID, "submission-id", "", "unique ID for safe review replay")
	flags.StringVar(&input.Profile, "profile", "", "user-local worker profile for this review")
	return flags
}

// startResult is the receipt of a started worker plus the command that opens
// the TUI on the worker's repository, ready to hand to the user.
type startResult struct {
	core.StartReceipt
	TUICommand string `json:"tui_command"`
}

// repositoryRoot returns the checkout that contains path, or an empty string
// when path is not inside one.
func repositoryRoot(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	return local.RepositoryRoot(absolute)
}

func printJSON(value any, err error) error {
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(value)
}
