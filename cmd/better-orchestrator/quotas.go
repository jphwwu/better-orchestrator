package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/quotaview"
)

// quotaSource answers the plan limits of every account: the shared service,
// which is also where the MCP tool account_quotas asks.
type quotaSource interface {
	AccountQuotas(context.Context) (core.AccountQuotaReport, error)
}

func quotasFlags(table *bool) *flag.FlagSet {
	flags := flag.NewFlagSet("quotas", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(table, "table", false, "Print a table for people instead of JSON.")
	return flags
}

// runQuotas prints the plan limits of every account: as JSON, the same answer
// as the MCP tool account_quotas, or with --table as a table for people.
func runQuotas(ctx context.Context, args []string, out io.Writer, source quotaSource) error {
	var table bool
	flags := quotasFlags(&table)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return commandUsageError("quotas")
	}

	report, err := source.AccountQuotas(ctx)
	if err != nil {
		return err
	}
	if table {
		return quotaview.WriteTable(out, quotaview.Groups(report, time.Now(), time.Local))
	}
	return json.NewEncoder(out).Encode(report)
}

// reportClaudeCommand is the subcommand of quotas that a Claude Code
// statusline script runs.
const reportClaudeCommand = "report-claude"

// maxStatuslineInput bounds what the reporter reads from standard input.
const maxStatuslineInput = 1 << 20

// runReportClaude reads the JSON Claude Code passes to a statusline command
// and writes its rate_limits to plan-limits.json in the state directory. It
// needs no running service, prints nothing and never fails: a statusline
// must not break because of it. A failure goes to service.log of the state
// directory when that exists, else nowhere.
func runReportClaude(stdin io.Reader, now time.Time) {
	input, err := io.ReadAll(io.LimitReader(stdin, maxStatuslineInput))
	if err != nil {
		return
	}
	dir, err := local.StateDirectory()
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}

	if _, err := core.ReportClaudeStatusline(dir, input, now); err != nil && !errors.Is(err, core.ErrNoRateLimits) {
		quietServiceLog(dir, fmt.Sprintf("quotas report-claude: %v", err))
	}
}

// quietServiceLog appends one line to service.log in dir if the file exists.
func quietServiceLog(dir, line string) {
	file, err := os.OpenFile(filepath.Join(dir, "service.log"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer file.Close()
	log.New(file, "", log.LstdFlags).Println(line)
}
