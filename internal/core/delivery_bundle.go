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

// bundleFileLimit bounds what a service start reads of one bundle file.
const bundleFileLimit = 64 << 20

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
	// More and Quiescent are what a wait for a run said with the bundle:
	// entries beyond the byte budget were left out, the run was quiescent.
	More      bool `json:"more,omitempty"`
	Quiescent bool `json:"quiescent,omitempty"`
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
// delivered until its ID comes back as an ack. A positive debounce holds
// finished requests until debounce after the first of them ended, so close
// ones come together; a question, stall or failure returns at once.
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
// returned under it, with whether entries beyond the byte budget were left
// out and whether its run was quiescent.
func (s *Service) issueBundleLocked(owner, scope string, entries ackEntries, content []RequestStatus, more, quiescent bool) (*deliveryBundle, error) {
	return s.recordAckLocked(&deliveryBundle{Owner: owner, Scope: scope, ackEntries: entries, Content: content, More: more, Quiescent: quiescent})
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
	cutoff := s.now().Add(-confirmedAckRetention)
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
	bundle.ID, bundle.Sequence, bundle.CreatedAt = newAckID(bundle.Single), s.bundleSequence, s.now().UTC()
	// A single wait's ack ID only makes a later ack of it a no-op after a
	// restart, so it is written without waiting for the disk.
	if err := s.writeBundleFile(bundle.ID+".json", bundle, !bundle.Single); err != nil {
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
		requestWorker := s.requestWorkerLocked(run.request)
		if requestWorker.OwnerID != "" && requestWorker.OwnerID != bundle.Owner {
			// The worker was taken over after the bundle was made: the
			// result also goes to the new owner's next bundle, so the
			// previous owner's ack leaves it undelivered.
			continue
		}
		if err := s.recordDeliveryLocked(requestWorker, &run.request); err != nil {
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

// writeBundleFile replaces the file atomically; with sync it waits until the
// content is on the disk.
func (s *Service) writeBundleFile(name string, value any, sync bool) error {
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
	if sync {
		if err := file.Sync(); err != nil {
			return err
		}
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
	return s.writeBundleFile(confirmedAcksFile, s.confirmedAcks, true)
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
// a no-op. A file it cannot read, or one with another mode or owner than the
// service writes, is skipped with a note in the log: the service still starts.
// A request of a skipped bundle goes into a new bundle, and an ID of a
// skipped confirmed file is refused when it comes back as an ack.
func (s *Service) restoreBundles() {
	directory := s.bundleDirectoryPath()
	s.confirmedAcks = make(map[string]confirmedAck)
	s.bundles = make(map[string]*deliveryBundle)
	changed := false
	data, err := readPrivateFile(filepath.Join(directory, confirmedAcksFile), bundleFileLimit)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		log.Printf("skip %s, the confirmed ack IDs: %v", confirmedAcksFile, err)
		changed = true
	default:
		if err := json.Unmarshal(data, &s.confirmedAcks); err != nil {
			log.Printf("skip %s, the confirmed ack IDs: %v", confirmedAcksFile, err)
			s.confirmedAcks = make(map[string]confirmedAck)
			changed = true
		}
	}

	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("skip the delivery bundles in %s: %v", directory, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == confirmedAcksFile || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		var bundle deliveryBundle
		data, err := readPrivateFile(filepath.Join(directory, name), bundleFileLimit)
		if err == nil {
			err = json.Unmarshal(data, &bundle)
		}
		if err == nil && bundle.ID+".json" != name {
			err = errors.New("its ID does not match the file name")
		}
		if err != nil {
			log.Printf("skip delivery bundle %s: %v", name, err)
			continue
		}
		s.bundleSequence = max(s.bundleSequence, bundle.Sequence)
		if _, confirmed := s.confirmedAcks[bundle.ID]; confirmed || bundle.Single {
			if !confirmed {
				s.confirmedAcks[bundle.ID] = confirmedAck{Owner: bundle.Owner, At: bundle.CreatedAt}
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
		if err := s.writeConfirmedAcksLocked(); err != nil {
			log.Printf("record the confirmed ack IDs: %v", err)
		}
	}
}

func sortDeliveries(pending []pendingDelivery) {
	slices.SortFunc(pending, func(a, b pendingDelivery) int {
		if workers := cmp.Compare(a.worker.ID, b.worker.ID); workers != 0 {
			return workers
		}
		return cmp.Compare(a.request.Sequence, b.request.Sequence)
	})
}
