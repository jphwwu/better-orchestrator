// Package quotaview turns an account_quotas answer into the lines that the
// TUI's Quotas view and quotas --table show: per provider one line per window
// or balance with what is left, the reset in local time, the age of the value
// and its status with the reason.
package quotaview

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// UpdateServiceReason is what a source that the service did not send says: the
// service runs an older build.
const UpdateServiceReason = "the service runs an older build without this source; update the service: better-orchestrator update"

// Group is one provider.
type Group struct {
	Source string
	// Label is the provider's name for people.
	Label  string
	Status string
	// Reason says why the provider is stale or has no data, or what to know
	// about its values.
	Reason string
	Rows   []Row
}

// Row is one window or balance.
type Row struct {
	Name   string
	Left   string
	Reset  string
	Age    string
	Status string
	// Reason says why this one value is stale.
	Reason string
}

var labels = map[string]string{
	core.QuotaSourceCodex:      "Codex",
	core.QuotaSourceClaude:     "Claude Code",
	core.QuotaSourceCopilot:    "GitHub Copilot",
	core.QuotaSourceOpenCodeGo: "OpenCode Go",
	core.QuotaSourceOpenRouter: "OpenRouter",
	core.QuotaSourceReporter:   "OpenCode reporter",
}

// Label is the name of a source for people.
func Label(source string) string {
	if label, found := labels[source]; found {
		return label
	}
	return source
}

// Groups lists every source this build knows, in its order, and then any
// other the service sent. A known source the service did not send stands
// there with UpdateServiceReason.
func Groups(report core.AccountQuotaReport, now time.Time, location *time.Location) []Group {
	sent := map[string]core.AccountQuotaSource{}
	var order []string
	for _, source := range report.Sources {
		sent[source.Source] = source
		order = append(order, source.Source)
	}
	names := slices.Clone(core.QuotaSources)
	for _, name := range order {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	var groups []Group
	for _, name := range names {
		source, found := sent[name]
		if !found {
			groups = append(groups, Group{Source: name, Label: Label(name), Status: core.QuotaNoData, Reason: UpdateServiceReason})
			continue
		}
		group := Group{Source: name, Label: Label(name), Status: source.Status, Reason: source.Reason}
		for _, limit := range source.Limits {
			group.Rows = append(group.Rows, row(source, limit, now, location))
		}
		groups = append(groups, group)
	}

	return groups
}

func row(source core.AccountQuotaSource, limit core.AccountQuotaLimit, now time.Time, location *time.Location) Row {
	result := Row{Name: limit.Name, Left: Left(limit), Reset: Reset(limit.ResetsAt, now, location), Age: Age(limit.AgeSeconds), Status: source.Status}
	if limit.ReadAt.IsZero() {
		result.Age = Age(source.AgeSeconds)
	}
	if limit.ResetPeriod != "" {
		result.Reset = strings.TrimSpace(result.Reset + " (" + limit.ResetPeriod + ")")
	}
	if limit.Stale {
		result.Status, result.Reason = core.QuotaStale, limit.StaleReason
	}
	if limit.Status != "" && limit.Status != "allowed" && limit.Status != "ok" {
		result.Status = strings.TrimSpace(result.Status + " · " + limit.Status)
	}
	return result
}

// Left says what is left of a limit: a share, an amount in USD, a count with
// its unit, or a balance as the provider sent it.
func Left(limit core.AccountQuotaLimit) string {
	switch {
	case limit.Unlimited:
		return "unlimited"
	case limit.RemainingUSD != nil && limit.LimitUSD != nil:
		return fmt.Sprintf("$%.2f of $%.2f left", *limit.RemainingUSD, *limit.LimitUSD)
	case limit.RemainingUSD != nil:
		return fmt.Sprintf("$%.2f left", *limit.RemainingUSD)
	case limit.RemainingPercent != nil:
		return percent(*limit.RemainingPercent) + " left"
	case limit.Remaining != nil && limit.Entitled != nil:
		return strings.TrimSpace(fmt.Sprintf("%s of %s %s left", number(*limit.Remaining), number(*limit.Entitled), limit.Unit))
	case limit.Remaining != nil:
		return strings.TrimSpace(fmt.Sprintf("%s %s left", number(*limit.Remaining), limit.Unit))
	case limit.UsedPercent != nil:
		return percent(max(100-*limit.UsedPercent, 0)) + " left"
	case limit.Balance != "":
		return "balance " + limit.Balance
	case limit.HasCredits != nil && !*limit.HasCredits:
		return "no credits"
	case limit.Used != nil:
		return strings.TrimSpace(fmt.Sprintf("%s %s used", number(*limit.Used), limit.Unit))
	}
	return "–"
}

func percent(value float64) string {
	return strconv.FormatFloat(value, 'f', 0, 64) + "%"
}

func number(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// Reset is the reset time in local time: the time alone within the next day,
// else with the date.
func Reset(at, now time.Time, location *time.Location) string {
	if at.IsZero() {
		return ""
	}
	if location == nil {
		location = time.Local
	}
	local := at.In(location)
	if !at.Before(now) && at.Sub(now) < 24*time.Hour {
		return local.Format("15:04")
	}
	if local.Year() != now.In(location).Year() {
		return local.Format("2 Jan 2006 15:04")
	}
	return local.Format("Mon 2 Jan 15:04")
}

// Age says how old a value is.
func Age(seconds int64) string {
	age := time.Duration(seconds) * time.Second
	switch {
	case age < time.Minute:
		return "<1m"
	case age < time.Hour:
		return fmt.Sprintf("%dm", int(age.Minutes()))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(age.Hours()), int(age.Minutes())%60)
	}
	return fmt.Sprintf("%dd", int(age.Hours()/24))
}

type tableLine struct {
	cells   []string
	reasons []string
}

// WriteTable writes the groups as a table, the reasons indented under their
// provider. Every reason is shown in full, so a line can run past the
// terminal's width.
func WriteTable(out io.Writer, groups []Group) error {
	header := []string{"PROVIDER", "LIMIT", "LEFT", "RESETS", "AGE", "STATUS"}
	var lines []tableLine
	for _, group := range groups {
		if len(group.Rows) == 0 {
			lines = append(lines, tableLine{cells: []string{group.Label, "–", "–", "", "", group.Status}})
		}
		for index, row := range group.Rows {
			label := ""
			if index == 0 {
				label = group.Label
			}
			entry := tableLine{cells: []string{label, row.Name, row.Left, row.Reset, row.Age, row.Status}}
			if row.Reason != "" {
				entry.reasons = append(entry.reasons, row.Name+": "+row.Reason)
			}
			lines = append(lines, entry)
		}
		if group.Reason != "" {
			lines[len(lines)-1].reasons = append(lines[len(lines)-1].reasons, group.Reason)
		}
	}

	widths := make([]int, len(header))
	for _, entry := range append([]tableLine{{cells: header}}, lines...) {
		for index, cell := range entry.cells {
			widths[index] = max(widths[index], len([]rune(cell)))
		}
	}
	format := func(cells []string) string {
		var builder strings.Builder
		for index, cell := range cells {
			if index == len(cells)-1 {
				builder.WriteString(cell)
				break
			}
			builder.WriteString(cell + strings.Repeat(" ", widths[index]-len([]rune(cell))+2))
		}
		return strings.TrimRight(builder.String(), " ")
	}

	if _, err := fmt.Fprintln(out, format(header)); err != nil {
		return err
	}
	for _, entry := range lines {
		if _, err := fmt.Fprintln(out, format(entry.cells)); err != nil {
			return err
		}
		for _, reason := range entry.reasons {
			if _, err := fmt.Fprintln(out, "    "+reason); err != nil {
				return err
			}
		}
	}
	return nil
}
