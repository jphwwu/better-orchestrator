package tui

import "github.com/jphwwu/better-orchestrator/internal/local"

// Worker IDs belong to one service. Keep the related in-flight operations
// with its drafts so late results cannot change another tab's input.
type messageSession struct {
	service        serviceIdentity
	process        local.SocketProcess
	drafts         map[string]draft
	cancellations  map[string]cancellation
	closingWorkers map[string]bool
}

func newMessageSession() messageSession {
	return messageSession{drafts: make(map[string]draft), cancellations: make(map[string]cancellation), closingWorkers: make(map[string]bool)}
}

func (m model) messagesFor(id string) messageSession {
	parked := m.otherMessages[id]
	// Late replies can still belong to the parked listener while a hook-only
	// tab uses its session ID.
	if id == m.current && (m.client != nil || parked.drafts == nil) {
		return m.messageSession
	}
	return parked
}

func (m *model) switchMessages(id string) {
	if m.current != "" && len(m.drafts)+len(m.cancellations)+len(m.closingWorkers) > 0 {
		if m.otherMessages == nil {
			m.otherMessages = make(map[string]messageSession)
		}
		m.otherMessages[m.current] = m.messageSession
	}
	m.messageSession = newMessageSession()
	for _, tab := range m.sessions {
		if tab.info.ID != id {
			continue
		}
		service := tab.identity()
		// A hook-only tab can use the same ID while the listener is unreachable.
		// Leave the original state parked until that listener returns.
		if saved, ok := m.otherMessages[id]; ok &&
			(saved.service == service || saved.service == (serviceIdentity{}) && tab.socket == (local.SocketIdentity{})) {
			m.messageSession = saved
			delete(m.otherMessages, id)
		}
		m.observeMessageService(tab)
		break
	}
}

func (m *model) observeMessageService(tab sessionTab) {
	service := tab.identity()
	if service != m.service || tab.process != (local.SocketProcess{}) {
		m.process = tab.process
	}
	m.service = service
}

// endedMessageServices runs in discovery, where process inspection can do I/O.
func (m model) endedMessageServices(tabs []sessionTab) map[serviceIdentity]bool {
	live := make(map[serviceIdentity]bool, len(tabs))
	for _, tab := range tabs {
		live[tab.identity()] = true
	}
	ended := make(map[serviceIdentity]bool)
	check := func(saved messageSession) {
		if !live[saved.service] && saved.process.Ended() {
			ended[saved.service] = true
		}
	}
	check(m.messageSession)
	for _, saved := range m.otherMessages {
		check(saved)
	}
	return ended
}
