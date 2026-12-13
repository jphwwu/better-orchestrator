package worker

import "context"

// SpentSessionRetainer is a session whose backend needs its handle to replace
// a session that expired between requests. Run accepts this handle after its
// process ended, closes it itself and reports the replacement. Close is safe
// to repeat, and Reusable stays callable after Close. The answer is stable for
// the lifetime of the handle.
type SpentSessionRetainer interface {
	RetainSpentSession() bool
}

func retainsSpentSession(current Session) bool {
	retainer, ok := current.(SpentSessionRetainer)
	return ok && retainer.RetainSpentSession()
}

// WaitForSessionWork lets an open session handle idle traffic until work
// arrives. If that wait ends the session, close it and carry only an opted-in
// handle forward. With no idle traffic to handle, wait for work or shutdown.
func WaitForSessionWork(ctx context.Context, current Session, wake <-chan struct{}) Session {
	retain := retainsSpentSession(current)
	if current != nil && (!retain || current.Reusable()) {
		if !current.WaitForWork(wake) {
			current.Close()
			if !retain {
				return nil
			}
		}
		return current
	}

	select {
	case <-wake:
	case <-ctx.Done():
	}
	return current
}

// PrepareSessionForRequest returns the handle to pass to Backend.Run. An
// explicit reopen discards any handle. Otherwise a spent session is kept only
// if its backend needs the handle to replace it.
func PrepareSessionForRequest(current Session, forceReopen bool) Session {
	if current != nil && (forceReopen || (!retainsSpentSession(current) && !current.Reusable())) {
		current.Close()
		return nil
	}
	return current
}
