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

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/mcptools"
	"github.com/jphwwu/better-orchestrator/internal/tui"
)

const reviewerUsage = " [--reviewer RUNTIME[,model=NAME][,effort=LEVEL][,focus=FOCUS]]... [--reviewer-runtime RUNTIME] [--reviewer-model NAME] [--reviewer-effort LEVEL] [--verify-findings [--verifier RUNTIME[,model=NAME][,effort=LEVEL]]] [--correction-rounds N]"

const startUsage = "start --repo PATH --task TEXT [--profile NAME] [--name NAME] [--kind KIND] [--run LABEL] [--role read-only|writing] [--runtime codex|opencode|claude-code] [--model NAME] [--effort LEVEL] [--ask-approvals] [--submission-id ID]" + reviewerUsage

const submitUsage = "submit --worker WORKER_ID --task TEXT [--model NAME] [--effort LEVEL] [--submission-id ID]" + reviewerUsage

const renameUsage = "rename --worker WORKER_ID [--name NAME] [--run LABEL]"

const reviewUsage = "review REQUEST_ID" + reviewerUsage

const waitUsage = "wait REQUEST_ID [--reply] | wait --any"

const usage = `Usage: better-orchestrator [command]

  (no command)                 Open the supervision terminal for all sessions
                               (limited to BETTER_ORCHESTRATOR_REPO when set)
  tui [--session ID] [--repo PATH]
                               Open the supervision terminal, optionally on one session
                               and limited to the workers of one Git repository
                               (BETTER_ORCHESTRATOR_REPO sets the default)
  demo                         Explore the supervision terminal with sample workers
  mcp [--session ID] [--name LABEL]
                               Run an MCP server over stdio that owns a private session
  mcp --shared                 Run an MCP server over stdio for the shared service
  sessions                     List running sessions
  serve                        Run the shared service in the foreground
  hook claude                  Record a Claude subagent event from stdin
  ` + startUsage + `
                               Start a worker (Codex and read-only by default)
  start --preview [--profile NAME] [start options]
                               Show resolved settings without starting a worker
  profile list | show NAME | save NAME [settings] | edit NAME [settings] | remove NAME
                               Manage user-local worker profiles
  ` + submitUsage + `
                               Send a request to an existing worker
  list                         List workers
  ` + psUsage + `             Print one line per worker of the shared service and
                               of every running session as a table
  ` + renameUsage + `
                               Set a worker’s display name, run label, or both
  claim WORKER_ID              Link an idle unowned worker to this conversation without a new task
  status REQUEST_ID            Check a request
  changes REQUEST_ID [--patch] Inspect current worktree changes, tests and review
  ` + reviewUsage + `
                               Request an independent review of the current worktree
  ` + githubPRUsage + `
                               Inspect GitHub status for a writing worker
  ` + githubFeedbackUsage + `
                               Send selected findings to the linked writer
  wait REQUEST_ID [--reply]    Wait for a request's result, or print only its reply
  wait --any                   Wait for undelivered results from this conversation's workers
  close WORKER_ID              Archive an idle worker owned by this conversation
  cancel WORKER_ID             Cancel a worker's current and queued requests
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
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
	if len(args) == 0 {
		return tui.Run(ctx, "", os.Getenv("BETTER_ORCHESTRATOR_REPO"))
	}
	command, args := args[0], args[1:]
	if command == "help" || command == "--help" || command == "-h" {
		fmt.Print(usage)
		return nil
	}
	if command == "serve" {
		if len(args) != 0 {
			return errors.New("usage: better-orchestrator serve")
		}
		return local.Serve(ctx, codexBinary())
	}

	switch command {
	case "tui":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		session := flags.String("session", "", "open this session first")
		repository := flags.String("repo", os.Getenv("BETTER_ORCHESTRATOR_REPO"), "show only the workers of this Git repository")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("usage: better-orchestrator tui [--session ID] [--repo PATH]")
		}
		return tui.Run(ctx, *session, *repository)
	case "demo":
		if len(args) != 0 {
			return errors.New("usage: better-orchestrator demo")
		}
		return tui.RunDemo(ctx)
	case "sessions":
		if len(args) != 0 {
			return errors.New("usage: better-orchestrator sessions")
		}
		sessions, err := local.Sessions()
		return printJSON(struct {
			Sessions []local.SessionInfo `json:"sessions"`
		}{Sessions: append([]local.SessionInfo{}, sessions...)}, err)
	case "ps":
		// ps reads the sessions' TUI sockets only, so it must not reach the
		// coordinator client below, which starts the shared service.
		return runPS(ctx, args, os.Stdout, time.Now)
	case "mcp":
		return runMCP(ctx, args)
	case "wait":
		return runWait(ctx, args)
	case "hook":
		if len(args) != 1 || args[0] != "claude" {
			return errors.New("usage: better-orchestrator hook claude")
		}

		if err := local.RecordClaudeHook(os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "record Claude subagent event:", err)
		}

		return nil
	}

	client, err := local.CoordinatorClient()
	if err != nil {
		return err
	}
	if err := client.EnsureSharedService(ctx); err != nil {
		return err
	}
	switch command {
	case "start":
		return runStart(ctx, client, args)
	case "profile":
		return runProfile(ctx, client, args)
	case "submit":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		var input core.SubmitInput
		reviewerFlags(flags, &input.Reviewer)
		flags.StringVar(&input.WorkerID, "worker", "", "worker ID")
		flags.StringVar(&input.Task, "task", "", "task or follow-up for the worker")
		flags.Func("model", "Codex model to apply when this request starts; other runtimes accept only the worker's own model", func(value string) error {
			input.Model = &value
			return nil
		})
		flags.Func("effort", "reasoning effort supported by the selected model; other runtimes accept only the worker's own effort", func(value string) error {
			input.Effort = &value
			return nil
		})
		flags.StringVar(&input.SubmissionID, "submission-id", "", "reuse this unique ID to recover the receipt when retrying")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 || input.WorkerID == "" || input.Task == "" {
			return errors.New("usage: better-orchestrator " + submitUsage)
		}

		return printJSON(client.Submit(ctx, input))
	case "list":
		if len(args) != 0 {
			return errors.New("usage: better-orchestrator list")
		}
		return printJSON(client.List(ctx))
	case "rename":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		var input core.RenameInput
		flags.StringVar(&input.WorkerID, "worker", "", "worker ID")
		flags.Func("name", "new display name, or empty to use the repository directory name", func(value string) error {
			input.Name = &value
			return nil
		})
		flags.Func("run", "new run label, or empty to clear the label", func(value string) error {
			input.RunLabel = &value
			return nil
		})
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 || input.WorkerID == "" || (input.Name == nil && input.RunLabel == nil) {
			return errors.New("usage: better-orchestrator " + renameUsage)
		}

		return printJSON(client.RenameWorker(ctx, input))
	case "claim":
		if len(args) != 1 || args[0] == "" {
			return errors.New("usage: better-orchestrator claim WORKER_ID")
		}
		return printJSON(client.ClaimWorker(ctx, args[0]))
	case "close":
		if len(args) != 1 || args[0] == "" {
			return errors.New("usage: better-orchestrator close WORKER_ID")
		}
		return printJSON(struct{}{}, client.CloseWorker(ctx, args[0]))
	case "cancel":
		if len(args) != 1 {
			return errors.New("usage: better-orchestrator cancel WORKER_ID")
		}

		return printJSON(client.Cancel(ctx, args[0]))
	case "changes":
		patch := len(args) == 2 && args[1] == "--patch"
		if len(args) == 0 || strings.HasPrefix(args[0], "-") || (len(args) != 1 && !patch) {
			return errors.New("usage: better-orchestrator changes REQUEST_ID [--patch]")
		}
		return printJSON(client.InspectRequestChanges(ctx, args[0], patch))
	case "review":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		var input core.ReviewRequestInput
		reviewerFlags(flags, &input.Reviewer)
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return errors.New("usage: better-orchestrator " + reviewUsage)
		}
		input.RequestID = args[0]
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || (input.Reviewer.Runtime == "" && len(input.Reviewer.Reviewers) == 0) {
			return errors.New("usage: better-orchestrator " + reviewUsage)
		}

		return printJSON(client.StartIndependentReview(ctx, input))
	case "github-pr":
		return runGitHubPR(ctx, client, args)
	case "github-feedback":
		return runGitHubFeedback(ctx, client, args)
	case "status":
		if len(args) != 1 {
			return errors.New("usage: better-orchestrator status REQUEST_ID")
		}
		return printJSON(client.Status(ctx, args[0]))
	default:
		return fmt.Errorf("unknown command %q\n%s", command, usage)
	}
}

func runWait(ctx context.Context, args []string) error {
	waitAny := len(args) == 1 && args[0] == "--any"
	replyOnly := len(args) == 2 && args[0] != "--any" && args[1] == "--reply"
	if len(args) == 0 || args[0] == "--reply" || (len(args) != 1 && !replyOnly) {
		return errors.New("usage: better-orchestrator " + waitUsage)
	}

	client, err := local.CoordinatorClient()
	if err != nil {
		return err
	}

	if waitAny {
		results, err := client.WaitAny(ctx)
		if err != nil {
			return err
		}

		encoder := json.NewEncoder(os.Stdout)
		for _, result := range results {
			if err := encoder.Encode(result); err != nil {
				return err
			}
		}

		return nil
	}

	if err := client.EnsureSharedService(ctx); err != nil {
		return err
	}

	result, err := client.Wait(ctx, args[0])
	if !replyOnly {
		return printJSON(result, err)
	}
	if err != nil {
		return err
	}

	if result.Status != "completed" || result.Reply == "" {
		if message, _, _ := strings.Cut(result.Error, "\n"); message != "" {
			return fmt.Errorf("request %s: %s", result.Status, message)
		}

		return fmt.Errorf("request %s without a reply", result.Status)
	}

	_, err = io.WriteString(os.Stdout, result.Reply)
	return err
}

func runMCP(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("mcp", flag.ContinueOnError)
	shared := flags.Bool("shared", false, "use the shared service started with 'serve'")
	sessionID := flags.String("session", os.Getenv("BETTER_ORCHESTRATOR_SESSION"), "resume this session")
	label := flags.String("name", os.Getenv("BETTER_ORCHESTRATOR_SESSION_NAME"), "session label shown in the TUI")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: better-orchestrator mcp [--shared | --session ID] [--name LABEL]")
	}

	if *shared {
		client, err := local.CoordinatorClient()
		if err != nil {
			return err
		}
		if err := client.EnsureSharedService(ctx); err != nil {
			return err
		}
		info := local.SessionInfo{ID: local.SharedSessionID, Label: "shared", Shared: true}
		describe := func() mcptools.SessionInfo {
			return mcptools.SessionInfo{SessionInfo: info, TUICommand: info.TUICommand(),
				Isolation: "Shared service: every coordinating agent under this account can address its workers."}
		}
		return mcptools.Serve(ctx, client, describe, nil)
	}

	directory, _ := os.Getwd()
	options := local.SessionOptions{
		ID: *sessionID, Label: *label, Directory: directory,
	}
	return local.ServeSession(ctx, codexBinary(), options, func(ctx context.Context, service *core.Service, session *local.Session) error {
		describe := func() mcptools.SessionInfo {
			info := session.Info()
			return mcptools.SessionInfo{SessionInfo: info, TUICommand: info.TUICommand(),
				Isolation: "Private session: only this MCP connection can start and address its workers. The user supervises them in the TUI."}
		}
		return mcptools.Serve(ctx, mcptools.InProcess{Service: service}, describe, session.SetClient)
	})
}

// startResult is the receipt of a started worker plus the command that opens
// the TUI on the worker's repository, ready to hand to the user.
type startResult struct {
	core.Receipt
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
