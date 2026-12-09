package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/doctor"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// errReported marks a failure whose report is already printed, so main only
// sets the exit code.
var errReported = errors.New("setup check failed")

func doctorFlags() (*flag.FlagSet, *bool, *bool) {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the report as JSON")

	offline := flags.Bool("offline", false, "skip the check for a newer build on main")
	return flags, asJSON, offline
}

// runDoctor prints the setup report. It only reads: it starts no service and
// writes no file. It returns errReported when a needed check failed.
func runDoctor(ctx context.Context, args []string, out io.Writer) error {
	flags, asJSON, offline := doctorFlags()
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("doctor")
	}

	stateDir, err := local.StateDirectory()
	if err != nil {
		return err
	}
	env, err := doctor.DefaultEnvironment(stateDir)
	if err != nil {
		return err
	}

	env.Offline = *offline
	report := doctor.Run(ctx, env)
	if *asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return err
		}
	} else {
		report.Write(out)
	}
	if !report.OK {
		return errReported
	}

	return nil
}
