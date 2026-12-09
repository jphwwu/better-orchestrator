package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

func versionFlags() (*flag.FlagSet, *bool) {
	flags := flag.NewFlagSet("version", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the build as JSON")
	return flags, asJSON
}

func runVersion(args []string, out io.Writer, build buildinfo.Build) error {
	flags, asJSON := versionFlags()
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("version")
	}

	if *asJSON {
		return json.NewEncoder(out).Encode(build)
	}
	_, err := fmt.Fprintln(out, build)
	return err
}
