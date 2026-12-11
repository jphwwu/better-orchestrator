package doctor

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// copilotConfig writes a ~/.copilot/mcp-config.json in the temporary home.
// Its other servers hold secrets that no output may show.
func (f *fixture) copilotConfig(entry string) {
	f.t.Helper()
	writeFile(f.t, filepath.Join(f.home, ".copilot", "mcp-config.json"), `{"mcpServers":{
  "remote": {"type": "http", "url": "https://example.test/mcp", "headers": {"Authorization": "Bearer SECRET-HEADER"}},
  "local": {"type": "local", "command": "node", "args": ["server.js"], "env": {"API_TOKEN": "SECRET-ENV"}}`+entry+`}}`, 0o600)
}

func (f *fixture) copilotOwnEntry(command string, args ...string) string {
	quoted, _ := json.Marshal(args)

	return `,
  "better-orchestrator": {"type": "local", "command": "` + command + `", "args": ` + string(quoted) + `, "env": {"TOKEN": "SECRET-OWN"}, "tools": ["*"]}`
}

func writeReport(report Report) string {
	var out strings.Builder
	report.Write(&out)
	data, _ := json.Marshal(report)

	return out.String() + string(data)
}

func TestMissingCopilotRegistrationIsANoteThatNamesWhatCopilotCannotDo(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")

	report := Run(context.Background(), f.env)
	check := f.check(report, "copilot-cli-mcp")

	if check.Status != Note || !report.OK {
		t.Errorf("check = %+v, ok = %v, want a note that does not fail the report", check, report.OK)
	}
	for _, want := range []string{"none found", "cannot own workers", "wait --any", "not a recognized conversation"} {
		if !strings.Contains(check.Summary, want) {
			t.Errorf("summary %q lacks %q", check.Summary, want)
		}
	}
	if !strings.HasPrefix(check.Fix, "copilot mcp add better-orchestrator -- ") || !strings.HasSuffix(check.Fix, " mcp --shared") {
		t.Errorf("fix = %q, want the copilot add command", check.Fix)
	}
}

func TestCopilotOnlyRegistrationCountsAsRegistered(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.copilotConfig(f.copilotOwnEntry(f.env.Executable, "mcp", "--shared"))

	report := Run(context.Background(), f.env)

	if check := f.check(report, "copilot-cli-mcp-user"); check.Status != OK || !strings.Contains(check.Summary, "cannot own workers") {
		t.Errorf("copilot = %+v, want ok with the limits named", check)
	}
	for _, id := range []string{"claude-code-mcp", "codex-mcp"} {
		if check := f.check(report, id); check.Status != Note {
			t.Errorf("%s = %+v, want a note once Copilot CLI is registered", id, check)
		}
	}
	if !report.OK {
		t.Errorf("report = %+v, want ok", report)
	}
}

func TestBrokenCopilotRegistrationIsANoteNeverAFailure(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")
	f.copilotConfig(f.copilotOwnEntry(filepath.Join(f.home, "gone", "better-orchestrator"), "mcp", "--shared"))

	report := Run(context.Background(), f.env)

	check := f.check(report, "copilot-cli-mcp-user")
	if check.Status != Note || !strings.Contains(check.Summary, "does not exist") || !strings.HasPrefix(check.Fix, "copilot mcp remove better-orchestrator && copilot mcp add") || !report.OK {
		t.Errorf("check = %+v, ok = %v, want a note with the fix", check, report.OK)
	}
}

func TestUnreadableCopilotConfigIsANoteWithoutItsContent(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")
	writeFile(t, filepath.Join(f.home, ".copilot", "mcp-config.json"), `{"mcpServers": SECRET-BROKEN`, 0o600)

	report := Run(context.Background(), f.env)

	check := f.check(report, "copilot-cli-mcp")
	if check.Status != Note || !strings.Contains(check.Summary, "cannot be read") || strings.Contains(writeReport(report), "SECRET") {
		t.Errorf("check = %+v, want a note that does not repeat the file", check)
	}
}

func TestDoctorNeverShowsOtherCopilotServersOrTheirTokens(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")
	f.copilotConfig(f.copilotOwnEntry(f.env.Executable, "mcp", "--shared"))

	output := writeReport(Run(context.Background(), f.env))

	for _, secret := range []string{"SECRET", "example.test", "server.js", "API_TOKEN", "\"remote\"", "node"} {
		if strings.Contains(output, secret) {
			t.Errorf("doctor output shows %q:\n%s", secret, output)
		}
	}
}

func TestReconnectFooterNamesEveryRegisteredHarness(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")
	f.copilotConfig(f.copilotOwnEntry(f.env.Executable, "mcp", "--shared"))

	var out strings.Builder
	Run(context.Background(), f.env).Write(&out)

	want := "In Claude Code, reconnect this session (/mcp → Reconnect). In Copilot CLI, restart the session. In any other client, restart the session."
	if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "In Codex") {
		t.Errorf("footer lacks %q:\n%s", want, out.String())
	}
}
