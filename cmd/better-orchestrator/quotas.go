package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// quotaSource answers the plan limits of every account: the shared service,
// which is also where the MCP tool account_quotas asks.
type quotaSource interface {
	AccountQuotas(context.Context) (core.AccountQuotaReport, error)
}

func quotasFlags() *flag.FlagSet {
	flags := flag.NewFlagSet("quotas", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

// runQuotas prints, as JSON, the plan limits of every account: the same
// answer as the MCP tool account_quotas. It starts no Codex or Claude process.
func runQuotas(ctx context.Context, args []string, out io.Writer, source quotaSource) error {
	flags := quotasFlags()
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return commandUsageError("quotas")
	}

	report, err := source.AccountQuotas(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
