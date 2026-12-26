package core

import (
	"crypto/rand"
	"errors"
	"slices"
	"sync"
	"time"
)

type AttentionKind string

const (
	AttentionApproval AttentionKind = "approval"
	AttentionQuestion AttentionKind = "question"
)

// WorkerAttention describes a new request for user input without its contents.
type WorkerAttention struct {
	// ID names this event; the TUI asked to notify claims it by this ID.
	ID         string        `json:"id,omitempty"`
	Kind       AttentionKind `json:"kind"`
	WorkerID   string        `json:"worker_id"`
	WorkerName string        `json:"worker_name,omitempty"`
	OwnerLabel string        `json:"owner_label,omitempty"`
	// Notify asks the TUI that receives the event to claim it and, once the
	// claim is granted, raise the notification through its terminal. At most
	// one TUI gets it set for an event.
	Notify bool `json:"notify,omitempty"`
	// Offer reaches only the TUI selected for an acknowledged notification.
	Offer string `json:"offer,omitempty"`
	// ShownByTUI suppresses the desktop fallback after a display report or
	// a claim under the legacy protocol.
	ShownByTUI bool `json:"-"`
	// TUIOpen is set when a TUI was connected as the event arrived, and
	// HostApp is the bundle ID of the app that hosts the newest one, empty
	// when it is unknown. The service's own notification brings that app
	// forward on a click.
	TUIOpen bool   `json:"-"`
	HostApp string `json:"-"`
}

// attentionWatchBuffer holds the events a slow TUI has not read yet; further
// events for it are dropped rather than blocking the service.
const attentionWatchBuffer = 16

// attentionClaimWindow bounds the entire handoff, from offer to display report.
var attentionClaimWindow = 2 * time.Second

type attentionWatch struct {
	events chan WorkerAttention
	// claims is set for a TUI whose terminal shows notifications.
	claims bool
	// displayAck is set by TUIs that report a successful terminal write.
	displayAck bool
	// hostApp is the bundle ID of the app that hosts the TUI, or empty.
	hostApp string
	// kinds are the attention kinds the TUI announced beyond approvals and
	// questions, which every TUI knows.
	kinds []AttentionKind
}

// knows reports whether the TUI understands events of the kind. A TUI that
// does not gets no such event, so the service notifies for it.
func (watch *attentionWatch) knows(kind AttentionKind) bool {
	return kind == AttentionApproval || kind == AttentionQuestion || slices.Contains(watch.kinds, kind)
}

// pendingAttention tracks one notification handoff independently of the
// question, approval or stall that prompted it.
type pendingAttention struct {
	event   WorkerAttention
	offer   string
	receipt string
	expires time.Time
	timer   *time.Timer
	pending func() bool // Reads the underlying item with the service lock held.
}

// AttentionReservation is returned only to the TUI that reserved the offer.
// An empty receipt means the reservation was refused.
type AttentionReservation struct {
	Receipt string    `json:"receipt"`
	Expires time.Time `json:"expires"`
}

// AttentionWatchOptions describes the TUI that watches attention events.
type AttentionWatchOptions struct {
	// ClaimNotifications is set for a TUI whose terminal shows notifications.
	ClaimNotifications bool
	// DisplayAck opts into reservation followed by a display report.
	DisplayAck bool
	// HostApp is the bundle ID of the app that hosts the TUI, empty when it
	// is unknown. A notification the service shows itself brings that app to
	// the front on a click.
	HostApp string
	// Kinds are the attention kinds the TUI knows beyond approvals and
	// questions, such as stalled. An older TUI announces none.
	Kinds []AttentionKind
}

// WatchAttention hands new attention events to a connected TUI until the
// returned function is called. A TUI that claims notifications raises them
// through its terminal: for each event the newest claiming TUI gets it with
// Notify set. Current TUIs reserve the offer and report a terminal write.
func (s *Service) WatchAttention(options AttentionWatchOptions) (<-chan WorkerAttention, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	watch := &attentionWatch{events: make(chan WorkerAttention, attentionWatchBuffer), claims: options.ClaimNotifications, hostApp: options.HostApp,
		displayAck: options.DisplayAck, kinds: slices.Clone(options.Kinds)}
	s.attentionWatches = append(s.attentionWatches, watch)

	return watch.events, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		s.attentionWatches = slices.DeleteFunc(s.attentionWatches, func(other *attentionWatch) bool { return other == watch })
	})
}

// ClaimAttention completes a legacy handoff. Legacy TUIs cannot report a
// terminal write, so this preserves their original claim semantics.
func (s *Service) ClaimAttention(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	notice := s.availableAttentionLocked(id)
	if notice == nil || notice.offer != "" {
		return false
	}
	s.finishAttentionDisplayLocked(notice)
	return true
}

// ReserveAttention grants the selected TUI one chance to write a notification.
// Expiry still triggers fallback until the TUI reports that write.
func (s *Service) ReserveAttention(id, offer string) AttentionReservation {
	s.mu.Lock()
	defer s.mu.Unlock()

	notice := s.availableAttentionLocked(id)
	if notice == nil || offer == "" || notice.offer != offer || notice.receipt != "" {
		return AttentionReservation{}
	}
	notice.receipt = rand.Text()
	return AttentionReservation{Receipt: notice.receipt, Expires: notice.expires}
}

// ReportAttentionDisplayed completes the handoff for a live reservation.
// Duplicate reports and receipts from expired reservations have no effect.
func (s *Service) ReportAttentionDisplayed(id, receipt string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	notice := s.availableAttentionLocked(id)
	if notice != nil && receipt != "" && notice.receipt == receipt {
		s.finishAttentionDisplayLocked(notice)
	}
}

func (s *Service) availableAttentionLocked(id string) *pendingAttention {
	notice := s.pendingAttention[id]
	if notice == nil || !time.Now().Before(notice.expires) || !notice.pending() {
		return nil
	}
	return notice
}

func (s *Service) finishAttentionDisplayLocked(notice *pendingAttention) {
	delete(s.pendingAttention, notice.event.ID)
	notice.timer.Stop()
	if notify := s.notifyAttention; notify != nil {
		event := notice.event
		event.ShownByTUI = true
		go notify(event)
	}
}

func (s *Service) SetWorkerAttentionNotifier(notify func(WorkerAttention)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifyAttention = notify
}

// WatchWorkerConversation suppresses new notices while a TUI shows the worker.
// The returned function releases this TUI's view.
func (s *Service) WatchWorkerConversation(workerID string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.workerLocked(workerID); err != nil {
		return nil, err
	}

	if s.conversationViews == nil {
		s.conversationViews = make(map[string]int)
	}
	s.conversationViews[workerID]++

	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		s.conversationViews[workerID]--
		if s.conversationViews[workerID] == 0 {
			delete(s.conversationViews, workerID)
		}
	}), nil
}

func (s *Service) announceAttentionLocked(worker Worker, kind AttentionKind, pending func() bool) {
	if s.conversationViews[worker.ID] > 0 {
		return
	}

	event := WorkerAttention{ID: "attention_" + rand.Text(), Kind: kind, WorkerID: worker.ID, WorkerName: worker.DisplayName(), OwnerLabel: worker.OwnerLabel}

	// The newest claiming TUI whose buffer takes the event is asked to
	// notify; every other TUI hears it only to move its selection.
	asked, offer := false, ""
	for index := len(s.attentionWatches) - 1; index >= 0; index-- {
		watch := s.attentionWatches[index]
		if !watch.knows(kind) {
			continue
		}
		notice := event
		notice.Notify = watch.claims && !asked
		if notice.Notify && watch.displayAck {
			notice.Offer = rand.Text()
		}

		select {
		case watch.events <- notice:
			if notice.Notify {
				asked, offer = true, notice.Offer
			}
		default:
		}
	}

	// Only the service's own notification needs to know where a click leads:
	// the host app of the newest TUI that knows its host.
	event.TUIOpen = len(s.attentionWatches) > 0
	for index := len(s.attentionWatches) - 1; index >= 0 && event.HostApp == ""; index-- {
		event.HostApp = s.attentionWatches[index].hostApp
	}

	if asked {
		s.awaitAttentionDisplayLocked(event, offer, pending)
		return
	}
	if notify := s.notifyAttention; notify != nil {
		go notify(event)
	}
}

func (s *Service) awaitAttentionDisplayLocked(event WorkerAttention, offer string, pending func() bool) {
	if s.pendingAttention == nil {
		s.pendingAttention = make(map[string]*pendingAttention)
	}

	expires := time.Now().Add(attentionClaimWindow)
	timer := time.AfterFunc(time.Until(expires), func() {
		s.mu.Lock()
		notice := s.pendingAttention[event.ID]
		delete(s.pendingAttention, event.ID)
		fallback := notice != nil && notice.pending()
		notify := s.notifyAttention
		s.mu.Unlock()

		if fallback && notify != nil {
			notify(event)
		}
	})
	s.pendingAttention[event.ID] = &pendingAttention{event: event, offer: offer, expires: expires, timer: timer, pending: pending}
}

func (r Request) HasResult() bool {
	return r.Status == completed || r.Status == failed
}

func (s *Service) MarkResultRead(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	run := s.requests[id]
	if run == nil {
		return ErrRequestNotFound
	}

	result := run.request
	if !result.HasResult() {
		return errors.New("request does not have a result")
	}
	if result.ResultRead {
		return nil
	}

	_, err := s.workerLocked(result.WorkerID)
	if err != nil {
		return err
	}

	result.ResultRead = true
	return s.saveRequest(&run.request, result)
}
