package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCodexProjectAccessInWorkerDetails(t *testing.T) {
	m := headerTestModel(t, 120)
	w := &m.data.Workers[0]
	w.Role = "read-only"
	w.Runtime = core.RuntimeCodex
	w.MCPServers = []string{}
	w.ReadPaths = []string{"/extra"}
	if lines := strings.Join(m.workerDetailLines(120), " "); !strings.Contains(lines, "outside the project") || !strings.Contains(lines, "separate account") {
		t.Fatal(lines)
	}
	w.Runtime = core.RuntimeCopilot
	if lines := strings.Join(m.workerDetailLines(120), " "); strings.Contains(lines, "Codex") {
		t.Fatal(lines)
	}
}
