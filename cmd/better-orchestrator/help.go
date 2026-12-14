package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	docsURL          = "https://github.com/jphwwu/better-orchestrator/blob/main/docs/"
	gettingStarted   = "getting-started.md"
	coordinatingHelp = "coordinating-agent.md"
)

type commandHelp struct {
	summary       string
	usage         []string
	description   string
	options       string
	examples      []string
	examplesFirst bool
	guide         string
	review        bool
}

var helpGroups = []struct {
	title    string
	commands []string
}{
	{"Supervise", []string{"tui", "demo", "sessions", "ps"}},
	{"Start and follow up", []string{"start", "models", "capabilities", "profile", "submit", "wait", "answer"}},
	{"Inspect", []string{"list", "status", "reply", "changes", "diagnose", "github-pr", "quotas"}},
	{"Review and corrections", []string{"review", "dismiss", "github-feedback"}},
	{"Lifecycle", []string{"rename", "claim", "close", "cancel", "restart"}},
	{"Service and MCP", []string{"serve", "mcp", "hook", "doctor", "version", "update"}},
}

func runHelp(out io.Writer, args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}

	command, rest := args[0], args[1:]
	if isHelpFlag(command) || command == "help" && len(rest) == 0 {
		_, err := io.WriteString(out, helpOverview())
		return true, err
	}

	switch {
	case command == "help" && !isHelpFlag(rest[0]):
		if len(rest) != 1 {
			return true, commandUsageError(command)
		}

		command = rest[0]
	case !commandHelpRequested(command, rest):
		return false, nil
	}

	page, ok := commandPages[command]
	if !ok {
		return true, unknownCommandError(command)
	}

	// Removed by copilot-runtime 09 when these options can join the
	// ordinary help pages.
	if copilot.Enabled() {
		switch command {
		case "start", "profile":
			page.options += `

Copilot configuration
Repeat --mcp-server for each owner-configured MCP server needed.
  --skill NAME       Repeat for each owner-configured skill needed.
  --copilot-config isolated|user
                     Import the owner's servers, skills and instructions.
                     User mode requires empty server and skill lists.`
		case "status":
			page.description += "\n\nmcp_server_statuses shows the reported state of each Copilot MCP server."
		}
	}
	_, err := io.WriteString(out, page.render())
	return true, err
}

func commandUsageError(command string) error {
	return fmt.Errorf("usage: better-orchestrator %s", strings.Join(commandPages[command].usage, " | "))
}

func unknownCommandError(command string) error {
	return fmt.Errorf("unknown command %q\n%s", command, helpOverview())
}

func isHelpFlag(arg string) bool {
	return arg == "--help" || arg == "-help" || arg == "-h"
}

func commandHelpRequested(command string, args []string) bool {
	if len(args) == 0 {
		return false
	}
	if isHelpFlag(args[0]) {
		return true
	}
	if !slices.ContainsFunc(args, isHelpFlag) {
		return false
	}

	switch command {
	case "profile":
		if isHelpFlag(args[1]) {
			return true
		}
		if args[0] != "save" && args[0] != "edit" {
			return len(args) == 3 && isHelpFlag(args[2])
		}
		args = args[2:]
	case "answer", "changes", "diagnose", "review", "github-pr", "github-feedback", "cancel", "restart":
		args = args[1:]
	case "dismiss":
		if len(args) < 2 {
			return false
		}
		args = args[2:]
	case "wait", "status", "submit", "close":
		_, args = splitRequestArgs(args)
	case "claim", "hook", "reply":
		return len(args) == 2 && isHelpFlag(args[1])
	}

	flags := commandFlagSet(command)
	if flags == nil {
		return false
	}

	// Follow the real parser so a flag value such as --task --help stays a value.
	flags.SetOutput(io.Discard)
	return errors.Is(flags.Parse(args), flag.ErrHelp)
}

func commandFlagSet(command string) *flag.FlagSet {
	switch command {
	case "tui":
		flags, _, _ := tuiFlags()
		return flags
	case "ps":
		flags, _, _ := psFlags()
		return flags
	case "close":
		return closeFlags(new(bool))
	case "start":
		flags, _ := startFlags(new(core.StartInput))
		return flags
	case "models":
		return modelsFlags(new(modelsOptions))
	case "capabilities":
		return capabilitiesFlags(new(capabilitiesOptions))
	case "quotas":
		return quotasFlags()
	case "profile":
		return profileFlags("edit", new(core.WorkerProfileInput))
	case "submit":
		return submitFlags(new(core.SubmitInput))
	case "wait":
		return waitFlags(new(waitOptions))
	case "answer":
		return answerFlags(new(core.AnswerQuestionInput))
	case "status":
		flags, _, _ := statusFlags()
		return flags
	case "changes":
		flags, _ := changesFlags()
		return flags
	case "review":
		return reviewFlags(new(core.ReviewRequestInput))
	case "dismiss":
		return dismissFlags(new(core.DismissFindingInput))
	case "cancel":
		return cancelFlags(new(core.CancelOptions))
	case "restart":
		return restartFlags(new(core.RestartInput))
	case "github-pr":
		return githubPRFlags(new(core.GitHubPRInput))
	case "github-feedback":
		return githubFeedbackFlags(new(core.GitHubFeedbackInput))
	case "rename":
		return renameFlags(new(core.RenameInput))
	case "list":
		return listFlags(new(bool), new(bool), new(string))
	case "mcp":
		flags, _, _, _ := mcpFlags()
		return flags
	case "doctor":
		flags, _, _ := doctorFlags()
		return flags
	case "update":
		flags, _ := updateFlags()
		return flags
	case "version":
		flags, _ := versionFlags()
		return flags
	default:
		return nil
	}
}

func helpOverview() string {
	var out strings.Builder
	out.WriteString("Usage: better-orchestrator [COMMAND]\n\n")
	out.WriteString("Run without a command to open the supervision terminal.\n")
	for _, group := range helpGroups {
		fmt.Fprintf(&out, "\n%s\n", group.title)
		for _, name := range group.commands {
			fmt.Fprintf(&out, "  %-17s %s\n", name, commandPages[name].summary)
		}
	}
	out.WriteString("\nRun better-orchestrator help COMMAND or better-orchestrator COMMAND --help for options and examples.\n")
	return out.String()
}

func (page commandHelp) render() string {
	var out strings.Builder
	for index, usage := range page.usage {
		prefix := "       "
		if index == 0 {
			prefix = "Usage: "
		}
		fmt.Fprintf(&out, "%sbetter-orchestrator %s\n", prefix, usage)
	}
	if page.examplesFirst {
		page.writeExamples(&out)
	}

	fmt.Fprintf(&out, "\n%s\n", page.description)
	if page.options != "" {
		fmt.Fprintf(&out, "\n%s\n", page.options)
	}
	if page.review {
		fmt.Fprintf(&out, "\n%s\n\n%s\n", reviewOptions, correctionRoundsHelp)
	}

	if !page.examplesFirst {
		page.writeExamples(&out)
	}

	fmt.Fprintf(&out, "\nRead more in %s%s\n", docsURL, page.guide)
	return out.String()
}

func (page commandHelp) writeExamples(out *strings.Builder) {
	out.WriteString("\nExamples\n")
	for _, example := range page.examples {
		fmt.Fprintf(out, "  better-orchestrator %s\n", example)
	}
}
