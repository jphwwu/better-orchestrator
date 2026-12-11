package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A Copilot CLI worker restarts on a bare model ID of its catalog; an ID
// with a provider prefix belongs to OpenCode and is refused in the dialog.
func TestF8OnAFailedCopilotWorkerTakesABareModelID(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeCopilot)
	m.data.Workers[0].ModelSettings = codex.ModelSettings{Model: "gpt-6.2-sol"}
	next, _ := m.trigger("model-picker")
	m = next.(model)
	if m.restart == nil {
		t.Fatal("no restart dialog")
	}
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "provider/model") || !strings.Contains(text, "gpt-6.2-sol") {
		t.Errorf("dialog asks for an OpenCode model:\n%s", text)
	}

	m.restart.text, m.restart.cursor = []rune("openai/gpt-6.2-sol"), len("openai/gpt-6.2-sol")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || next.(model).restart.err == nil {
		t.Fatalf("a provider/model for Copilot returned cmd %v, dialog %+v", cmd, next.(model).restart)
	}

	m.restart.err = nil
	m.restart.text, m.restart.cursor = []rune("claude-opus-5.5"), len("claude-opus-5.5")
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !next.(model).restart.pending {
		t.Fatalf("a bare model ID returned cmd %v, dialog %+v", cmd, next.(model).restart)
	}
}

// A working Copilot request restarts on a bare model ID too, and not on an
// OpenCode provider/model.
func TestRunningCopilotRestartRefusesAProviderPrefix(t *testing.T) {
	dialog := &restartDialog{workerID: "w9", running: "r9", runtime: core.RuntimeCopilot}
	m := testModel(120, 30)
	m.restart = dialog
	if _, cmd := m.restartRunning(dialog, "openai/gpt-6.2-sol"); cmd != nil || dialog.err == nil || dialog.confirm {
		t.Fatalf("a provider/model for Copilot = cmd %v, dialog %+v", cmd, dialog)
	}
	if _, _ = m.restartRunning(dialog, "claude-opus-5.5"); dialog.err != nil || !dialog.confirm {
		t.Fatalf("a bare model ID = %+v, want the confirmation", dialog)
	}
}
