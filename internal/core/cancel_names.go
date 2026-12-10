package core

// The kinds of request a cancel names.
const (
	kindTask       = "task"
	kindFollowUp   = "follow_up"
	kindReview     = "review"
	kindVerifier   = "verifier"
	kindCorrection = "correction_round"
)

// CanceledRequest names a request a cancel stopped, active or queued.
type CanceledRequest struct {
	RequestID string `json:"request_id"`
	// Kind is task (the worker's first request), follow_up, review (a
	// reviewer's request), verifier (the finding verifier's request) or
	// correction_round (a request the service sent the writer to fix
	// review findings).
	Kind string `json:"kind"`
	// BelongsTo is the request a review, verifier or correction round
	// belongs to: the writer request that was reviewed, or the root of the
	// correction chain. It is empty for a task or follow-up.
	BelongsTo string `json:"belongs_to,omitempty"`
	// StartedBy is "coordinating agent" or "user" for a request someone
	// submitted, and "service" for one the service started on its own.
	StartedBy string `json:"started_by"`
}

// StoppedCorrection names the correction chain a cancel stopped. The root
// request keeps its own status: a completed task stays completed.
type StoppedCorrection struct {
	RootRequestID string `json:"root_request_id"`
	// Round is the correction round that was current when the chain stopped.
	Round      int    `json:"round"`
	RootStatus string `json:"root_status"`
}

// canceledRequestLocked describes a request a cancel stops.
func (s *Service) canceledRequestLocked(r Request) CanceledRequest {
	named := CanceledRequest{RequestID: r.RequestID, StartedBy: string(r.Sender)}
	switch {
	case r.Review != nil && r.Review.verifies(r.RequestID):
		named.Kind, named.BelongsTo, named.StartedBy = kindVerifier, r.Review.WriterRequestID, string(ServiceActor)
	case r.Review != nil && r.RequestID != r.Review.WriterRequestID:
		named.Kind, named.BelongsTo = kindReview, r.Review.WriterRequestID
		if writer := s.requests[r.Review.WriterRequestID]; writer != nil && writer.request.Reviewer.requested() {
			named.StartedBy = string(ServiceActor)
		}
	case r.CorrectionRootID != "":
		named.Kind, named.BelongsTo, named.StartedBy = kindCorrection, r.CorrectionRootID, string(ServiceActor)
	case r.Sequence > 1:
		named.Kind = kindFollowUp
	default:
		named.Kind = kindTask
	}
	return named
}
