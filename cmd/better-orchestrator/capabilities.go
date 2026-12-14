package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// capabilitySource answers what each runtime offers: the shared service,
// which is also where the MCP tool runtime_capabilities asks.
type capabilitySource interface {
	RuntimeCapabilities(context.Context, core.RuntimeCapabilitiesInput) (core.RuntimeCapabilityReport, error)
}

type capabilitiesOptions struct {
	runtime string
	role    string
}

func capabilitiesFlags(options *capabilitiesOptions) *flag.FlagSet {
	flags := flag.NewFlagSet("capabilities", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.runtime, "runtime", "", "describe only this runtime: codex, opencode, claude-code or copilot")
	flags.StringVar(&options.role, "role", "", "describe only this role: read-only or writing")
	return flags
}

// runCapabilities prints, as JSON, what each runtime offers each role: the
// same answer as the MCP tool runtime_capabilities. It starts no runtime
// session.
func runCapabilities(ctx context.Context, args []string, out io.Writer, source capabilitySource) error {
	var options capabilitiesOptions
	flags := capabilitiesFlags(&options)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return commandUsageError("capabilities")
	}

	report, err := source.RuntimeCapabilities(ctx, core.RuntimeCapabilitiesInput{Runtime: core.Runtime(options.runtime), Role: options.role})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
