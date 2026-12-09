package main

import (
	"context"
	"flag"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

func updateFlags() (*flag.FlagSet, *bool) {
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	wait := flags.Bool("wait", false, "wait up to two hours for all shared workers to become idle")
	return flags, wait
}

func runUpdate(ctx context.Context, args []string, out io.Writer) error {
	flags, wait := updateFlags()
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("update")
	}

	return local.Update(ctx, *wait, out)
}
