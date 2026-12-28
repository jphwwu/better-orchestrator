package core

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

type Approval struct {
	runtime.Operation
	ID          string    `json:"id"`
	Sequence    uint64    `json:"sequence"`
	RequestedAt time.Time `json:"requested_at,omitzero"`
	State       string    `json:"state"`
	Result      string    `json:"result,omitempty"`
	ExitCode    *int      `json:"exit_code,omitempty"`
	// Reason says why the service denied the operation without asking, or
	// which grant allowed it without asking.
	Reason string `json:"reason,omitempty"`
	// TrustedCommands is the repository's unconfirmed list of trusted
	// commands, shown when it covers this command.
	TrustedCommands *TrustedCommandsOffer `json:"trusted_commands,omitempty"`
}

// The decisions the TUI can send for a pending approval.
const (
	DecisionAllow           = "allow"
	DecisionDeny            = "deny"
	DecisionAllowForWorker  = "allow-worker"
	DecisionTrustRepository = "trust-repository"
)

type pendingApproval struct {
	original runtime.Operation
	worker   *workerRun
	request  *requestRun
	index    int
	respond  func(runtime.Decision) error
}

func (s *Service) approvalObserver(worker *workerRun, request *requestRun) *runtime.ApprovalObserver {
	// Server IDs are scoped to this App Server connection. Public IDs remain
	// unique even across workers, repeated callbacks, and later turns.
	ids := make(map[string]string)
	return &runtime.ApprovalObserver{
		Pending: func(serverID string, operation runtime.Operation, respond func(runtime.Decision) error) {
			s.mu.Lock()
			defer s.mu.Unlock()

			_, alreadyPending := s.pendingApprovals[ids[serverID]]
			if request.isCanceled() || alreadyPending {
				return
			}
			respond = s.allowAfterHeavySlot(worker, request, operation, respond)

			// Only a command the backend parsed can be covered or granted.
			if operation.Invocation == nil {
				operation.Grant, operation.GrantRights = "", ""
			}
			s.approvalSequence++
			approval := Approval{Operation: request.output.recordedOperation(operation), ID: "approval_" + rand.Text(), Sequence: s.approvalSequence, RequestedAt: time.Now(), State: "pending"}
			if operation.Invocation != nil {
				if reason := s.coveringGrant(worker, request, *operation.Invocation); reason != "" {
					s.allowGranted(request, approval, reason, respond)
					return
				}
				approval.TrustedCommands = s.trustedCommandsOffer(worker, request, *operation.Invocation)
			}
			ids[serverID] = approval.ID

			index := len(request.request.Approvals)
			request.request.Approvals = append(slices.Clone(request.request.Approvals), approval)
			s.pendingApprovals[approval.ID] = pendingApproval{original: operation, worker: worker, request: request, index: index, respond: respond}
			s.updateBlockingStatus(worker)
			if err := s.checkpoint(&request.request); err != nil {
				log.Printf("record pending approval %s: %v", approval.ID, err)
				_ = respond(runtime.Deny)
				s.finishApproval(approval.ID, s.pendingApprovals[approval.ID], "expired")
				return
			}

			s.announceAttentionLocked(worker.worker, AttentionApproval, func() bool {
				_, pending := s.pendingApprovals[approval.ID]
				return pending
			})
		},
		Denied: func(serverID string, operation runtime.Operation, reason string) {
			s.mu.Lock()
			defer s.mu.Unlock()

			if request.isCanceled() {
				return
			}

			s.recordDenialLocked(request, operation, reason)
		},
		Resolved: func(serverID string) {
			s.mu.Lock()
			defer s.mu.Unlock()

			id := ids[serverID]
			if p, ok := s.pendingApprovals[id]; ok {
				s.finishApproval(id, p, "expired")
			}
			delete(ids, serverID)
		},
		Changed: func(itemID string) {
			s.mu.Lock()
			defer s.mu.Unlock()

			for id, p := range s.pendingApprovals {
				if p.request == request && request.request.Approvals[p.index].ItemID == itemID {
					_ = p.respond(runtime.Deny)
					s.finishApproval(id, p, "expired")
				}
			}
		},
		Completed: func(itemID, status string, exitCode *int) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.releaseRequestHoldLocked(request, approvalHoldKey(itemID))
			match := -1
			for i, entry := range request.request.Approvals {
				if entry.ItemID != itemID {
					continue
				}
				if match != -1 {
					return
				}
				match = i
			}

			if match != -1 {
				request.request.Approvals = slices.Clone(request.request.Approvals)
				request.request.Approvals[match].Result = status
				request.request.Approvals[match].ExitCode = exitCode
			}
		},
	}
}

func (s *Service) recordDenialLocked(request *requestRun, operation runtime.Operation, reason string) {
	s.approvalSequence++
	approval := Approval{Operation: request.output.recordedOperation(operation), ID: "approval_" + rand.Text(), Sequence: s.approvalSequence, RequestedAt: time.Now(), State: "denied", Reason: request.output.Text(reason)}
	request.request.Approvals = append(slices.Clone(request.request.Approvals), approval)
	if err := s.checkpoint(&request.request); err != nil {
		log.Printf("record automatic denial %s: %v", approval.ID, err)
	}
}

// allowGranted records a command a grant covers as allowed without asking,
// before the worker runs it, and answers the backend.
func (s *Service) allowGranted(request *requestRun, approval Approval, reason string, respond func(runtime.Decision) error) {
	approval.State, approval.Reason = "allowed", request.output.Text(reason)
	request.request.Approvals = append(slices.Clone(request.request.Approvals), approval)
	if err := s.checkpoint(&request.request); err != nil {
		log.Printf("record granted approval %s: %v", approval.ID, err)
		request.request.Approvals[len(request.request.Approvals)-1].State = "expired"
		_ = respond(runtime.Deny)
		return
	}
	if err := respond(runtime.AllowGranted); err != nil {
		log.Printf("answer granted approval %s: %v", approval.ID, request.output.Error(err))
	}
}

func (s *Service) DecideApproval(id, decision string) error {
	return s.decideApproval(id, decision, "", "")
}

func (s *Service) DecideApprovalForRequest(workerID, requestID, id, decision string) error {
	return s.decideApproval(id, decision, workerID, requestID)
}

func (s *Service) decideApproval(id, decision, workerID, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, ok := s.pendingApprovals[id]
	if !ok {
		return errors.New("approval is no longer pending")
	}
	if requestID != "" && (p.request.request.RequestID != requestID || p.request.request.WorkerID != workerID || p.worker.worker.Closed ||
		p.request.isCanceled() || RequestFinished(p.request.request.Status)) {
		return errors.New("approval is no longer pending for this worker and request")
	}
	approval := p.request.request.Approvals[p.index]

	state, answer, reason := "denied", runtime.Deny, ""
	switch decision {
	case DecisionDeny:
	case DecisionAllow:
		state, answer = "allowed", runtime.AllowOnce
	case DecisionAllowForWorker:
		if approval.Invocation == nil || approval.Grant == "" {
			return errors.New("this operation can only be allowed once")
		}
		state, answer = "allowed", runtime.AllowGranted
		reason = fmt.Sprintf("Allowed for this worker until its request ends: `%s`", approval.Invocation.Pattern())
	case DecisionTrustRepository:
		if approval.Invocation == nil || approval.TrustedCommands == nil {
			return errors.New("no repository list of trusted commands covers this operation")
		}
		state, answer = "allowed", runtime.AllowGranted
		reason = fmt.Sprintf("Allowed by the repository's trusted commands (%s)", approval.TrustedCommands.Path)
	default:
		return errors.New("choose allow once, allow for this worker, trust the repository's commands or deny")
	}

	// A confirmation that cannot be recorded allows nothing.
	if decision == DecisionTrustRepository {
		offer := approval.TrustedCommands
		if err := s.confirmTrustedCommands(offer.Repository, offer.Runtime, offer.Digest); err != nil {
			return fmt.Errorf("record the confirmed trusted commands: %w", err)
		}
	}
	// Record the user's decision before releasing an operation with side effects.
	record := p.request.request
	record.Approvals = slices.Clone(record.Approvals)
	record.Approvals[p.index].State = state
	record.Approvals[p.index].Reason = p.request.output.Text(reason)
	if err := s.saveRequest(&p.request.request, record); err != nil {
		return fmt.Errorf("record approval decision: %w", err)
	}

	if err := p.respond(answer); err != nil {
		s.finishApproval(id, p, "expired")
		return p.request.output.Error(err)
	}
	if decision == DecisionAllowForWorker {
		p.request.grants = append(p.request.grants, approval.Invocation.Pattern())
	}
	s.finishApproval(id, p, state)
	if answer == runtime.AllowGranted {
		s.allowCoveredPending()
	}
	return nil
}

// allowCoveredPending answers every waiting command that a grant or a
// confirmed list now covers.
func (s *Service) allowCoveredPending() {
	for id, p := range s.pendingApprovals {
		approval := p.request.request.Approvals[p.index]
		if approval.Invocation == nil || p.request.isCanceled() {
			continue
		}
		reason := s.coveringGrant(p.worker, p.request, *approval.Invocation)
		if reason == "" {
			continue
		}
		// Record the allow before the worker runs the command; an
		// unrecorded one keeps waiting for the user.
		record := p.request.request
		record.Approvals = slices.Clone(record.Approvals)
		record.Approvals[p.index].State, record.Approvals[p.index].Reason = "allowed", p.request.output.Text(reason)
		if err := s.saveRequest(&p.request.request, record); err != nil {
			log.Printf("record granted approval %s: %v", id, err)
			continue
		}
		if err := p.respond(runtime.AllowGranted); err != nil {
			s.finishApproval(id, p, "expired")
			continue
		}
		s.finishApproval(id, p, "allowed")
	}
}

func (s *Service) expireApprovals(request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.pendingApprovals {
		if p.request == request {
			s.finishApproval(id, p, "expired")
		}
	}
}

func (s *Service) finishApproval(id string, p pendingApproval, state string) {
	delete(s.pendingApprovals, id)
	p.request.request.Approvals = slices.Clone(p.request.request.Approvals)
	p.request.request.Approvals[p.index].State = state
	defer s.persistProgress(p.request)

	s.updateBlockingStatus(p.worker)
}
