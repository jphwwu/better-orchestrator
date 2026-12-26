package main

import (
	"context"
	"flag"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func runGitHubPR(ctx context.Context, client *local.Client, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return commandUsageError("github-pr")
	}

	input := core.GitHubPRInput{WorkerID: args[0]}
	flags := githubPRFlags(&input)
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("github-pr")
	}

	return printJSON(client.InspectGitHubPR(ctx, input))
}

func runGitHubFeedback(ctx context.Context, client *local.Client, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return commandUsageError("github-feedback")
	}

	input := core.GitHubFeedbackInput{WorkerID: args[0]}
	flags := githubFeedbackFlags(&input)
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || input.PR == "" || input.Head == "" || len(input.FindingIDs) == 0 {
		return commandUsageError("github-feedback")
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
	flags.StringVar(&input.SubmissionID, "submission-id", "", "reuse this unique ID to recover the receipt when retrying")
	flags.Func("finding", "Finding ID returned by inspection for the selected check or review thread", func(id string) error {
		input.FindingIDs = append(input.FindingIDs, id)
		return nil
	})
	return flags
}
