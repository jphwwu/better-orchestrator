package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

func runJointCheck(ctx context.Context, args []string, out io.Writer) error {
	flags, repository := jointCheckFlags()
	if err := flags.Parse(args); err != nil || flags.NArg() < 2 || *repository == "" {
		return commandUsageError("joint-check")
	}
	seen := make(map[string]bool)
	for _, id := range flags.Args() {
		if id == "" || strings.HasPrefix(id, "-") || seen[id] {
			return fmt.Errorf("select distinct writer IDs from list: %q is invalid or repeated", id)
		}
		seen[id] = true
	}
	path, err := filepath.Abs(*repository)
	if err != nil {
		return err
	}
	client, err := local.CoordinatorClient()
	if err != nil {
		return err
	}
	report, err := client.JointCheck(ctx, path, flags.Args())
	if report.Blocker == "" && err != nil {
		return err
	}
	if writeErr := json.NewEncoder(out).Encode(report); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return errReported
	}
	return nil
}

func jointCheckFlags() (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet("joint-check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags, flags.String("repo", ".", "clean target checkout")
}
