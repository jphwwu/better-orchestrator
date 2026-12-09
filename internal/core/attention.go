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
	// ShownByTUI is set when a TUI claimed the event, so the service must not
	// show a second notification.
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

// attentionClaimWindow is how long the TUI asked to notify may claim an event
// before the service shows its own notification.
var attentionClaimWindow = 2 * time.Second

type attentionWatch struct {
	events chan WorkerAttention
	// claims is set for a TUI whose terminal shows notifications.
	claims bool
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

// unclaimedAttention is an event a TUI was asked to notify, until the TUI
// claims it or the claim window closes.
type unclaimedAttention struct {
	event WorkerAttention
	timer *time.Timer
}

// AttentionWatchOptions describes the TUI that watches attention events.
type AttentionWatchOptions struct {
	// ClaimNotifications is set for a TUI whose terminal shows notifications.
	ClaimNotifications bool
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
// Notify set, and shows it only after ClaimAttention granted it.
func (s *Service) WatchAttention(options AttentionWatchOptions) (<-chan WorkerAttention, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	watch := &attentionWatch{events: make(chan WorkerAttention, attentionWatchBuffer), claims: options.ClaimNotifications, hostApp: options.HostApp,
		kinds: slices.Clone(options.Kinds)}
	s.attentionWatches = append(s.attentionWatches, watch)

	return watch.events, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		s.attentionWatches = slices.DeleteFunc(s.attentionWatches, func(other *attentionWatch) bool { return other == watch })
	})
}

// ClaimAttention hands the notification for an event to the TUI that asks. It
// grants one claim per event, and only while the claim window is open, so
// never after the service showed its own notification. The attention
// notifier then hears the event marked ShownByTUI.
func (s *Service) ClaimAttention(id string) bool {
	s.mu.Lock()
	unclaimed, ok := s.unclaimedAttention[id]
	if ok {
		delete(s.unclaimedAttention, id)
		unclaimed.timer.Stop()
	}
	notify := s.notifyAttention
	s.mu.Unlock()

	if !ok {
		return false
	}
	if notify != nil {
		event := unclaimed.event
		event.ShownByTUI = true
		go notify(event)
	}
	return true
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

func (s *Service) announceAttentionLocked(worker Worker, kind AttentionKind) {
	if s.conversationViews[worker.ID] > 0 {
		return
	}

	event := WorkerAttention{ID: "attention_" + rand.Text(), Kind: kind, WorkerID: worker.ID, WorkerName: worker.DisplayName(), OwnerLabel: worker.OwnerLabel}

	// The newest claiming TUI whose buffer takes the event is asked to
	// notify; every other TUI hears it only to move its selection.
	asked := false
	for index := len(s.attentionWatches) - 1; index >= 0; index-- {
		watch := s.attentionWatches[index]
		if !watch.knows(kind) {
			continue
		}
		notice := event
		notice.Notify = watch.claims && !asked

		select {
		case watch.events <- notice:
			asked = asked || notice.Notify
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
		s.awaitAttentionClaimLocked(event)
		return
	}
	if notify := s.notifyAttention; notify != nil {
		go notify(event)
	}
}

// awaitAttentionClaimLocked keeps event open for a claim until the claim
// window closes, and then hands it to the attention notifier unclaimed.
func (s *Service) awaitAttentionClaimLocked(event WorkerAttention) {
	if s.unclaimedAttention == nil {
		s.unclaimedAttention = make(map[string]unclaimedAttention)
	}

	s.unclaimedAttention[event.ID] = unclaimedAttention{event: event, timer: time.AfterFunc(attentionClaimWindow, func() {
		s.mu.Lock()
		_, unclaimed := s.unclaimedAttention[event.ID]
		delete(s.unclaimedAttention, event.ID)
		notify := s.notifyAttention
		s.mu.Unlock()

		if unclaimed && notify != nil {
			notify(event)
		}
	})}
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

	worker, err := s.workerLocked(result.WorkerID)
	if err != nil {
		return err
	}

	result.ResultRead = true
	if err := s.persist(worker.worker, result); err != nil {
		return err
	}

	run.request.ResultRead = true
	return nil
}
