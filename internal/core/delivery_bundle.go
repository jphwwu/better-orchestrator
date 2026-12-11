package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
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

// bundleDirectory holds the unconfirmed delivery bundles and the confirmed
// IDs, inside the service's state directory. A private service's state
// directory is its session's, so its bundles stay with its session ID.
const bundleDirectory = "delivery-bundles"

const confirmedAcksFile = "confirmed.json"

// DeliveryBundle is what a wait for any reply returns to a client that
// confirms (glossary: Delivery bundle): the finished requests, questions and
// stalls not yet confirmed, under one ID. Repeat marks a bundle that was sent
// before; its content is that of the first send.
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
// owner and scope are fixed when it is made, and so is its content.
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

// WaitAnyBundle waits like WaitAnyEvents for a client that confirms what it
// received: it applies ack, returns the oldest unconfirmed bundle of the
// owner again, or else waits for new finished requests, questions and
// stalls and returns them as a new bundle. Nothing in a bundle counts as
// delivered until its ID comes back as an ack.
func (s *Service) WaitAnyBundle(ctx context.Context, owner, ack string) (DeliveryBundle, error) {
	return s.waitBundle(ctx, owner, "", ack)
}

func (s *Service) waitBundle(ctx context.Context, owner, scope, ack string) (DeliveryBundle, error) {
	if owner == "" {
		return DeliveryBundle{}, ErrNoConversation
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// The ack comes first, so a final ack is applied even when the wait is
	// then refused because the conversation owns no workers any more.
	if err := s.confirmAckLocked(owner, ack); err != nil {
		return DeliveryBundle{}, err
	}
	for {
		if err := s.waitContextError(ctx); err != nil {
			return DeliveryBundle{}, err
		}
		if bundle := s.unconfirmedBundleLocked(owner, scope); bundle != nil {
			return DeliveryBundle{ID: bundle.ID, Repeat: true, Statuses: slices.Clone(bundle.Content)}, nil
		}

		statuses, entries, wake, ownsWorker := s.collectBundleLocked(owner)
		if !entries.empty() {
			bundle, err := s.issueAckLocked(owner, scope, false, entries, statuses)
			if err != nil {
				return DeliveryBundle{}, err
			}
			return DeliveryBundle{ID: bundle.ID, Statuses: statuses}, nil
		}
		if !ownsWorker {
			return DeliveryBundle{}, ErrNoOwnedWorkers
		}

		s.waitForDeliveryChangeOrLocked(ctx, wake)
	}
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

// collectBundleLocked gathers what a new bundle of the owner holds: its
// finished, undelivered requests, its pending questions and its stalls that
// the owner has not confirmed and no unconfirmed bundle of the owner holds.
func (s *Service) collectBundleLocked(owner string) ([]RequestStatus, ackEntries, time.Duration, bool) {
	var statuses []RequestStatus
	var entries ackEntries
	pending, ownsWorker := s.pendingDeliveriesLocked(owner)
	pending = slices.DeleteFunc(pending, func(delivery pendingDelivery) bool {
		return s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return e.hasResult(delivery.request.RequestID) })
	})
	sortDeliveries(pending)
	for _, delivery := range pending {
		statuses = append(statuses, s.deliveryStatusLocked(delivery))
		entries.Results = append(entries.Results, delivery.request.RequestID)
	}

	for _, run := range s.workers {
		if run.worker.OwnerID != owner || run.active == nil {
			continue
		}
		status, found := s.questionStatusLocked(run, run.active, func(id string, pending pendingQuestion) bool {
			return !pending.confirmedBy[owner] && !s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return e.hasQuestion(id) })
		})
		if found {
			statuses = append(statuses, status)
			for _, question := range status.Questions {
				entries.Questions = append(entries.Questions, question.ID)
			}
		}
	}

	var wake time.Duration
	for _, run := range s.workers {
		request := run.active
		if run.worker.OwnerID != owner || request == nil {
			continue
		}
		stall, due := s.waitStallLocked(run, request, request.stallConfirmed[owner], WaitOptions{Stalls: true})
		episode := request.quietEpisode
		switch {
		case stall != nil && !s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return e.hasStall(request.request.RequestID, episode) }):
			status := RequestStatus{Request: s.resultLocked(request.request), RequestWorkerStatus: s.requestWorkerStatusLocked(run, request)}
			status.Stalled = stall
			statuses = append(statuses, status)
			entries.Stalls = append(entries.Stalls, stallEntry{request.request.RequestID, episode})
		case stall == nil && due > 0 && (wake == 0 || due < wake):
			wake = due
		}
	}

	return statuses, entries, wake, ownsWorker
}

// issueAckLocked records a new ack ID for the owner before anything is
// returned under it. A single wait that returns the same questions and
// stalls again gets the ID it got before.
func (s *Service) issueAckLocked(owner, scope string, single bool, entries ackEntries, content []RequestStatus) (*deliveryBundle, error) {
	if single {
		for _, bundle := range s.bundles {
			if bundle.Single && bundle.Owner == owner && sameEntries(bundle.ackEntries, entries) {
				return bundle, nil
			}
		}
	}

	s.bundleSequence++
	bundle := &deliveryBundle{
		ID: newAckID(single), Owner: owner, Scope: scope, Single: single, Sequence: s.bundleSequence,
		CreatedAt: s.now().UTC(), ackEntries: entries, Content: content,
	}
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
	for _, id := range bundle.Results {
		run, exists := s.requests[id]
		if !exists {
			continue
		}
		if err := s.recordDeliveryLocked(s.requestWorkerLocked(run.request), &run.request); err != nil {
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
	s.confirmedAcks[bundle.ID] = confirmedAck{Owner: bundle.Owner, At: s.now().UTC()}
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

// requestWorkerLocked returns the worker of a request, also of a failed
// start.
func (s *Service) requestWorkerLocked(request Request) Worker {
	if run, err := s.workerLocked(request.WorkerID); err == nil {
		return run.worker
	}
	return s.failedStarts[request.WorkerID]
}

// singleAckLocked issues the ack ID of a single wait's return: it covers the
// questions, the stall and the also_stalled entries it carried. A return
// that carried none of them needs no ack.
func (s *Service) singleAckLocked(owner string, status *RequestStatus, mainEpisode int) error {
	var entries ackEntries
	if status.AwaitingAnswer {
		for _, question := range status.Questions {
			entries.Questions = append(entries.Questions, question.ID)
		}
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

func (s *Service) bundleDirectoryPath() string {
	return filepath.Join(s.stateDir, bundleDirectory)
}

func (s *Service) writeBundleFile(name string, value any) error {
	if s.historyCheck {
		return nil
	}
	directory := s.bundleDirectoryPath()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".bundle-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := json.NewEncoder(file).Encode(value); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(directory, name))
}

func (s *Service) removeBundleFile(id string) error {
	if s.historyCheck {
		return nil
	}
	err := os.Remove(filepath.Join(s.bundleDirectoryPath(), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// writeConfirmedAcksLocked records the confirmed IDs younger than the
// retention.
func (s *Service) writeConfirmedAcksLocked() error {
	s.pruneConfirmedAcksLocked()
	return s.writeBundleFile(confirmedAcksFile, s.confirmedAcks)
}

func (s *Service) pruneConfirmedAcksLocked() {
	cutoff := s.now().Add(-confirmedAckRetention)
	for id, confirmed := range s.confirmedAcks {
		if confirmed.At.Before(cutoff) {
			delete(s.confirmedAcks, id)
		}
	}
}

// restoreBundles loads the bundles a previous run of the service issued and
// nobody confirmed. Their requests stay out of new bundles of their owners
// until the ack. The ack ID of a single wait is confirmed now: the questions
// and stalls it covered ended with the previous run, so passing it later is
// a no-op.
func (s *Service) restoreBundles() error {
	directory := s.bundleDirectoryPath()
	s.confirmedAcks = make(map[string]confirmedAck)
	s.bundles = make(map[string]*deliveryBundle)
	data, err := os.ReadFile(filepath.Join(directory, confirmedAcksFile))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(data, &s.confirmedAcks); err != nil {
			return fmt.Errorf("read %s: %w", confirmedAcksFile, err)
		}
	}

	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	changed := false
	for _, entry := range entries {
		name := entry.Name()
		if name == confirmedAcksFile || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			return err
		}
		var bundle deliveryBundle
		if err := json.Unmarshal(data, &bundle); err != nil || bundle.ID+".json" != name {
			log.Printf("skip unreadable delivery bundle %s: %v", name, err)
			continue
		}
		s.bundleSequence = max(s.bundleSequence, bundle.Sequence)
		if _, confirmed := s.confirmedAcks[bundle.ID]; confirmed || bundle.Single {
			if !confirmed {
				s.confirmedAcks[bundle.ID] = confirmedAck{Owner: bundle.Owner, At: s.now().UTC()}
				changed = true
			}
			if err := s.removeBundleFile(bundle.ID); err != nil {
				log.Printf("remove confirmed delivery bundle %s: %v", bundle.ID, err)
			}
			continue
		}
		s.bundles[bundle.ID] = &bundle
	}

	before := len(s.confirmedAcks)
	s.pruneConfirmedAcksLocked()
	if changed || before != len(s.confirmedAcks) {
		return s.writeConfirmedAcksLocked()
	}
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
