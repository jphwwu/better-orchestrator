package worker

import "slices"

// RecordOpeningSession records a session created during a request before the
// open can fail. The session being resumed remains current until the adapter
// knows whether it can still be resumed.
func (r Request) RecordOpeningSession(id string) error {
	if r.RecordSession == nil {
		return nil
	}
	current, superseded, later := sessionOwnership(r.RetireSessions, id, r.Descriptor.ResumeSessionID)
	return r.RecordSession(current, append(superseded, later...))
}

// ReplaceStoredSession records a replacement and then retires superseded IDs.
// kept is the session a failed resume left available for a later attempt.
// Without remove, previous IDs need no individual deletion because the
// adapter removes their shared storage as a whole. rollback removes the
// replacement when its ownership could not be recorded.
func (r Request) ReplaceStoredSession(opened, kept string, remove func([]string) []string, rollback func()) error {
	if r.RecordSession == nil {
		return nil
	}

	var previous []string
	if remove != nil {
		previous = r.RetireSessions
	}
	current, superseded, later := sessionOwnership(previous, opened, kept)
	if err := r.RecordSession(current, append(slices.Clone(superseded), later...)); err != nil {
		if rollback != nil {
			rollback()
		}
		return err
	}
	if len(superseded) == 0 {
		return nil
	}
	return r.RecordSession(current, append(remove(superseded), later...))
}

func sessionOwnership(previous []string, opened, kept string) (current string, superseded, later []string) {
	current = opened
	if kept != "" && kept != opened {
		current = kept
		if opened != "" {
			later = []string{opened}
		}
	}
	superseded = slices.DeleteFunc(slices.Clone(previous), func(id string) bool {
		return id == current || id == opened
	})
	return current, superseded, later
}
