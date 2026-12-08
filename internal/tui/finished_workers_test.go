package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestF9SetsTheFinishedWorkerDelay(t *testing.T) {
	writeSettingsFixture(t, "{}", 0600)
	m := applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	for _, label := range []string{"24 hours", "7 days", "Off", "1 hour"} {
		find(t, m, "Close finished workers: "+label)
		if label != "1 hour" {
			m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyTab})
		}
	}
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	x, y := find(t, m, "Close finished workers: 1 hour")
	m = click(m, x, y)
	find(t, m, "Close finished workers: 24 hours")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEsc})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "Close finished workers: 1 hour")
}

func TestRemovedWorktreeLosesItsBranchRow(t *testing.T) {
	m := testModel(90, 30)
	w := core.Worker{Role: writingRole, Worktree: &core.Worktree{Branch: "worker-branch"}}
	if branch := m.cardInfo(w).branch; branch != w.Worktree.Branch {
		t.Fatalf("branch before removal = %q", branch)
	}
	w.WorktreeRemoved = true
	if branch := m.cardInfo(w).branch; branch != "" {
		t.Fatalf("branch after removal = %q", branch)
	}
}

func TestAutomaticCloseShowsTheWorkerNameOnceAndTheReasonInTheArchive(t *testing.T) {
	m := testModel(90, 30)
	now := time.Now()
	m.clock = func() time.Time { return now }
	w := m.data.Workers[0]
	w.Name = "Night review"
	m.data.Workers[0] = w
	m.current = "session"
	second := w
	second.ID, second.Name = "second", "Security review"
	m.data.Workers = append(m.data.Workers, second)
	snapshot := snapshotMessage{sessionID: m.current, client: m.client, data: core.Snapshot{AutoClosed: []string{w.ID, second.ID}}}
	first, _ := m.Update(snapshot)
	m = first.(model)
	if m.attentionNotice != "Closed automatically: Night review" {
		t.Fatalf("closure notice = %q", m.attentionNotice)
	}
	now = now.Add(3 * time.Second)
	secondUpdate, _ := m.Update(snapshot)
	m = secondUpdate.(model)
	if m.attentionNotice != "Closed automatically: Security review" {
		t.Fatalf("second closure notice = %q", m.attentionNotice)
	}
	m.attentionNotice = ""
	m.noticeClosedWorkers([]core.Worker{w, second}, snapshot.data)
	now = now.Add(3 * time.Second)
	m.showNextClosureNotice()
	if m.attentionNotice != "" {
		t.Fatalf("closure notice repeated: %q", m.attentionNotice)
	}

	w.Closed, w.ClosedBy, w.CloseReason = true, core.ServiceActor, "Closed automatically: reply delivered or read, idle for 24 hours"
	m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{{ArchivedConversation: core.ArchivedConversation{Worker: w}}}}
	body := strings.Join(m.archiveBody(), "\n")
	if !strings.Contains(body, "Closed by the service") || !strings.Contains(body, w.CloseReason) {
		t.Fatalf("archive omits the service or reason: %s", body)
	}
}

func TestReferenceAndGlossaryDescribeFinishedWorkers(t *testing.T) {
	for _, path := range []string{"../../docs/reference.md", "../../GLOSSARY.md"} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, term := range []string{"finished worker", "24 hours", "squash", "uncommitted", "delivered", "failed", "worktree"} {
			if !strings.Contains(strings.ToLower(string(body)), term) {
				t.Errorf("%s omits %q", path, term)
			}
		}
	}
}
