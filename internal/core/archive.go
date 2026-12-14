package core

import (
	"errors"
	"fmt"
)

type ArchivedConversation struct {
	Worker   Worker
	Requests map[string]Request
	Thinking map[string][]ThinkingBlock
}

// ReadArchive reads closed conversations without starting a session or writing its history.
// Unreadable records are reported alongside the conversations that could be loaded.
func ReadArchive(stateDir string) ([]ArchivedConversation, error) {
	history := Service{requestState: newRequestState(stateDir)}
	history.failedStarts = nil
	historyErrors := []error{history.readHistory()}

	var conversations []ArchivedConversation
	for _, run := range history.workers {
		if !run.worker.Closed {
			continue
		}

		conversation, err := history.archiveConversation(run)
		if err != nil {
			historyErrors = append(historyErrors, fmt.Errorf("worker %s: %w", run.worker.ID, err))
		}
		if conversation.Worker.ID != "" {
			conversations = append(conversations, conversation)
		}
	}

	return conversations, errors.Join(historyErrors...)
}

func (s *Service) archiveConversation(run *workerRun) (ArchivedConversation, error) {
	worker := run.worker.snapshot()
	if err := s.validateWorkerHistory(&worker); err != nil {
		return ArchivedConversation{}, err
	}

	requests := make(map[string]Request, len(worker.RequestIDs))
	var thinking map[string][]ThinkingBlock
	for _, id := range worker.RequestIDs {
		request := &s.requests[id].request
		end, _, err := run.recoverOutcome(s.requests[id])
		if err != nil {
			return ArchivedConversation{}, err
		}
		*request = end.request
		requests[id] = s.resultLocked(*request)
		if len(request.thinking) != 0 {
			if thinking == nil {
				thinking = make(map[string][]ThinkingBlock)
			}
			thinking[id] = request.thinking
		}
	}

	removed, err := s.readWorktreeRemoval(worker)
	worker.WorktreeRemoved = worker.WorktreeRemoved || removed
	worker.Status, worker.LatestActivity = "closed", ""
	if worker.WorktreeRemoved {
		worker.LatestActivity = "Worktree removed"
	}

	return ArchivedConversation{Worker: worker, Requests: requests, Thinking: thinking}, err
}
