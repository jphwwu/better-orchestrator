package core

import (
	"fmt"
	"log"
)

// finishRequestLocked releases waiters only after related review and
// correction records have been updated. Once a runtime has stopped or a
// queued request was canceled, a write failure cannot put it back to work.
func (s *Service) finishRequestLocked(run *workerRun, request *requestRun, end requestEnd, followUp func()) error {
	err := s.endRequest(run, request, end)
	if err != nil {
		request.unrecordedEnd = true
		log.Printf("record request %s: %v", end.request.RequestID, err)
		// The failed save published nothing. Report the failure explicitly
		// in memory so callers can still wait for the outcome. Recovery sees
		// the last successful save if no later checkpoint succeeds.
		s.reportUnrecordedEnd(&end, err)
		s.publishEnd(run, request, end)
	}
	if followUp != nil {
		followUp()
	}
	close(request.done)
	s.notifyDeliveryLocked()
	return err
}

func (s *Service) reportUnrecordedEnd(end *requestEnd, err error) {
	r := &end.request
	appendRequestError(r, fmt.Errorf("record result: %w", err))
	if end.worker.StartupFailed || r.Status == canceled {
		return
	}
	end.worker.LatestActivity = "Could not record result"
	r.Status = failed
	if review := r.Review; review != nil {
		if review.verifies(r.RequestID) {
			review = s.reviewPanelLocked(*r).snapshot()
			review.verificationIncomplete(r.Error)
			r.Review = review
		} else {
			review.fail(r.Error)
		}
		if end.worker.ReviewOf != "" {
			r.Reply = review.Report()
		}
	}
}

func appendRequestError(request *Request, err error) {
	if request.Error == "" {
		request.Error = err.Error()
		return
	}

	request.Error += "\n" + err.Error()
}
