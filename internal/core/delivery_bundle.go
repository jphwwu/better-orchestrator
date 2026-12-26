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

// ErrProgressCheckClient leaves a bundle pending when the caller cannot
// display all of its entries.
var ErrProgressCheckClient = errors.New("this client cannot display a pending progress check; load the current build to receive the bundle")

// confirmedAckRetention is how long a confirmed ID is remembered, so that
// passing it again is a no-op and not a refusal.
const confirmedAckRetention = 7 * 24 * time.Hour

// DeliveryBundle is what a wait for any reply returns to a client that
// confirms (glossary: Delivery bundle): the finished requests, questions and
// stalls and progress checks not yet confirmed, under one ID. Repeat marks
// a bundle that was sent before. It omits events confirmed by a targeted wait.
type DeliveryBundle struct {
	ID       string
	Repeat   bool
	Statuses []RequestStatus
}

// ackEntries are what one ack confirms: finished requests (delivered on
// ack), questions, stalls and progress checks (not returned again to the owner).
type ackEntries struct {
	Results        []string        `json:"results,omitempty"`
	Questions      []string        `json:"questions,omitempty"`
	Stalls         []stallEntry    `json:"stalls,omitempty"`
	ProgressChecks []progressEntry `json:"progress_checks,omitempty"`
}

type stallEntry struct {
	RequestID string `json:"request_id"`
	Episode   int    `json:"episode"`
}

type progressEntry struct {
	RequestID string `json:"request_id"`
	Episode   int    `json:"episode"`
}

func (e ackEntries) empty() bool {
	return len(e.Results) == 0 && len(e.Questions) == 0 && len(e.Stalls) == 0 && len(e.ProgressChecks) == 0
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
	// A targeted wait's ack never reserves entries for bundle replay.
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
	return s.WaitAnyBundleForClient(ctx, owner, ack, debounce, true)
}

// WaitAnyBundleForClient leaves progress checks pending for clients that
// cannot display them.
func (s *Service) WaitAnyBundleForClient(ctx context.Context, owner, ack string, debounce time.Duration, progressChecks bool) (DeliveryBundle, error) {
	if owner == "" {
		return DeliveryBundle{}, ErrNoConversation
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	returned, err := s.waitDeliveryLocked(ctx, deliveryWait{scope: runScope{owner: owner}, debounce: debounce, ack: ack, progressChecks: progressChecks})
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

// issueAckLocked reuses a targeted wait's ID for the same events.
func (s *Service) issueAckLocked(owner string, entries ackEntries) (*deliveryBundle, error) {
	s.pruneSingleAcksLocked()
	for _, bundle := range s.bundles {
		if bundle.Single && bundle.Owner == owner && sameEntries(bundle.ackEntries, entries) {
			return bundle, nil
		}
	}
	return s.recordAckLocked(&deliveryBundle{Owner: owner, Single: true, ackEntries: entries})
}

// Only question and stall IDs expire without confirmation. A targeted
// result remains confirmable even when another ack delivered it first.
func (s *Service) pruneSingleAcksLocked() {
	cutoff := s.currentTime().Add(-confirmedAckRetention)
	for id, bundle := range s.bundles {
		if !bundle.Single || len(bundle.Results) != 0 || !bundle.CreatedAt.Before(cutoff) {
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
	if !slices.Equal(a.Results, b.Results) || !slices.Equal(a.Questions, b.Questions) ||
		!slices.Equal(a.ProgressChecks, b.ProgressChecks) || len(a.Stalls) != len(b.Stalls) {
		return false
	}
	// Older records keep stalls in the order of the request IDs. Match
	// episodes independently of that order, taking each one only once.
	if slices.Equal(a.Stalls, b.Stalls) {
		return true
	}
	remaining := make(map[stallEntry]int, len(a.Stalls))
	for _, stall := range a.Stalls {
		remaining[stall]++
	}
	for _, stall := range b.Stalls {
		if remaining[stall] == 0 {
			return false
		}
		remaining[stall]--
	}
	return true
}

// DeliveryAck identifies the targeted wait or bundle the caller received.
type DeliveryAck struct {
	AckID string `json:"ack_id" jsonschema:"The ack_id or bundle_id returned by a wait"`
}

// AckDelivery confirms an earlier response without starting another wait.
func (s *Service) AckDelivery(owner string, private bool, id string) error {
	if id == "" {
		return ErrUnknownAck
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.confirmAckLocked(runScope{owner: owner, private: private}, id)
}

// confirmAckLocked confirms the bundle or single wait the owner was given
// under id. An ID the owner confirmed before is a no-op; one never issued to
// the owner is refused and confirms nothing.
func (s *Service) confirmAckLocked(scope runScope, id string) error {
	if id == "" {
		return nil
	}
	s.pruneSingleAcksLocked()
	s.pruneConfirmedAcksLocked()
	if bundle, found := s.bundles[id]; found && bundle.Owner == scope.owner {
		return s.confirmBundleLocked(scope, bundle)
	}
	if confirmed, found := s.confirmedAcks[id]; found && confirmed.Owner == scope.owner {
		return nil
	}

	return fmt.Errorf("%w: ack %s", ErrUnknownAck, id)
}

// confirmBundleLocked marks the bundle's finished requests delivered, its
// questions and stall episodes confirmed for its owner, remembers its ID as
// confirmed and only then removes the bundle's file.
func (s *Service) confirmBundleLocked(scope runScope, bundle *deliveryBundle) error {
	if bundle.Single && (len(bundle.Questions) > 0 || len(bundle.Stalls) > 0 || len(bundle.ProgressChecks) > 0) {
		if err := s.trimReplayLocked(scope, bundle); err != nil {
			return err
		}
	}
	for _, id := range bundle.Results {
		run, exists := s.requests[id]
		if !exists {
			continue
		}
		requestWorker := s.requestWorkerLocked(run.request)
		if !scope.owns(requestWorker) {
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
	for _, entry := range bundle.ProgressChecks {
		if run := s.requests[entry.RequestID]; run != nil && scope.owns(s.requestWorkerLocked(run.request)) {
			run.toolProgress.confirm(bundle.Owner, entry.Episode)
		}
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
func (s *Service) trimReplayLocked(scope runScope, ack *deliveryBundle) error {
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
			if err := s.confirmBundleLocked(scope, &update); err != nil {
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
		} else if status.ProgressCheck != nil && slices.Contains(ack.ProgressChecks, progressEntry{status.RequestID, status.ProgressCheck.Episode}) {
			changed = true
			continue
		}
		content = append(content, status)
	}
	return content, changed
}

// singleAckLocked checks the result independently of also_stalled. Even a
// read of another owner's result can return stalls the caller can confirm.
func (s *Service) singleAckLocked(scope runScope, status *RequestStatus, main *requestRun, replyOnly bool) error {
	var entries ackEntries
	if !replyOnly && main.request.finished() && !main.request.delivered && scope.owns(s.requestWorkerLocked(main.request)) {
		entries.Results = []string{status.RequestID}
	}
	if status.AwaitingAnswer {
		entries.Questions = questionIDs(status.Questions)
	}
	if status.Stalled != nil && !status.finished() {
		entries.Stalls = append(entries.Stalls, stallEntry{status.RequestID, main.quietEpisode})
	}
	for _, stalled := range status.AlsoStalled {
		if run, exists := s.requests[stalled.RequestID]; exists {
			entries.Stalls = append(entries.Stalls, stallEntry{stalled.RequestID, run.quietEpisode})
		}
	}
	if status.ProgressCheck != nil && !status.finished() && scope.owns(s.requestWorkerLocked(main.request)) {
		entries.ProgressChecks = append(entries.ProgressChecks, progressEntry{status.RequestID, status.ProgressCheck.Episode})
	}
	for _, check := range status.AlsoProgressChecks {
		entries.ProgressChecks = append(entries.ProgressChecks, progressEntry{check.RequestID, check.Episode})
	}
	slices.SortFunc(entries.ProgressChecks, func(a, b progressEntry) int { return cmp.Compare(a.RequestID, b.RequestID) })
	if entries.empty() {
		return nil
	}

	ack, err := s.issueAckLocked(scope.owner, entries)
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
