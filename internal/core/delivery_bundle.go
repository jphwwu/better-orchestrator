package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// ErrUnknownAck refuses an ack ID that was never issued to the calling
// conversation. Nothing is confirmed then.
var ErrUnknownAck = errors.New("this conversation was never given that ack ID; nothing was confirmed")

// confirmedAckRetention is how long a confirmed ID is remembered, so that
// passing it again is a no-op and not a refusal.
const confirmedAckRetention = 7 * 24 * time.Hour

// DeliveryBundle is what a wait for any reply returns to a client that
// confirms (glossary: Delivery bundle): the finished requests, questions and
// stalls not yet confirmed, under one ID. Repeat marks a bundle that was sent
// before. Its content omits questions and stalls confirmed by a single wait.
type DeliveryBundle struct {
	ID       string
	Repeat   bool
	Statuses []RequestStatus
}

// ackEntries are what one ack confirms: finished requests (delivered on
// ack), questions and stall episodes (not returned again to the owner).
type ackEntries struct {
	Results   []string     `json:"results,omitempty"`
	Questions []string     `json:"questions,omitempty"`
	Stalls    []stallEntry `json:"stalls,omitempty"`
}

type stallEntry struct {
	RequestID string `json:"request_id"`
	Episode   int    `json:"episode"`
}

func (e ackEntries) empty() bool {
	return len(e.Results) == 0 && len(e.Questions) == 0 && len(e.Stalls) == 0
}

func (e ackEntries) hasResult(requestID string) bool {
	return slices.Contains(e.Results, requestID)
}

func (e ackEntries) hasQuestion(questionID string) bool {
	return slices.Contains(e.Questions, questionID)
}

func (e ackEntries) hasStall(requestID string, episode int) bool {
	return slices.Contains(e.Stalls, stallEntry{requestID, episode})
}

// deliveryBundle is an issued, unconfirmed ack ID with what it covers. Its
// owner, scope and ack entries are fixed when it is made.
type deliveryBundle struct {
	ID    string `json:"id"`
	Owner string `json:"owner"`
	// Scope is the run label the bundle was made for; empty for all of the
	// owner's workers.
	Scope string `json:"scope,omitempty"`
	// Single marks the ack ID of a single wait: it covers the questions and
	// stalls that wait returned and is never re-sent as a bundle.
	Single    bool      `json:"single,omitempty"`
	Sequence  int64     `json:"sequence"`
	CreatedAt time.Time `json:"created_at"`
	ackEntries
	Content []RequestStatus `json:"content,omitempty"`
	// More says the wait left out entries beyond the byte budget.
	More bool `json:"more,omitempty"`
	// Brief records which budget was used when the bundle was issued.
	Brief bool `json:"brief,omitempty"`
}

// covers reports whether a wait of scope may re-send the bundle: a wait over
// all of the owner's workers covers every bundle, a wait for one run label
// the bundles made for it.
func (b *deliveryBundle) covers(scope string) bool {
	return !b.Single && (scope == "" || b.Scope == scope)
}

type confirmedAck struct {
	Owner string    `json:"owner"`
	At    time.Time `json:"at"`
}

// WaitAnyBundle waits for any reply of the owner's workers: it applies ack,
// replays the oldest unconfirmed bundle, or returns new finished
// requests, questions and stalls in a bundle. Sending a bundle leaves its
// events unconfirmed. A positive debounce groups requests that finish close
// together within one window. A question, stall or failure returns at once.
func (s *Service) WaitAnyBundle(ctx context.Context, owner, ack string, debounce time.Duration) (DeliveryBundle, error) {
	if owner == "" {
		return DeliveryBundle{}, ErrNoConversation
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	returned, err := s.waitDeliveryLocked(ctx, deliveryWait{scope: runScope{owner: owner}, debounce: debounce, ack: ack})
	return DeliveryBundle{ID: returned.id, Repeat: returned.repeat, Statuses: returned.statuses}, err
}

// unconfirmedBundleLocked returns the oldest unconfirmed bundle of the owner
// that a wait of scope covers.
func (s *Service) unconfirmedBundleLocked(owner, scope string) *deliveryBundle {
	var oldest *deliveryBundle
	for _, bundle := range s.bundles {
		if bundle.Owner == owner && bundle.covers(scope) && (oldest == nil || bundle.Sequence < oldest.Sequence) {
			oldest = bundle
		}
	}
	return oldest
}

// inUnconfirmedBundleLocked reports whether any unconfirmed bundle of the
// owner holds what match looks for. Such an entry reaches the owner through
// that bundle, so no new bundle of the owner takes it.
func (s *Service) inUnconfirmedBundleLocked(owner string, match func(ackEntries) bool) bool {
	for _, bundle := range s.bundles {
		if bundle.Owner == owner && !bundle.Single && match(bundle.ackEntries) {
			return true
		}
	}
	return false
}

// issueBundleLocked records a new bundle of the owner before anything is
// returned under it, with the budget used and whether it left entries out.
func (s *Service) issueBundleLocked(wait deliveryWait, entries ackEntries, returned deliveryReturn) (*deliveryBundle, error) {
	return s.recordAckLocked(&deliveryBundle{Owner: wait.scope.owner, Scope: wait.scope.label, ackEntries: entries,
		Content: returned.statuses, More: returned.more, Brief: wait.brief})
}

// issueAckLocked records a new ack ID for the owner before anything is
// returned under it. A single wait that returns the same questions and
// stalls again gets the ID it got before.
func (s *Service) issueAckLocked(owner, scope string, single bool, entries ackEntries, content []RequestStatus) (*deliveryBundle, error) {
	if single {
		s.pruneSingleAcksLocked()
		for _, bundle := range s.bundles {
			if bundle.Single && bundle.Owner == owner && sameEntries(bundle.ackEntries, entries) {
				return bundle, nil
			}
		}
	}

	return s.recordAckLocked(&deliveryBundle{Owner: owner, Scope: scope, Single: single, ackEntries: entries, Content: content})
}

// pruneSingleAcksLocked drops the ack IDs of single waits that nobody
// passed back within the retention of confirmed IDs, so they do not pile up.
// A client that passes one later is refused, as for a confirmed ID that old.
func (s *Service) pruneSingleAcksLocked() {
	cutoff := s.currentTime().Add(-confirmedAckRetention)
	for id, bundle := range s.bundles {
		if !bundle.Single || !bundle.CreatedAt.Before(cutoff) {
			continue
		}
		delete(s.bundles, id)
		if err := s.removeBundleFile(id); err != nil {
			log.Printf("remove expired ack %s: %v", id, err)
		}
	}
}

// recordAckLocked gives the bundle its ID, sequence and time and writes its
// file before anything is returned under it.
func (s *Service) recordAckLocked(bundle *deliveryBundle) (*deliveryBundle, error) {
	s.bundleSequence++
	bundle.ID, bundle.Sequence, bundle.CreatedAt = newAckID(bundle.Single), s.bundleSequence, s.currentTime().UTC()
	// A single wait's ack can still confirm a replayed question or stall
	// after a restart.
	if err := s.writeBundleFile(bundle.ID+".json", bundle); err != nil {
		return nil, fmt.Errorf("record delivery bundle: %w", err)
	}
	if s.bundles == nil {
		s.bundles = make(map[string]*deliveryBundle)
	}
	s.bundles[bundle.ID] = bundle
	return bundle, nil
}

// newAckID returns an ID that is never reused, also not after a restart.
func newAckID(single bool) string {
	prefix := "bundle_"
	if single {
		prefix = "ack_"
	}
	return prefix + strings.ToLower(rand.Text()[:12])
}

func questionIDs(questions []Question) []string {
	var ids []string
	for _, question := range questions {
		ids = append(ids, question.ID)
	}
	return ids
}

func sameEntries(a, b ackEntries) bool {
	return slices.Equal(a.Results, b.Results) && slices.Equal(a.Questions, b.Questions) && slices.Equal(a.Stalls, b.Stalls)
}

// confirmAckLocked confirms the bundle or single wait the owner was given
// under id. An ID the owner confirmed before is a no-op; one never issued to
// the owner is refused and confirms nothing.
func (s *Service) confirmAckLocked(owner, id string) error {
	if id == "" {
		return nil
	}
	if bundle, found := s.bundles[id]; found && bundle.Owner == owner {
		return s.confirmBundleLocked(bundle)
	}
	if confirmed, found := s.confirmedAcks[id]; found && confirmed.Owner == owner {
		return nil
	}

	return fmt.Errorf("%w: ack %s", ErrUnknownAck, id)
}

// confirmBundleLocked marks the bundle's finished requests delivered, its
// questions and stall episodes confirmed for its owner, remembers its ID as
// confirmed and only then removes the bundle's file.
func (s *Service) confirmBundleLocked(bundle *deliveryBundle) error {
	if bundle.Single {
		if err := s.trimReplayLocked(bundle); err != nil {
			return err
		}
	}
	for _, id := range bundle.Results {
		run, exists := s.requests[id]
		if !exists {
			continue
		}
		requestWorker := s.requestWorkerLocked(run.request)
		if requestWorker.OwnerID != "" && requestWorker.OwnerID != bundle.Owner {
			// The worker was taken over after the bundle was made: the
			// result also goes to the new owner's next bundle, so the
			// previous owner's ack leaves it undelivered.
			continue
		}
		if err := s.recordDeliveryLocked(&run.request); err != nil {
			return err
		}
	}
	for _, id := range bundle.Questions {
		if pending, exists := s.pendingQuestions[id]; exists {
			pending.confirmedBy[bundle.Owner] = true
		}
	}
	for _, stall := range bundle.Stalls {
		if run, exists := s.requests[stall.RequestID]; exists {
			run.confirmStallLocked(bundle.Owner, stall.Episode)
		}
	}

	if s.confirmedAcks == nil {
		s.confirmedAcks = make(map[string]confirmedAck)
	}
	s.confirmedAcks[bundle.ID] = confirmedAck{Owner: bundle.Owner, At: s.currentTime().UTC()}
	if err := s.writeConfirmedAcksLocked(); err != nil {
		delete(s.confirmedAcks, bundle.ID)
		return fmt.Errorf("record confirmation of %s: %w", bundle.ID, err)
	}
	delete(s.bundles, bundle.ID)
	if err := s.removeBundleFile(bundle.ID); err != nil {
		// The ID is recorded as confirmed: a restart drops the file.
		log.Printf("remove confirmed delivery bundle %s: %v", bundle.ID, err)
	}
	// A delivered reply lets its finished read-only worker be archived.
	s.notifyDeliveryLocked()
	return nil
}

// trimReplayLocked saves the remaining replay content. Each bundle retains its
// ack entries so its own ID still confirms them if a later write fails.
func (s *Service) trimReplayLocked(ack *deliveryBundle) error {
	var updates []deliveryBundle
	for _, bundle := range s.bundles {
		if bundle.Single || bundle.Owner != ack.Owner {
			continue
		}
		if content, changed := bundle.withoutConfirmedEvents(ack.ackEntries); changed {
			update := *bundle
			update.Content = content
			updates = append(updates, update)
		}
	}
	slices.SortFunc(updates, func(a, b deliveryBundle) int { return cmp.Compare(a.Sequence, b.Sequence) })
	for _, update := range updates {
		if len(update.Content) == 0 {
			if err := s.confirmBundleLocked(&update); err != nil {
				return err
			}
			continue
		}
		if err := s.writeBundleFile(update.ID+".json", &update); err != nil {
			return fmt.Errorf("record remaining events of %s: %w", update.ID, err)
		}
		s.bundles[update.ID] = &update
	}
	return nil
}

// withoutConfirmedEvents matches a stall to its episode at issue time. The
// request may have since entered another episode or finished.
func (b *deliveryBundle) withoutConfirmedEvents(ack ackEntries) ([]RequestStatus, bool) {
	content := make([]RequestStatus, 0, len(b.Content))
	changed := false
	for _, status := range b.Content {
		if status.AwaitingAnswer {
			questions := slices.DeleteFunc(slices.Clone(status.Questions), func(question Question) bool {
				return ack.hasQuestion(question.ID)
			})
			if len(questions) != len(status.Questions) {
				changed = true
				if len(questions) == 0 {
					continue
				}
				status.Questions = questions
			}
		} else if status.Stalled != nil && !status.finished() && slices.ContainsFunc(ack.Stalls, func(stall stallEntry) bool {
			return stall.RequestID == status.RequestID && b.hasStall(stall.RequestID, stall.Episode)
		}) {
			changed = true
			continue
		}
		content = append(content, status)
	}
	return content, changed
}

// singleAckLocked issues the ack ID of a single wait's return: it covers the
// questions, the stall and the also_stalled entries it carried. A return
// that carried none of them needs no ack.
func (s *Service) singleAckLocked(owner string, status *RequestStatus, mainEpisode int) error {
	var entries ackEntries
	if status.AwaitingAnswer {
		entries.Questions = questionIDs(status.Questions)
	}
	if status.Stalled != nil && !status.finished() {
		entries.Stalls = append(entries.Stalls, stallEntry{status.RequestID, mainEpisode})
	}
	for _, stalled := range status.AlsoStalled {
		if run, exists := s.requests[stalled.RequestID]; exists {
			entries.Stalls = append(entries.Stalls, stallEntry{stalled.RequestID, run.quietEpisode})
		}
	}
	if entries.empty() {
		return nil
	}

	ack, err := s.issueAckLocked(owner, "", true, entries, nil)
	if err != nil {
		return err
	}
	status.AckID = ack.ID
	return nil
}

func sortDeliveries(pending []pendingDelivery) {
	slices.SortFunc(pending, func(a, b pendingDelivery) int {
		if workers := cmp.Compare(a.worker.ID, b.worker.ID); workers != 0 {
			return workers
		}
		return cmp.Compare(a.request.Sequence, b.request.Sequence)
	})
}
