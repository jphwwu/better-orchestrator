package core

import (
	"slices"
	"testing"
)

func TestQuiescence(t *testing.T) {
	t.Parallel()
	idle := runWorkerState{WorkerID: "worker_idle"}
	working := runWorkerState{WorkerID: "worker_busy", RequestID: "request_busy", Working: true}
	for _, test := range []struct {
		name      string
		state     runState
		wake      string
		quiet     bool
		busy      []string
		busyCause []string
	}{
		{name: "no worker works", state: runState{Workers: []runWorkerState{idle}}, quiet: true},
		{name: "every worker is closed", state: runState{Workers: []runWorkerState{{WorkerID: "worker_closed", Closed: true}}}, quiet: true},
		{name: "a finished request in a quiet run", state: runState{Workers: []runWorkerState{idle}, Events: []string{runEventFinished}}, quiet: true},
		{name: "a running request", state: runState{Workers: []runWorkerState{idle, working}}, busy: []string{"worker_busy"}, busyCause: []string{busyWorking}},
		{name: "a running review", state: runState{Workers: []runWorkerState{{WorkerID: "worker_writer", ReviewPending: true}}},
			busy: []string{"worker_writer"}, busyCause: []string{busyReview}},
		{name: "a correction round or hold", state: runState{Workers: []runWorkerState{{WorkerID: "worker_writer", Correction: true}}},
			busy: []string{"worker_writer"}, busyCause: []string{busyCorrection}},
		{name: "a queued follow-up", state: runState{Workers: []runWorkerState{{WorkerID: "worker_writer", Queued: true}}},
			busy: []string{"worker_writer"}, busyCause: []string{busyQueued}},
		{name: "a confirmed question keeps the run busy", state: runState{Workers: []runWorkerState{{WorkerID: "worker_asks", Working: true, Question: true}}},
			busy: []string{"worker_asks"}, busyCause: []string{busyQuestion}},
		{name: "a confirmed stall keeps the run busy", state: runState{Workers: []runWorkerState{{WorkerID: "worker_silent", Working: true, Stalled: true}}},
			busy: []string{"worker_silent"}, busyCause: []string{busyStalled}},
		{name: "a pending approval keeps the run busy", state: runState{Workers: []runWorkerState{{WorkerID: "worker_asks", Working: true, Approval: true}}},
			busy: []string{"worker_asks"}, busyCause: []string{busyApproval}},
		{name: "a finished request while another works", state: runState{Workers: []runWorkerState{idle, working}, Events: []string{runEventFinished}},
			busy: []string{"worker_busy"}, busyCause: []string{busyWorking}},
		{name: "a new question wakes at once", state: runState{Workers: []runWorkerState{working}, Events: []string{runEventFinished, WokeForQuestion}},
			wake: WokeForQuestion, busy: []string{"worker_busy"}, busyCause: []string{busyWorking}},
		{name: "a new stall wakes at once", state: runState{Workers: []runWorkerState{working}, Events: []string{WokeForStall}},
			wake: WokeForStall, busy: []string{"worker_busy"}, busyCause: []string{busyWorking}},
		{name: "a rate limit wakes at once", state: runState{Workers: []runWorkerState{{WorkerID: "worker_limited", Working: true, RateLimited: true}},
			Events: []string{WokeForRateLimit}}, wake: WokeForRateLimit, busy: []string{"worker_limited"}, busyCause: []string{busyRateLimited}},
		{name: "a failure wakes at once", state: runState{Workers: []runWorkerState{working}, Events: []string{WokeForFailure}},
			wake: WokeForFailure, busy: []string{"worker_busy"}, busyCause: []string{busyWorking}},
		{name: "a question wakes before a failure", state: runState{Workers: []runWorkerState{working}, Events: []string{WokeForFailure, WokeForQuestion}},
			wake: WokeForQuestion, busy: []string{"worker_busy"}, busyCause: []string{busyWorking}},
	} {
		t.Run(test.name, func(t *testing.T) {
			verdict := quiescence(test.state)
			var busy, causes []string
			for _, item := range verdict.Busy {
				busy = append(busy, item.WorkerID)
				causes = append(causes, item.Reasons...)
			}
			if verdict.Wake != test.wake || verdict.Quiet != test.quiet || !slices.Equal(busy, test.busy) || !slices.Equal(causes, test.busyCause) {
				t.Fatalf("quiescence = wake %q, quiet %v, busy %v %v; want wake %q, quiet %v, busy %v %v",
					verdict.Wake, verdict.Quiet, busy, causes, test.wake, test.quiet, test.busy, test.busyCause)
			}
		})
	}
}
