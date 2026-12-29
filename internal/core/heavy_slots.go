package core

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// HeavySlotStatus is what a worker shows while one of its heavy commands waits for
// a slot of the machine-wide limit or runs with one: whether it waits, the
// places in use across every service of the state root, the limit, and its
// place in this service's queue while it waits.
type HeavySlotStatus struct {
	Waiting  bool `json:"waiting"`
	Running  int  `json:"running"`
	Limit    int  `json:"limit"`
	Position int  `json:"position,omitempty"`
}

// heavyUse is a worker's share of the heavy-command slots.
type heavyUse struct {
	// waiting counts the worker's commands that wait for a slot; position
	// is the latest place one of them reported.
	waiting, position int
	// held counts the slots and Codex markers the worker holds.
	held int
	// resume is the activity the worker shows again once no command waits;
	// tool updates during the wait change it instead of the wait's text.
	resume string
}

// showActivityLocked sets the worker's latest activity, unless a heavy
// command waits for a slot: the wait stays visible, and the activity shows
// once it ends.
func (s *Service) showActivityLocked(run *workerRun, activity string, observedAt time.Time) {
	if observedAt.IsZero() {
		s.noteActivityLocked(run, activity)
	} else {
		run.activityEvidence = toolActivityEvidence{request: run.active, text: activity, at: observedAt}
	}
	if run.heavy.waiting > 0 {
		run.heavy.resume = activity
		return
	}
	run.worker.LatestActivity = activity
}

// SetHeavySlots makes the service take a slot of store for every heavy
// command it runs or allows. Without a store nothing waits.
func (s *Service) SetHeavySlots(store *heavyslots.Store) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.heavySlots = store
}

const heavyWaitPrefix = "Waiting for a heavy-command slot"

func heavyWaitActivity(running int) string {
	return fmt.Sprintf("%s (%d running)", heavyWaitPrefix, running)
}

// heavyHold is one place a worker holds in the slot store.
type heavyHold struct {
	slot *heavyslots.Slot
	run  *workerRun
	once sync.Once
}

// releaseLocked frees the place; the caller holds s.mu.
func (h *heavyHold) releaseLocked() {
	if h == nil {
		return
	}
	h.once.Do(func() {
		h.slot.Release()
		h.run.heavy.held--
	})
}

func (s *Service) releaseHold(h *heavyHold) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h.releaseLocked()
}

// heavySlotGate is the request's worker.HeavySlotGate: the host sandbox runs of
// Claude Code and OpenCode take a slot through it.
func (s *Service) heavySlotGate(run *workerRun, request *requestRun) worker.HeavySlotGate {
	return func(ctx context.Context, command string) (func(), error) {
		if !sandbox.HeavyCommand(command) {
			return func() {}, ctx.Err()
		}
		hold, err := s.takeHeavySlot(ctx, run, request)
		if err != nil {
			return func() {}, err
		}
		return func() { s.releaseHold(hold) }, nil
	}
}

// takeHeavySlot waits for a slot for a command of run's worker. While it
// waits the worker shows it, and the request's stall clock does not run;
// the wait wakes no wait of a coordinating agent. Only ctx ends it. A
// service without a store returns a hold that frees nothing.
func (s *Service) takeHeavySlot(ctx context.Context, run *workerRun, request *requestRun) (*heavyHold, error) {
	s.mu.Lock()
	store := s.heavySlots
	s.mu.Unlock()
	if store == nil {
		return nil, ctx.Err()
	}

	waiting := false
	slot, err := store.Acquire(ctx, func(wait heavyslots.Wait) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !waiting {
			waiting = true
			if run.heavy.waiting == 0 {
				run.heavy.resume = run.worker.LatestActivity
			}
			run.heavy.waiting++
			request.heavyWaiting++
		}
		run.heavy.position = wait.Position
		if !request.isCanceled() {
			run.worker.LatestActivity = heavyWaitActivity(wait.Running)
		}
	})

	s.mu.Lock()
	defer s.mu.Unlock()
	if waiting {
		run.heavy.waiting--
		request.heavyWaiting--
		if request.heavyWaiting == 0 && request.request.hasForegroundTool() {
			s.advanceToolProgressLocked(request)
			s.notifyDeliveryLocked()
		}
		if run.heavy.waiting == 0 && strings.HasPrefix(run.worker.LatestActivity, heavyWaitPrefix) {
			run.worker.LatestActivity = run.heavy.resume
		}
	}
	if err != nil {
		return nil, err
	}
	run.heavy.held++
	return &heavyHold{slot: slot, run: run}, nil
}

// heavySlotStatusLocked is what the worker shows of its heavy commands, or nil.
func (s *Service) heavySlotStatusLocked(run *workerRun) *HeavySlotStatus {
	if s.heavySlots == nil || run.heavy.waiting == 0 && run.heavy.held == 0 {
		return nil
	}
	usage := s.heavySlots.Usage()
	shown := &HeavySlotStatus{Waiting: run.heavy.waiting > 0, Running: usage.Running, Limit: usage.Limit}
	if shown.Waiting {
		shown.Position = run.heavy.position
	}
	return shown
}

// allowAfterHeavySlot makes an allow of a heavy command that Claude Code or
// OpenCode runs in its own sandbox wait for a slot: the runtime gets the
// answer only once the service holds one, and the slot stays held until the
// tool's result (approval Completed), the cancel or the request's end. A
// deny goes through at once; a command canceled while it waits is denied
// and never starts. Codex commands are only counted (countRuntimeCommand).
func (s *Service) allowAfterHeavySlot(run *workerRun, request *requestRun, operation runtime.Operation, respond func(runtime.Decision) error) func(runtime.Decision) error {
	if s.countCommandsWithoutWaiting(run.worker.Runtime) || !sandbox.HeavyCommand(operation.Command) {
		return respond
	}
	requestID := request.request.RequestID
	return func(decision runtime.Decision) error {
		if decision == runtime.Deny {
			return respond(decision)
		}
		go func() {
			hold, err := s.takeHeavySlot(request.cancelContext, run, request)
			if err != nil {
				_ = respond(runtime.Deny)
				return
			}
			if !s.keepRequestHold(request, approvalHoldKey(operation.ItemID), hold) {
				_ = respond(runtime.Deny)
				return
			}
			if err := respond(decision); err != nil {
				log.Printf("could not answer the heavy command approval of request %s", requestID)
				s.releaseRequestHold(request, approvalHoldKey(operation.ItemID))
			}
		}()
		return nil
	}
}

// approvalHoldKey keys the hold of an allowed heavy command of Claude Code
// or OpenCode, which ends with the approval's item.
func approvalHoldKey(itemID string) string {
	return "approval:" + itemID
}

// runtimeCommandHoldKey keys a counted command by its turn and item.
func runtimeCommandHoldKey(turnID, itemID string) string {
	return "runtime:" + turnID + "/" + itemID
}

// keepRequestHold records a hold that ends with an event of the request or
// with the request itself. A request that already ended frees it at once.
func (s *Service) keepRequestHold(request *requestRun, key string, hold *heavyHold) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hold == nil {
		return !request.heavyClosed
	}
	if request.heavyClosed || request.isCanceled() {
		hold.releaseLocked()
		return false
	}
	if request.heavyHolds == nil {
		request.heavyHolds = make(map[string]*heavyHold)
	}
	request.heavyHolds[key].releaseLocked()
	request.heavyHolds[key] = hold
	return true
}

func (s *Service) releaseRequestHold(request *requestRun, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseRequestHoldLocked(request, key)
}

func (s *Service) releaseRequestHoldLocked(request *requestRun, key string) {
	request.heavyHolds[key].releaseLocked()
	delete(request.heavyHolds, key)
}

// releaseRequestHolds frees every place the request still holds, when its
// turn ended: the runtime ran or abandoned those commands.
func (s *Service) releaseRequestHolds(request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	request.heavyClosed = true
	for key := range request.heavyHolds {
		s.releaseRequestHoldLocked(request, key)
	}
}

// countRuntimeCommand counts a heavy command that a runtime runs in its own
// sandbox while its item runs. The service cannot hold it, so it never
// waits; it takes a marker place that other commands wait for.
func (s *Service) countRuntimeCommand(run *workerRun, request *requestRun, update runtime.ToolUpdate) {
	if update.ItemID == "" {
		return
	}
	key := runtimeCommandHoldKey(update.TurnID, update.ItemID)

	s.mu.Lock()
	store := s.heavySlots
	_, counted := request.heavyHolds[key]
	s.mu.Unlock()
	if store == nil {
		return
	}
	// An update without a status, such as an output delta, changes nothing.
	if update.Status == "" {
		return
	}
	if update.Status != toolRunning {
		if counted {
			s.releaseRequestHold(request, key)
		}
		return
	}
	command := update.FullCommand
	if command == "" {
		command = update.Call
	}
	if counted || update.Kind != "exec" || update.OwnHeavySlot || !sandbox.HeavyCommand(command) {
		return
	}

	slot, err := store.Count()
	if err != nil {
		log.Printf("count heavy command of worker %s: %v", run.worker.ID, err)
		return
	}
	s.mu.Lock()
	run.heavy.held++
	s.mu.Unlock()
	s.keepRequestHold(request, key, &heavyHold{slot: slot, run: run})
}

func (s *Service) countCommandsWithoutWaiting(runtime Runtime) bool {
	backend, _ := s.backendFor(runtime)
	counter, ok := backend.(worker.UnthrottledCommands)
	return ok && counter.CountCommandsWithoutWaiting()
}
