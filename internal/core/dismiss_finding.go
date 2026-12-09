package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// correctionDismissed ends a loop whose remaining findings were all dismissed.
	correctionDismissed = "dismissed"

	findingDismissedByUser        = "user"
	findingDismissedByCoordinator = "coordinating agent"
)

var (
	ErrFindingNotFound       = errors.New("finding not found")
	ErrFindingDismissRefused = errors.New("finding dismissal refused")
	ErrInvalidDismissal      = errors.New("invalid finding dismissal")
)

type DismissFindingInput struct {
	RequestID string `json:"request_id" jsonschema:"ID of the writing request whose review reported the finding, or of its reviewer or verifier"`
	FindingID string `json:"finding_id" jsonschema:"ID of the finding to dismiss, as listed in the review's findings"`
	Reason    string `json:"reason" jsonschema:"Why the finding does not apply, for example a later instruction that changed the requirement"`
}

// FindingDismissal keeps a dismissed finding visible with its reason and
// source. The panel holds dismissals apart from the findings, so reviewer and
// verifier records, which carry their own copies of the findings, never drop one.
type FindingDismissal struct {
	FindingID         string    `json:"finding_id"`
	Reason            string    `json:"reason"`
	DismissedBy       string    `json:"dismissed_by"`
	ConversationLabel string    `json:"conversation_label,omitempty"`
	DismissedAt       time.Time `json:"dismissed_at"`
}

// Dismisser describes the recorded source without revealing a conversation ID.
func (d FindingDismissal) Dismisser() string {
	switch d.DismissedBy {
	case findingDismissedByUser:
		return "the user in the TUI"
	case findingDismissedByCoordinator:
		if d.ConversationLabel != "" {
			return "conversation " + d.ConversationLabel
		}
		return "the coordinating agent"
	default:
		return "an unknown source"
	}
}

func (r *Review) Dismissal(findingID string) (FindingDismissal, bool) {
	if r == nil {
		return FindingDismissal{}, false
	}
	index := slices.IndexFunc(r.Dismissals, func(d FindingDismissal) bool { return d.FindingID == findingID })
	if index < 0 {
		return FindingDismissal{}, false
	}
	return r.Dismissals[index], true
}

// correctableFindings are the findings a correction round sends: confirmed
// ones after a completed verification, otherwise all, and never dismissed ones.
func (r *Review) correctableFindings() []ReviewFinding {
	verified := r.Verification != nil && r.Verification.Status == completed
	return slices.DeleteFunc(slices.Clone(r.Findings), func(f ReviewFinding) bool {
		_, dismissed := r.Dismissal(f.ID)
		return dismissed || verified && f.Verification != "confirmed"
	})
}

// DismissFinding dismisses a finding for the user in the TUI, who may
// dismiss a finding on any worker's review.
func (s *Service) DismissFinding(input DismissFindingInput) (FindingDismissal, error) {
	return s.dismissFinding(input, FindingDismissal{DismissedBy: findingDismissedByUser}, nil)
}

// DismissOwnedFinding dismisses a finding for a coordinating agent of the
// shared service. Like cancel_worker it refuses a writer that another
// conversation owns, also to a caller without a conversation.
func (s *Service) DismissOwnedFinding(input DismissFindingInput, owner WorkerOwner) (FindingDismissal, error) {
	owner = owner.normalized()
	source := FindingDismissal{DismissedBy: findingDismissedByCoordinator, ConversationLabel: owner.OwnerLabel}
	return s.dismissFinding(input, source, func(writer Worker) string {
		switch {
		case writer.OwnerID == "" || writer.OwnerID == owner.OwnerID:
			return ""
		case owner.OwnerID == "":
			return "worker belongs to a conversation; dismiss the finding from that conversation or in the TUI"
		default:
			return "worker belongs to another conversation"
		}
	})
}

// DismissSessionFinding dismisses a finding for the coordinating agent of a
// private session, whose service holds only its own workers.
func (s *Service) DismissSessionFinding(input DismissFindingInput, label string) (FindingDismissal, error) {
	return s.dismissFinding(input, FindingDismissal{DismissedBy: findingDismissedByCoordinator, ConversationLabel: label}, nil)
}

func (s *Service) dismissFinding(input DismissFindingInput, source FindingDismissal, refusal func(Worker) string) (FindingDismissal, error) {
	source.FindingID, source.Reason = input.FindingID, strings.TrimSpace(input.Reason)
	if source.FindingID == "" {
		return FindingDismissal{}, fmt.Errorf("%w: a finding ID is required", ErrInvalidDismissal)
	}
	if source.Reason == "" {
		return FindingDismissal{}, fmt.Errorf("%w: a reason is required to dismiss a finding", ErrInvalidDismissal)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	request, exists := s.requests[input.RequestID]
	if !exists {
		return FindingDismissal{}, ErrRequestNotFound
	}
	review := request.request.Review
	if review == nil {
		return FindingDismissal{}, fmt.Errorf("%w: request %s has no independent review", ErrFindingNotFound, input.RequestID)
	}
	parent := s.requests[review.WriterRequestID]
	if parent == nil || parent.request.Review == nil {
		return FindingDismissal{}, errors.New("independent review has no matching writer request")
	}
	writer, err := s.workerLocked(parent.request.WorkerID)
	if err != nil {
		return FindingDismissal{}, err
	}
	if refusal != nil {
		if reason := refusal(writer.worker); reason != "" {
			return FindingDismissal{}, fmt.Errorf("%w: %s", ErrFindingDismissRefused, reason)
		}
	}
	// As with answers, an owned worker's own conversation label names the source.
	if source.DismissedBy == findingDismissedByCoordinator && writer.worker.OwnerID != "" {
		source.ConversationLabel = writer.worker.WorkerOwner.normalized().OwnerLabel
	}

	panel := parent.request.Review
	if id := input.RequestID; id != parent.request.RequestID && panel.index(id) < 0 && !panel.verifies(id) {
		return FindingDismissal{}, fmt.Errorf("%w: a newer review of %s replaced this one", ErrFindingDismissRefused, parent.request.RequestID)
	}
	if !slices.ContainsFunc(panel.Findings, func(f ReviewFinding) bool { return f.ID == source.FindingID }) {
		return FindingDismissal{}, fmt.Errorf("%w: %s is not a finding of the current review of %s", ErrFindingNotFound, source.FindingID, parent.request.RequestID)
	}
	if prior, dismissed := panel.Dismissal(source.FindingID); dismissed {
		return FindingDismissal{}, fmt.Errorf("%w: %s already dismissed the finding", ErrFindingDismissRefused, prior.Dismisser())
	}
	if s.correctionUsedReviewLocked(parent.request) {
		return FindingDismissal{}, fmt.Errorf("%w: the correction round for this review already started; cancel the writer to stop it", ErrFindingDismissRefused)
	}

	source.DismissedAt = time.Now()
	panel.Dismissals = append(panel.Dismissals, source)
	if err := s.persist(writer.worker, parent.request); err != nil {
		panel.Dismissals = panel.Dismissals[:len(panel.Dismissals)-1]
		return FindingDismissal{}, fmt.Errorf("record dismissal: %w", err)
	}
	return source, nil
}

// correctionUsedReviewLocked reports whether a correction round already
// received the findings of this writing request's review.
func (s *Service) correctionUsedReviewLocked(writer Request) bool {
	root := s.correctionRootLocked(writer)
	if root == nil || root.request.Correction == nil {
		return false
	}
	loop := root.request.Correction
	index := slices.IndexFunc(loop.Rounds, func(round CorrectionRound) bool { return round.WriterRequestID == writer.RequestID })
	return index >= 0 && index < loop.Round
}
