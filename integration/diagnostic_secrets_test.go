//go:build darwin

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The scripted CLI echoes only fixture values, with no provider or login.
func TestDiagnosticSecretsCLIAndMCP(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	script := `#!/bin/sh
case "$1" in
--version) printf '%s\n' '2.1.339 (Claude Code)'; exit ;;
esac
if [ "$3" = auth ]; then
    printf '%s\n' '{"loggedIn":true,"apiProvider":"firstParty"}'
    exit
fi
for session do :; done
[ "$ANTHROPIC_API_KEY" = p4Z ] && [ "${ANTHROPIC_CUSTOM_HEADERS##* }" = headerFixture ] && [ "${HTTPS_PROXY%%@*}" = https://proxyFixture:z8W ] || exit 3
printf '{"session_id":"%s","type":"system","subtype":"init","permissionMode":"plan","tools":["Glob","Grep","Read"],"mcp_servers":[]}\n' "$session"
printf '{"session_id":"%s","type":"result","subtype":"success","result":"fixture-control %s %s %s"}\n' "$session" "$ANTHROPIC_API_KEY" "${ANTHROPIC_CUSTOM_HEADERS##* }" "${HTTPS_PROXY%%@*}"
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	settings := `{"env":{"ANTHROPIC_API_KEY":"p4Z","ANTHROPIC_CUSTOM_HEADERS":"Authorization: Basic headerFixture","HTTPS_PROXY":"https://proxyFixture:z8W@example.invalid"}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", path)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	h := diagnosticHarness(t)
	matrix := diagnosticMatrix{h, []string{"p4Z", "headerFixture", "proxyFixture", "z8W"}}
	receipt := matrix.receipt("start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Fixture")
	matrix.request(receipt, "fixture-control", "finished completed")
	matrix.archive(receipt, "fixture-control")
}

// Only the fake sees the imported configuration. Its reply splits a token
// between ACP chunks, then the provider error echoes the credentials again.
func TestDiagnosticSecretsImportedMCP(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copilottest.Install(t, executable)
	h := diagnosticHarness(t)
	source := filepath.Join(h.home(), ".copilot")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "mcp-config.json"), `{"mcpServers":{
		"local":{"command":"/bin/echo","args":["--token=argumentFixture"],"env":{"DB_PASSWORD":"v8K","API_TOKEN":"fragNorthfragSouth"}},
		"remote":{"type":"http","url":"https://example.invalid","headers":{"Authorization":"Bearer mcpHeaderFixture"}}}}`)
	matrix := diagnosticMatrix{h, []string{
		"fragNorth", "fragSouth", "v8K", "argumentFixture", "mcpHeaderFixture",
		"fixture999999999", "fake-token-never-copied",
	}}
	receipt := matrix.receipt("start", "--runtime", "copilot", "--repo", h.repo, "--model", "auto",
		"--mcp-server", "local", "--mcp-server", "remote", "--task", copilottest.DiagnosticErrorTask)
	matrix.request(receipt, "reply-control", "provider-control")
	matrix.file("service log", "service.log", receipt.RequestID)
	matrix.file("Copilot export", filepath.Join("runtime-records", receipt.RequestID+".json"), "provider-control")
	matrix.archive(receipt, "provider-control", "reply-control")
}

// This read-only startup sees only inline provider settings. No native
// login database or legacy profile supplies this key.
func TestDiagnosticSecretsReadOnlyOpenCodeStartup(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", executable)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("OPENCODE_DB", ":memory:")
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"providers":{"openai":{"options":{"apiKey":"startupFixture"}}}}`)
	h := diagnosticHarness(t)
	matrix := diagnosticMatrix{h, []string{"startupFixture", "startupKey123456"}}
	receipt := matrix.receipt("start", "--runtime", "opencode", "--repo", h.repo, "--task", "Fixture")
	// A failed start has no worker row in the TUI or archive.
	matrix.coordinator(receipt.RequestID, "startup-control", "startup-control")
	matrix.recover(receipt.RequestID, "startup-control")
}

// The check prints synthetic env-file values. A later provider failure triggers
// session export. Its fake stderr replays those same synthetic values, as
// an export can, without giving the worker access to the env file.
func TestDiagnosticSecretsEnvFileAndExportFailure(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	envFile := filepath.Join(dir, "db.env")
	writeTestFile(t, envFile, "DB_PASSWORD=q7J4x\nDB_TOKEN=envNorthenvSouth\n")
	script := `#!/bin/sh
if [ "$1 $2 $3" = "--standalone session export" ]; then
    [ "$HTTPS_PROXY" = "https://proxyFixture:z8W@example.invalid" ] || exit 3
    printf 'export-control q7J4x envNorthenvSouth %s rejected sk-exportKey123456 Authorization: Bearer b8L\n' "${HTTPS_PROXY%%@*}" >&2
    exit 1
fi
exec ` + shellPath(executable) + ` "$@"
`
	path := filepath.Join(dir, "opencode")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", path)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("OPENCODE_DB", ":memory:")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
	t.Setenv("HTTPS_PROXY", "https://proxyFixture:z8W@example.invalid")
	h := diagnosticHarness(t)
	commitInitialFile(h)
	matrix := diagnosticMatrix{h, []string{
		"q7J4x", "envNorth", "envSouth", "proxyFixture", "z8W", "exportKey123456", "b8L",
		"fixture-bearer-secret", "fixtureAPIkey1234567890",
	}}
	first := matrix.receipt("start", "--runtime", "opencode", "--role", "writing", "--repo", h.repo,
		"--model", followUpModel, "--task", "Run a check.", "--env-file", envFile,
		"--check", `printf 'env-control %s %s\n' "$DB_PASSWORD" "$DB_TOKEN"; exit 1`)
	const check = "env-control [masked] [masked]"
	matrix.request(first, check, "finished completed")

	failed := matrix.receipt("submit", "--worker", first.WorkerID, "--task", "Provider balance failure.")
	matrix.request(failed, "Insufficient balance", "export-control")
	matrix.file("service log", "service.log", "export-control")
	matrix.archive(failed, "Insufficient balance", check, "export-control")
}

// A missing control must fail even when an output deliberately omits
// details. Diagnosis omits replies and check output, but includes errors.
type diagnosticMatrix struct {
	h       *harness
	markers []string
}

func diagnosticHarness(t *testing.T) *harness {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	h := newSessionFixture(t)
	h.suppressServiceLog = true
	// Only the owning conversation can archive a worker through the CLI.
	return inClaudeConversation(h, deliveryOwnerSession)
}

func (m diagnosticMatrix) file(surface, name, control string) {
	m.h.t.Helper()
	body := readFile(m.h.t, filepath.Join(m.h.stateDir, name))
	redacttest.Check(m.h.t, surface, body, control, m.markers...)
}

func (m diagnosticMatrix) check(surface string, view any, controls ...string) {
	m.h.t.Helper()
	body, err := json.Marshal(view)
	if err != nil {
		m.h.t.Fatalf("could not encode %s", surface)
	}
	for _, control := range controls {
		redacttest.Check(m.h.t, surface, string(body), control, m.markers...)
	}
}

func (m diagnosticMatrix) receipt(args ...string) testReceipt {
	m.h.t.Helper()
	body, err := m.h.command(args...).CombinedOutput()
	var receipt testReceipt
	if err != nil || json.Unmarshal(body, &receipt) != nil || receipt.RequestID == "" || receipt.WorkerID == "" {
		m.h.t.Fatalf("CLI %s returned no valid receipt", args[0])
	}
	redacttest.Check(m.h.t, "CLI "+args[0], string(body), receipt.RequestID, m.markers...)
	return receipt
}

func (m diagnosticMatrix) cli(command, id, control string) {
	m.h.t.Helper()
	body, err := m.h.command(command, id).CombinedOutput()
	if err != nil || !json.Valid(body) {
		m.h.t.Fatalf("CLI %s returned no valid result", command)
	}
	redacttest.Check(m.h.t, "CLI "+command, string(body), control, m.markers...)
}

func (m diagnosticMatrix) coordinator(id, control, diagnosis string) {
	h := m.h
	h.t.Helper()
	m.cli("wait", id, control)
	m.cli("status", id, control)
	m.cli("diagnose", id, diagnosis)
	m.file("checkpoint", id+".json", control)
	client := connectMCP(h)
	for tool, want := range map[string]string{"request_status": control, "diagnose_request": diagnosis} {
		result, err := client.CallTool(h.context, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"request_id": id}})
		if err != nil || result.IsError {
			h.t.Fatalf("MCP %s failed", tool)
		}
		m.check("MCP "+tool, result.StructuredContent, want)
		redacttest.Check(h.t, "MCP text "+tool, mcpText(result), want, m.markers...)
	}
}

func (m diagnosticMatrix) request(receipt testReceipt, control, diagnosis string) {
	h := m.h
	h.t.Helper()
	m.coordinator(receipt.RequestID, control, diagnosis)
	user := local.UserClientFor(local.SessionInfo{StateDir: h.stateDir})
	view, _, err := user.RefreshSnapshot(h.context, local.SnapshotView{}, receipt.WorkerID, nil)
	if err != nil {
		h.t.Fatal("could not read TUI snapshot")
	}
	m.check("TUI snapshot", view.Data, control)
	terminal := openTerminalAt(h, 60, 180)
	pollUntil(h.t, func() bool { return strings.Contains(terminal.contents(), control) })
	terminal.detach(h.context, h.t)
	redacttest.Check(h.t, "TUI", terminal.contents(), control, m.markers...)
}

func (m diagnosticMatrix) archive(receipt testReceipt, control string, additional ...string) {
	h := m.h
	h.t.Helper()
	m.cli("close", receipt.WorkerID, receipt.WorkerID)
	archive, err := core.ReadArchive(h.stateDir)
	if err != nil {
		h.t.Fatal("could not read archive")
	}
	m.check("archive", archive, append(additional, control)...)
	m.recover(receipt.RequestID, control)
}

func (m diagnosticMatrix) recover(id, control string) {
	m.h.t.Helper()
	m.h.crash()
	m.h.startService()
	m.cli("status", id, control)
}
