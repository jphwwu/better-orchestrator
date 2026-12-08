package opencode

import (
	"context"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// deleteOwnSession deletes the stored session this process created when the
// open fails after its creation. A removed session is no longer owned. A
// session this process only resumed was not created by it and keeps the
// context its worker built up, so it stays.
func (s *Session) deleteOwnSession(record func(string) error) {
	if s.sessionID == "" || s.private || s.resumed {
		return
	}

	ctx, cancel := context.WithTimeout(s.context, sessionDeleteCallTimeout)
	defer cancel()

	if len(s.deleteSessions(ctx, []string{s.sessionID})) == 0 && record != nil {
		_ = record("")
	}
}

// DeleteStoredSessions deletes owned sessions from OpenCode's storage over
// this session's connection.
func (s *Session) DeleteStoredSessions(ctx context.Context, ids []string) []string {
	if s.private {
		return nil
	}

	return s.deleteSessions(ctx, ids)
}

// deleteSessions removes stored sessions, retrying each once, and returns
// the IDs that remain.
func (s *Session) deleteSessions(ctx context.Context, ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		err := s.DeleteSession(ctx, id)
		if err != nil {
			err = s.DeleteSession(ctx, id)
		}
		return err == nil
	})
}

// DeleteStoredSessions deletes owned sessions of a worker without a live
// session. It starts OpenCode in the read-only worker sandbox only to reach
// the shared storage, without creating a session.
func (b Backend) DeleteStoredSessions(ctx context.Context, d worker.Descriptor, checkout string, ids []string) []string {
	if d.Role == worker.Writing || len(ids) == 0 {
		return nil
	}

	startup, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()

	session, _, err := launchSandboxed(ctx, startup, WorkerPolicy{Checkout: checkout, StateDirectories: d.StateDirectories}, "", "")
	if err != nil {
		return ids
	}
	defer session.Close()

	if err := session.handshake(startup); err != nil {
		return ids
	}

	removal, cancelRemoval := context.WithTimeout(ctx, sessionDeleteCallTimeout)
	defer cancelRemoval()

	return session.deleteSessions(removal, ids)
}
