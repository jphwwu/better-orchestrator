package main

import (
	"context"
	"flag"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/doctor"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func updateFlags() (*flag.FlagSet, *bool) {
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	wait := flags.Bool("wait", false, "wait up to two hours for all shared workers to become idle")
	return flags, wait
}

func runUpdate(ctx context.Context, args []string, out io.Writer) error {
	// The updater runs this on the installed executable after service readiness.
	if len(args) == 1 && args[0] == "--sync-skill" {
		return syncSkill(out)
	}
	flags, wait := updateFlags()
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("update")
	}

	// Only the registrations are read, so a missing state directory or home
	// cannot stop the update: it then names the restart for every client.
	var harnesses []string
	if stateDir, err := local.StateDirectory(); err == nil {
		if env, err := doctor.DefaultEnvironment(stateDir); err == nil {
			harnesses = doctor.RegisteredHarnesses(env)
		}
	}

	return local.Update(ctx, *wait, out, harnesses)
}
