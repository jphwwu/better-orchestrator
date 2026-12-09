package main

import (
	"context"
	"flag"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func runDismiss(ctx context.Context, args []string) error {
	input, err := parseDismissArgs(args)
	if err != nil {
		return err
	}

	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}

	return printJSON(client.DismissFinding(ctx, input))
}

// parseDismissArgs reads dismiss REQUEST_ID FINDING_ID --reason TEXT.
func parseDismissArgs(args []string) (core.DismissFindingInput, error) {
	var input core.DismissFindingInput
	if len(args) < 2 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		return input, commandUsageError("dismiss")
	}

	input.RequestID, input.FindingID = args[0], args[1]
	flags := dismissFlags(&input)
	if err := flags.Parse(args[2:]); err != nil {
		return input, err
	}
	if flags.NArg() != 0 || input.RequestID == "" || input.FindingID == "" || strings.TrimSpace(input.Reason) == "" {
		return input, commandUsageError("dismiss")
	}

	return input, nil
}

func dismissFlags(input *core.DismissFindingInput) *flag.FlagSet {
	flags := flag.NewFlagSet("dismiss", flag.ContinueOnError)
	flags.StringVar(&input.Reason, "reason", "", "why the finding does not apply")
	return flags
}
