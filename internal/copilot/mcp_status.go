package copilot

import (
	"slices"
	"strings"
	"sync"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Events can precede the answer naming a session. Store them by the ID
// Copilot reported and read only the entries that match the adopted session.
type mcpStatuses struct {
	mu        sync.Mutex
	bySession map[string]map[string]string
}

func (s *Session) captureMCPStatus(event message) {
	if event.Method != sessionEventMethod {
		return
	}
	var status struct {
		SessionID string `json:"sessionId"`
		Type      string `json:"type"`
		Data      struct {
			Server string `json:"serverName"`
			Status string `json:"status"`
			Error  string `json:"error"`
		} `json:"data"`
	}
	if !decode(event.Params, &status) || status.Type != mcpStatusEvent || status.SessionID == "" || status.Data.Server == "" {
		return
	}
	name, state := status.Data.Server, status.Data.Status
	if name == gitToolServer {
		if s.gitToolStatus == nil {
			s.gitToolStatus = map[string]gitToolStatus{}
		}
		s.gitToolStatus[status.SessionID] = gitToolStatus{state, s.imported.redact(status.Data.Error)}
	}
	switch state {
	case "connected", "needs-auth", "failed", "pending":
	default:
		return
	}
	s.mcpStatus.mu.Lock()
	defer s.mcpStatus.mu.Unlock()
	if s.mcpStatus.bySession == nil {
		s.mcpStatus.bySession = map[string]map[string]string{}
	}
	if s.mcpStatus.bySession[status.SessionID] == nil {
		s.mcpStatus.bySession[status.SessionID] = map[string]string{}
	}
	s.mcpStatus.bySession[status.SessionID][s.imported.redact(name)] = state
}

func (s *Session) MCPServerStatuses() []worker.MCPServerStatus {
	s.mcpStatus.mu.Lock()
	defer s.mcpStatus.mu.Unlock()
	reported := s.mcpStatus.bySession[s.sessionID]
	var statuses []worker.MCPServerStatus
	for name, state := range reported {
		statuses = append(statuses, worker.MCPServerStatus{Name: name, State: state})
	}
	for _, name := range s.imported.skipped {
		statuses = append(statuses, worker.MCPServerStatus{
			Name: name, State: "needs-auth", Detail: "Skipped before launch because the configuration has no stored credentials",
		})
	}
	slices.SortFunc(statuses, func(a, b worker.MCPServerStatus) int { return strings.Compare(a.Name, b.Name) })
	return statuses
}
