package core

import (
	"errors"
	"fmt"
)

// adoptOwnerLocked returns the owner a worker takes when the conversation
// owner calls. A conversation label chosen explicitly (label, or an earlier
// call) is the label of all the conversation's workers, old and new; a
// caller that sends only its directory name never replaces it, so an older
// CLI keeps the label. A caller without a conversation identity has no
// conversation to label and its label is ignored.
func (s *Service) adoptOwnerLocked(owner WorkerOwner, label string) (WorkerOwner, error) {
	if owner.OwnerID == "" {
		return WorkerOwner{}, nil
	}

	owner.OwnerLabelSet = false
	if label = ownerLabel(label); label != "" {
		owner.OwnerLabel, owner.OwnerLabelSet = label, true
	}

	owner = owner.normalized()
	if owner.OwnerLabelSet {
		return owner, s.relabelConversationLocked(owner)
	}

	for _, run := range s.workers {
		if run.worker.OwnerID == owner.OwnerID && run.worker.OwnerLabelSet {
			return run.worker.WorkerOwner, nil
		}
	}

	return owner, nil
}

// relabelConversationLocked gives every worker of the conversation the label
// and records it.
func (s *Service) relabelConversationLocked(owner WorkerOwner) error {
	for _, run := range s.workers {
		if run.worker.OwnerID != owner.OwnerID || run.worker.WorkerOwner == owner {
			continue
		}

		worker := run.worker
		worker.WorkerOwner = owner
		if latest := s.requests[worker.LatestRequestID]; latest != nil {
			if err := s.persist(worker, latest.request); err != nil {
				return fmt.Errorf("record conversation label: %w", err)
			}
		}

		run.worker = worker
	}

	return nil
}

// RenameConversation sets the label of the conversation ownerID for all its
// workers. Only the TUI reaches it: a coordinating agent labels its own
// conversation through the conversation label of start and submit.
func (s *Service) RenameConversation(ownerID, label string) (string, error) {
	label = ownerLabel(label)
	if ownerID == "" || label == "" {
		return "", errors.New("a conversation and a non-empty label are required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.context.Err(); err != nil {
		return "", err
	}

	found := false
	for _, run := range s.workers {
		found = found || run.worker.OwnerID == ownerID
	}
	if !found {
		return "", errors.New("conversation not found")
	}

	owner := WorkerOwner{OwnerID: ownerID, OwnerLabel: label, OwnerLabelSet: true}
	return label, s.relabelConversationLocked(owner)
}
