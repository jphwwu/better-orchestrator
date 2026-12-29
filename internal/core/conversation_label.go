package core

import (
	"errors"
	"fmt"
	"time"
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

	newest, found := s.explicitOwnerLocked(owner.OwnerID)
	// Renames and older callers may supply no source. Keep the known
	// source independently of the conversation's editable display label.
	if owner.OwnerSource == "" {
		for _, run := range s.workers {
			if run.worker.OwnerID == owner.OwnerID && run.worker.OwnerSource != "" {
				owner.OwnerSource = run.worker.OwnerSource
				break
			}
		}
	}
	newest.OwnerSource = owner.OwnerSource
	owner.OwnerLabelSet, owner.OwnerLabelRev = false, 0
	if label != "" {
		cleaned := ownerLabel(label)
		if cleaned == "" {
			return WorkerOwner{}, errors.New("conversation label is empty after cleaning")
		}
		if found && newest.OwnerLabel == cleaned {
			return newest, s.relabelConversationLocked(newest)
		}

		owner.OwnerLabel, owner.OwnerLabelSet = cleaned, true
		owner.OwnerLabelRev = max(time.Now().UnixNano(), newest.OwnerLabelRev+1)
		owner = owner.normalized()
		return owner, s.relabelConversationLocked(owner)
	}
	if found {
		return newest, nil
	}

	return owner.normalized(), nil
}

// explicitOwnerLocked finds the newest explicitly chosen label of a conversation.
func (s *Service) explicitOwnerLocked(ownerID string) (WorkerOwner, bool) {
	var newest WorkerOwner
	found := false
	for _, run := range s.workers {
		owner := run.worker.WorkerOwner
		if owner.OwnerID == ownerID && owner.OwnerLabelSet && (!found || owner.OwnerLabelRev > newest.OwnerLabelRev) {
			newest, found = owner, true
		}
	}

	return newest, found
}

// reconcileConversationLabelsLocked makes the workers of every conversation
// agree on its newest explicit label, as a crash halfway through a relabel
// leaves them disagreeing.
func (s *Service) reconcileConversationLabelsLocked() error {
	var errs []error
	seen := map[string]bool{}
	for _, run := range s.workers {
		id := run.worker.OwnerID
		if id == "" || seen[id] {
			continue
		}

		seen[id] = true
		if newest, found := s.explicitOwnerLocked(id); found {
			errs = append(errs, s.relabelConversationLocked(newest))
		}
	}

	return errors.Join(errs...)
}

// relabelConversationLocked gives every worker of the conversation the label
// and records it.
func (s *Service) relabelConversationLocked(owner WorkerOwner) error {
	for _, run := range s.workers {
		if run.worker.OwnerID != owner.OwnerID || run.worker.WorkerOwner == owner || s.setAside[run.worker.ID] {
			continue
		}

		worker := run.worker
		worker.WorkerOwner = owner
		if err := s.saveWorker(run, worker); err != nil {
			return fmt.Errorf("record conversation label: %w", err)
		}
	}

	return nil
}

// RenameConversation sets the label of the conversation ownerID for all its
// workers. Only the TUI reaches it: a coordinating agent labels its own
// conversation through the conversation label of start and submit.
func (s *Service) RenameConversation(ownerID, label string) (string, error) {
	if ownerID == "" || ownerLabel(label) == "" {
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

	owner, err := s.adoptOwnerLocked(WorkerOwner{OwnerID: ownerID}, label)
	return owner.OwnerLabel, err
}
