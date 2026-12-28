package tui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// workerDetailLines are the numbers behind the conversation header, and the
// details the header leaves out: model and reasoning, billing and quota, the
// elapsed time, the context meter and the token counts.
func (m model) workerDetailLines(width int) []string {
	s := m.theme()

	if !m.hasSelectedWorker() {
		return nil
	}

	worker := m.data.Workers[m.selected]
	modelName := effectiveWorkerModel(worker)
	modelLabel := modelSettingLabel(modelName)
	if usage := worker.Usage; usage != nil && usage.EffectiveModel != "" {
		requested := usage.RequestedModel
		if requested == "" {
			requested = worker.Model
		}

		if requested != "" && requested != usage.EffectiveModel {
			modelLabel = oneLine(requested) + " → " + modelLabel
		}
	}

	settings := "Model " + modelLabel
	effort := effectiveWorkerEffort(worker)
	reasoning := "Reasoning " + modelSettingLabel(effort)
	switch {
	case modelName == "" && effort == "":
		settings = "Model and reasoning · " + defaultModelSetting
	case lipgloss.Width(settings+" · "+reasoning) <= width:
		settings += " · " + reasoning
	default:
		settings += "\n" + reasoning
	}

	if worker.Runtime == core.RuntimeOpenCode || worker.Runtime == core.RuntimeClaudeCode || worker.Runtime == core.RuntimeCopilot {
		settings = worker.Runtime.Label()
		if worker.Provider != "" {
			settings += " · " + oneLine(worker.Provider)
		}
		settings += " · " + modelLabel
		// A saved profile shows its effort; so does an effort the runtime
		// confirmed for the session.
		confirmed := worker.Usage != nil && worker.Usage.EffectiveEffort != ""
		if (worker.Profile != "" || confirmed) && effort != "" {
			settings += " · " + reasoning
		}
	}

	lines := statusLines(settings, width, s.muted)
	if worker.Profile != "" {
		profile := "Profile " + oneLine(worker.Profile) + " · " + oneLine(worker.Role)
		if worker.Kind != "" {
			profile += " · " + oneLine(worker.Kind)
		}

		lines = append(statusLines(profile, width, s.muted), lines...)
	}
	if worker.Runtime == core.RuntimeOpenCode || worker.Runtime == core.RuntimeCopilot {
		billing := "Billing unknown"
		switch worker.BillingMode {
		case opencode.BillingUnknown, "":
			if worker.Runtime == core.RuntimeOpenCode && worker.Provider == core.QuotaSourceOpenCodeGo {
				billing += "\nEstimates cannot confirm charges.\nEven $0 can use plan quota.\nOpenCode Go limits · Ctrl+A"
			}
		case opencode.BillingChatGPT:
			billing = "Billing ChatGPT plan"
		case opencode.BillingAPI:
			billing = "Billing API"
		case opencode.BillingCopilot:
			billing = "Billing Copilot AI credits"
		}

		lines = append(lines, statusLines(billing, width, s.muted)...)
		for _, line := range accountQuotaLines(worker.AccountQuota, time.Now()) {
			lines = append(lines, statusLines(line, width, s.muted)...)
		}
	}
	if latest := worker.LatestRequestCost; latest != nil && latest.Credits != nil {
		lines = append(lines, statusLines("Latest request · "+latest.Credits.Summary(), width, s.muted)...)
	}
	if worker.NextPaidStep != "" {
		lines = append(lines, statusLines("Optional "+oneLine(worker.NextPaidStep)+" · price unknown", width, s.muted)...)
	}
	if b := worker.RunBudget; b != nil {
		status := "budget unknown"
		if position := m.data.RunCostReports[worker.RunCostGroup].Budget; position != nil && position.Error == "" {
			status = "remainder unknown"
			if position.RemainingNanoAIU != nil {
				status = fmt.Sprintf("%d nano-AIU available", *position.RemainingNanoAIU)
			}
			status += fmt.Sprintf(" · %d reserved", position.ReservedNanoAIU)
		}
		lines = append(lines, statusLines(status+fmt.Sprintf(" · %d per start (nano-AIU)", b.ReserveNanoAIU), width, s.muted)...)
	}
	if worker.CreditCap != nil {
		lines = append(lines, statusLines(worker.CreditCap.Summary, width, s.muted)...)
	}
	if worker.ModelCall != nil {
		lines = append(lines, statusLines(worker.ModelCall.Summary, width, s.muted)...)
	}

	if worker.Runtime == core.RuntimeCodex || worker.Runtime == "" {
		lines = append(lines, statusLines("Codex can read outside the project, even in read-only mode. For isolation, use a separate account with only the required files.", width, s.warning)...)
	}
	for _, repo := range worker.GitHubRead {
		lines = append(lines, statusLines("GitHub read "+oneLine(repo), width, s.muted)...)
	}
	for _, path := range worker.ReadPaths {
		lines = append(lines, statusLines("Read path "+oneLine(path), width, s.muted)...)
	}

	if worker.MCPServers != nil && len(worker.MCPServers) == 0 {
		lines = append(lines, statusLines("MCP servers: none", width, s.muted)...)
	}
	reported := make(map[string]bool, len(worker.MCPServerStatuses))
	for _, server := range worker.MCPServerStatuses {
		reported[server.Name] = true
	}
	for _, name := range worker.MCPServers {
		if !reported[name] {
			lines = append(lines, statusLines("MCP server "+oneLine(name), width, s.muted)...)
		}
	}

	for _, server := range worker.MCPServerStatuses {
		line := "MCP server " + oneLine(server.Name) + " · " + oneLine(server.State)
		if server.Detail != "" {
			line += " · " + oneLine(server.Detail)
		}
		lines = append(lines, statusLines(line, width, s.muted)...)
	}

	for _, command := range worker.CheckCommands {
		lines = append(lines, statusLines("Check "+oneLine(command), width, s.muted)...)
	}
	if worker.EnvFile != "" {
		lines = append(lines, statusLines("Env file "+oneLine(worker.EnvFile), width, s.muted)...)
	}
	if len(worker.AllowLocalhost) > 0 {
		lines = append(lines, statusLines(sandbox.NetworkDescription(worker.AllowLocalhost), width, s.muted)...)
	}
	if worker.SimulatorTests {
		lines = append(lines, statusLines("Simulator tests listed in .better-orchestrator/simulator-tests", width, s.muted)...)
	}

	if elapsed, running := m.requestElapsed(worker); running {
		lines = append(lines, statusLines("Elapsed "+formatElapsed(elapsed), width, s.muted)...)
	}

	if usage := worker.Usage; usage != nil {
		if usage.ContextPercent != nil {
			percent := *usage.ContextPercent
			context := "Context " + contextPercentLabel(percent)
			style := s.muted
			if threshold := m.contextWarningThreshold(); threshold > 0 && percent >= float64(threshold) {
				context = "! " + context
				style = s.warning
			}

			context += contextBar(percent, width-lipgloss.Width(context))
			lines = append(lines, statusLines(context, width, style)...)
		}

		if usage.Latest != nil {
			totals := fmt.Sprintf("Latest %d tokens · Lifetime %d tokens", usage.Latest.TotalTokens, usage.Total.TotalTokens)
			lines = append(lines, statusLines(totals, width, s.muted)...)
			lines = append(lines, statusLines(tokenDetail("Latest", *usage.Latest), width, s.muted)...)
			lines = append(lines, statusLines(tokenDetail("Lifetime", usage.Total), width, s.muted)...)
		} else if usage.TokensNotReported {
			lines = append(lines, statusLines("Token usage not reported", width, s.muted)...)
		}
	}

	for _, id := range worker.RequestIDs {
		request := m.data.Requests[id]
		text := "not reported"
		if request.Cost != nil && request.Cost.Summary != "" {
			text = oneLine(request.Cost.Summary)
		}
		lines = append(lines, statusLines(oneLine(id)+" · "+text, width, s.muted)...)
		if total := request.CostTotal; total != nil && total.Summary != "" {
			lines = append(lines, statusLines("Including related requests · "+oneLine(total.Summary), width, s.muted)...)
		}
	}
	return lines
}

// accountQuotaLines describes a quota the service reported. No quota at all
// shows nothing: the service omits it where nothing is known, for example for
// a Copilot worker whose query failed, and says "unavailable" where it is.
func accountQuotaLines(quota *core.AccountQuota, now time.Time) []string {
	if quota == nil {
		return nil
	}
	if len(quota.Windows) == 0 && !quota.Unlimited {
		return []string{"Quota unavailable"}
	}

	var lines []string
	if quota.Status == "stale" {
		age := max(0, int64(now.Sub(quota.ReportedAt)/time.Minute))
		lines = append(lines, "Quota stale · "+minutesLabel(age)+" old")
	}
	if quota.Unlimited {
		lines = append(lines, "Quota unlimited")
	}

	for _, window := range quota.Windows {
		// A Copilot allowance has no duration: it renews on a date.
		label := "Quota "
		if window.DurationMinutes > 0 {
			label += minutesLabel(window.DurationMinutes) + " "
		}

		label += strconv.FormatFloat(window.Remaining, 'f', -1, 64) + "% left"
		if !window.ResetsAt.IsZero() {
			reset := window.ResetsAt.In(now.Location())
			resetLabel := reset.Format("15:04")
			if reset.Year() != now.Year() || reset.YearDay() != now.YearDay() {
				resetLabel = reset.Format("Jan 2 15:04")
			}

			label += " · reset " + resetLabel
		}

		lines = append(lines, label)
	}

	return lines
}

func statusLines(text string, width int, style lipgloss.Style) []string {
	lines := strings.Split(ansi.Wrap(text, width, ""), "\n")
	for index, line := range lines {
		lines[index] = style.Render(line)
	}

	return lines
}

func tokenDetail(label string, counts core.TokenCounts) string {
	detail := fmt.Sprintf("%s · %d in · %d cached · %d out · %d reasoning",
		label, counts.InputTokens, counts.CachedInputTokens, counts.OutputTokens, counts.ReasoningOutputTokens)
	if counts.CacheWriteInputTokens > 0 {
		detail += fmt.Sprintf(" · %d cache write", counts.CacheWriteInputTokens)
	}

	return detail
}

// contextPercentLabel is the one way the TUI writes context usage: whole
// percent, rounded half away from zero, so a worker reads the same on every
// screen.
func contextPercentLabel(percent float64) string {
	return strconv.FormatFloat(math.Round(percent), 'f', 0, 64) + "%"
}

func contextBar(percent float64, width int) string {
	const barCells = 10
	const decorationCells = len(" []")
	cells := min(barCells, width-decorationCells)
	if cells <= 0 {
		return ""
	}

	filled := int(math.Round(float64(cells) * min(max(percent, 0), 100) / 100))
	return " [" + strings.Repeat("█", filled) + strings.Repeat("░", cells-filled) + "]"
}

func effectiveWorkerModel(worker core.Worker) string {
	if worker.EffectiveModel != "" {
		return worker.EffectiveModel
	}
	if usage := worker.Usage; usage != nil && usage.EffectiveModel != "" {
		return usage.EffectiveModel
	}

	return worker.Model
}

func effectiveWorkerEffort(worker core.Worker) string {
	if usage := worker.Usage; usage != nil && usage.EffectiveEffort != "" {
		return usage.EffectiveEffort
	}

	return worker.Effort
}
