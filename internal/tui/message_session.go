package tui

// Worker IDs belong to one service. Keep the related in-flight operations
// with its drafts so late results cannot change another tab's input.
type messageSession struct {
	service        serviceIdentity
	drafts         map[string]draft
	cancellations  map[string]cancellation
	closingWorkers map[string]bool
}

func newMessageSession() messageSession {
	return messageSession{drafts: make(map[string]draft), cancellations: make(map[string]cancellation), closingWorkers: make(map[string]bool)}
}

func (m model) messagesFor(id string) messageSession {
	if id == m.current {
		return m.messageSession
	}
	return m.otherMessages[id]
}

func (m *model) switchMessages(id string) {
	if m.otherMessages == nil {
		m.otherMessages = make(map[string]messageSession)
	}
	if m.current != "" {
		m.otherMessages[m.current] = m.messageSession
	}
	m.messageSession = m.otherMessages[id]
	delete(m.otherMessages, id)
	var service serviceIdentity
	for _, tab := range m.sessions {
		if tab.info.ID == id {
			service = tab.identity()
			break
		}
	}
	// A temporary disconnect can hide a tab without replacing its listener.
	// Restore its drafts only when the same service returns.
	if m.drafts == nil || m.service != (serviceIdentity{}) && m.service != service {
		m.messageSession = newMessageSession()
	}
	m.service = service
}
