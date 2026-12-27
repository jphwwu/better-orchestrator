package copilot

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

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
	decoded := decode(event.Params, &status)
	if status.Type != mcpStatusEvent {
		return
	}
	name, state := status.Data.Server, status.Data.Status
	identified := decoded && status.SessionID != "" && name != ""
	foreignSession := s.sessionID != "" && status.SessionID != s.sessionID
	if s.projectOnly && (!identified || s.gitTool == nil || name != gitToolServer || foreignSession) {
		// Imported servers run outside the command sandbox. Abort even when
		// the notification precedes session/new or arrives after the probe.
		s.unlistedServer = true
		s.conn.endProcessGroup()
		return
	}
	if !identified {
		return
	}
	if name == gitToolServer {
		if s.gitToolStatus == nil {
			s.gitToolStatus = map[string]gitToolStatus{}
		}
		s.gitToolStatus[status.SessionID] = gitToolStatus{state, s.imported.diagnostic(status.Data.Error)}
		return
	}
	if !slices.Contains(s.imported.names, name) {
		return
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
	s.mcpStatus.bySession[status.SessionID][name] = state
}

// awaitImportedMCP gives optional servers time to report before the first
// prompt. Copilot 1.0.125 opens sessions before these servers finish starting
// and can work after a server fails. Keep half of a short remaining startup
// budget for the mandatory sandbox probe and settings.
func (s *Session) awaitImportedMCP(startup context.Context) {
	if s.importedMCPSettled() {
		return
	}
	wait := 10 * time.Second
	if deadline, ok := startup.Deadline(); ok {
		wait = min(wait, time.Until(deadline)/2)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for !s.importedMCPSettled() {
		select {
		case <-timer.C:
			return
		case <-startup.Done():
			return
		case event, ok := <-s.conn.messages:
			if !ok {
				return
			}
			s.opening(event)
		}
	}
}

func (s *Session) importedMCPSettled() bool {
	s.mcpStatus.mu.Lock()
	defer s.mcpStatus.mu.Unlock()
	reported := s.mcpStatus.bySession[s.sessionID]
	for _, name := range s.imported.names {
		if state := reported[name]; state == "" || state == "pending" {
			return false
		}
	}
	return true
}

func (s *Session) MCPServerStatuses() []worker.MCPServerStatus {
	s.mcpStatus.mu.Lock()
	defer s.mcpStatus.mu.Unlock()
	reported := s.mcpStatus.bySession[s.sessionID]
	var statuses []worker.MCPServerStatus
	for _, name := range s.imported.names {
		state := reported[name]
		if state == "" {
			state = "pending"
		}
		statuses = append(statuses, worker.MCPServerStatus{Name: s.imported.redact(name), State: state})
	}
	statuses = append(statuses, s.imported.skipped...)
	slices.SortFunc(statuses, func(a, b worker.MCPServerStatus) int { return strings.Compare(a.Name, b.Name) })
	return statuses
}
