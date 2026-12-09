package integration

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

func TestDoctorReportsRunningSharedAndPrivateMCPBuilds(t *testing.T) {
	h := newSessionFixture(t)
	shared := connectMCP(h)
	private := connectSession(h, "private")
	build := cliJSON[buildinfo.Build](h, "version", "--json")
	for _, session := range []struct {
		name string
		info mcpBuildResult
	}{
		{"shared", mcpJSON[mcpBuildResult](h, shared, "session_info", struct{}{})},
		{"private", mcpJSON[mcpBuildResult](h, private, "session_info", struct{}{})},
	} {
		if session.info.PID == 0 || session.info.MCPBuild != build || session.info.ServiceBuild == nil || *session.info.ServiceBuild != build {
			t.Fatalf("%s session_info: %+v, want a pid and the same build for MCP and service (%s)", session.name, session.info, build)
		}
		report, _ := h.command("doctor", "--offline").CombinedOutput()
		if want := fmt.Sprintf("MCP process: pid %d (%s)", session.info.PID, build); !strings.Contains(string(report), want) {
			t.Errorf("doctor did not report %q:\n%s", want, report)
		}
	}
}

type mcpBuildResult struct {
	ReconnectHint string           `json:"reconnect_hint"`
	PID           int              `json:"pid"`
	MCPBuild      buildinfo.Build  `json:"mcp_build"`
	ServiceBuild  *buildinfo.Build `json:"service_build"`
}
