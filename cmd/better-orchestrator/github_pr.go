package main

import (
	"context"
	"errors"
	"flag"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const githubPRUsage = "github-pr WORKER_ID [--pr PR] [--refresh]"
const githubFeedbackUsage = "github-feedback WORKER_ID --pr OWNER/REPO#NUMBER --head SHA --finding ID [--finding ID ...]"

func runGitHubPR(ctx context.Context, client *local.Client, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: better-orchestrator " + githubPRUsage)
	}

	input := core.GitHubPRInput{WorkerID: args[0]}
	flags := githubPRFlags(&input)
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: better-orchestrator " + githubPRUsage)
	}

	return printJSON(client.InspectGitHubPR(ctx, input))
}

func runGitHubFeedback(ctx context.Context, client *local.Client, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: better-orchestrator " + githubFeedbackUsage)
	}

	input := core.GitHubFeedbackInput{WorkerID: args[0]}
	flags := githubFeedbackFlags(&input)
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || input.PR == "" || input.Head == "" || len(input.FindingIDs) == 0 {
		return errors.New("usage: better-orchestrator " + githubFeedbackUsage)
	}

	return printJSON(client.SubmitGitHubFeedback(ctx, input))
}

func githubPRFlags(input *core.GitHubPRInput) *flag.FlagSet {
	flags := flag.NewFlagSet("github-pr", flag.ContinueOnError)
	flags.StringVar(&input.PR, "pr", "", "number, OWNER/REPO#NUMBER, or GitHub pull request URL")
	flags.BoolVar(&input.Refresh, "refresh", false, "refresh GitHub data now")
	return flags
}

func githubFeedbackFlags(input *core.GitHubFeedbackInput) *flag.FlagSet {
	flags := flag.NewFlagSet("github-feedback", flag.ContinueOnError)
	flags.StringVar(&input.PR, "pr", "", "qualified GitHub pull request")
	flags.StringVar(&input.Head, "head", "", "observed pull request head SHA")
	flags.Func("finding", "Finding ID returned by inspection for the selected check or review thread", func(id string) error {
		input.FindingIDs = append(input.FindingIDs, id)
		return nil
	})
	return flags
}
