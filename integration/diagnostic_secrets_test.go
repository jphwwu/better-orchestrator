//go:build darwin

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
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
	h := newSessionFixture(t)
	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Fixture")
	id := receipt.RequestID
	wait := cliJSON[json.RawMessage](h, "wait", id)
	mcp := connectMCP(h)
	for surface, body := range map[string]json.RawMessage{
		"CLI wait": wait, "CLI status": cliJSON[json.RawMessage](h, "status", id),
		"MCP status":    mcpJSON[json.RawMessage](h, mcp, "request_status", map[string]any{"request_id": id}),
		"CLI diagnosis": cliJSON[json.RawMessage](h, "diagnose", id),
		"MCP diagnosis": mcpJSON[json.RawMessage](h, mcp, "diagnose_request", map[string]any{"request_id": id}),
	} {
		control := "fixture-control"
		if surface == "CLI diagnosis" || surface == "MCP diagnosis" {
			control = "finished completed"
		}
		redacttest.Check(t, surface, string(body), control, "p4Z", "headerFixture", "proxyFixture", "z8W")
	}
}
