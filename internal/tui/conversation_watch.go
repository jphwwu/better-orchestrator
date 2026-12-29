package tui

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type conversationWatch struct {
	client   *local.Client
	workerID string
	cancel   context.CancelFunc
}

func (m *model) updateConversationWatch() tea.Cmd {
	if m.conversation == nil {
		return nil
	}

	workerID := m.visibleConversationWorker()
	if m.conversation.workerID == workerID && (workerID == "" || m.conversation.client == m.client) {
		return nil
	}

	if m.conversation.cancel != nil {
		m.conversation.cancel()
		m.conversation = &conversationWatch{}
	}

	if workerID == "" {
		return nil
	}

	ctx, cancel := context.WithCancel(m.ctx)
	m.conversation = &conversationWatch{client: m.client, workerID: workerID, cancel: cancel}

	return m.conversation.run(ctx)
}

func (m model) visibleConversationWorker() string {
	if m.blurred || m.client == nil || !m.hasSelectedWorker() || !m.discovered || m.compactShown() ||
		m.err != nil || m.discoverErr != nil ||
		m.help != nil || m.archive != nil || m.settingsDialog != nil || m.closeConfirmation != nil ||
		m.modelPicker != nil || m.rename != nil || m.restart != nil || m.dismiss != nil || m.cleanup != nil ||
		m.question != nil || m.review != nil || m.changes != nil || m.detailOpen() {
		return ""
	}

	return m.data.Workers[m.selected].ID
}

func (watch conversationWatch) run(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		for ctx.Err() == nil {
			_ = watch.client.WatchWorkerConversation(ctx, watch.workerID)
			timer := time.NewTimer(discoveryInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}

		return nil
	}
}
