package core

import (
	"errors"
	"fmt"
	"strings"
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

// ReadClosedWorkers reads the workers of the archive without their
// conversations. Those are only in the request files, which can hold hundreds
// of megabytes. A history that still has combined records of an older build
// has no separate file for every worker and is read as a whole.
func ReadClosedWorkers(stateDir string) ([]Worker, error) {
	files, err := historyFiles(stateDir)
	if err != nil {
		return nil, err
	}
	workers, byRequest, _ := readWorkerFiles(files)
	for _, file := range files {
		if isRequestFile(file.name) && byRequest[strings.TrimSuffix(file.name, ".json")] == "" {
			conversations, err := ReadArchive(stateDir)
			closed := make([]Worker, 0, len(conversations))
			for _, conversation := range conversations {
				closed = append(closed, conversation.Worker)
			}
			return closed, err
		}
	}

	var closed []Worker
	for _, worker := range workers {
		if worker.Closed && !worker.StartupFailed {
			closed = append(closed, worker)
		}
	}
	return closed, nil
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
