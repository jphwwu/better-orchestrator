package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	bundleOwner = "conversation-a"
	otherOwner  = "conversation-b"
)

// bundleFixture is a service restored from records of finished requests,
// with a clock the test sets.
type bundleFixture struct {
	t     *testing.T
	state string
	clock time.Time
	*Service
}

// newBundleFixture records a read-only worker of bundleOwner with finished,
// undelivered requests and starts a service on those records.
func newBundleFixture(t *testing.T, finished ...string) *bundleFixture {
	t.Helper()
	f := &bundleFixture{t: t, state: t.TempDir(), clock: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	records := newRequestState(f.state)
	worker := Worker{ID: "worker_a", Role: readOnly, Repository: t.TempDir(), WorkerOwner: WorkerOwner{OwnerID: bundleOwner}}
	records.workers = []*workerRun{{worker: worker}}
	for i, id := range finished {
		request := Request{Receipt: Receipt{WorkerID: worker.ID, RequestID: id}, Sequence: i + 1, Sender: Coordinator, Status: completed, Reply: "Reply of " + id}
		worker.RequestIDs = append(worker.RequestIDs, id)
		worker.LatestRequestID = id
		if err := records.writeRecord(worker, request); err != nil {
			t.Fatal(err)
		}
	}
	f.restart()
	return f
}

// restart starts a new service on the state directory, as a service
// restart does.
func (f *bundleFixture) restart() {
	f.t.Helper()
	service := newService(f.t.Context(), f.state, "", "")
	service.now = func() time.Time { return f.clock }
	if err := service.restore(); err != nil {
		f.t.Fatal(err)
	}
	service.restoreBundles()
	f.Service = service
}

// finish adds a finished, undelivered request to the worker, as if it had
// just ended.
func (f *bundleFixture) finish(workerID, requestID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, err := f.workerLocked(workerID)
	if err != nil {
		f.t.Fatal(err)
	}
	request := Request{Receipt: Receipt{WorkerID: workerID, RequestID: requestID}, Status: completed, Reply: "Reply of " + requestID}
	addFixtureRequest(f.t, f.Service, run, &requestRun{request: request, done: make(chan struct{})})
	f.notifyDeliveryLocked()
}

func (f *bundleFixture) wait(owner, ack string) DeliveryBundle {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	defer cancel()
	bundle, err := f.WaitAnyBundle(ctx, owner, ack, 0)
	if err != nil {
		f.t.Fatalf("wait --any --ack %q: %v", ack, err)
	}
	return bundle
}

// requireBlocks checks that the wait finds nothing to return.
func (f *bundleFixture) requireBlocks(owner, ack string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 50*time.Millisecond)
	defer cancel()
	if bundle, err := f.WaitAnyBundle(ctx, owner, ack, 0); !errors.Is(err, context.DeadlineExceeded) {
		f.t.Fatalf("wait --any --ack %q = %+v, %v; want it to block", ack, bundle, err)
	}
}

func (f *bundleFixture) delivered(requestID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[requestID].request.delivered
}

func requestIDs(bundle DeliveryBundle) []string {
	var ids []string
	for _, status := range bundle.Statuses {
		ids = append(ids, status.RequestID)
	}
	return ids
}

func requireBundle(t *testing.T, bundle DeliveryBundle, repeat bool, ids ...string) {
	t.Helper()
	if bundle.ID == "" || bundle.Repeat != repeat || !slices.Equal(requestIDs(bundle), ids) {
		t.Fatalf("bundle %q repeat %v with %v, want repeat %v with %v", bundle.ID, bundle.Repeat, requestIDs(bundle), repeat, ids)
	}
}

func bundleContent(t *testing.T, bundle DeliveryBundle) string {
	t.Helper()
	var results []CoordinatorRequest
	for _, status := range bundle.Statuses {
		results = append(results, status.CoordinatorResult(false))
	}
	data, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A wait for any reply has no way to say that more is coming, so it never
// splits a bundle; the failure details stay bounded per request instead.
func TestWaitAnyKeepsEveryRequestInOneBundleWithCappedFailureDetails(t *testing.T) {
	var ids []string
	for i := range 30 {
		ids = append(ids, fmt.Sprintf("request_%02d", i))
	}
	f := newBundleFixture(t, ids...)
	f.mu.Lock()
	for _, id := range ids {
		for range 4 {
			f.requests[id].request.ToolGroups = append(f.requests[id].request.ToolGroups, ToolGroup{
				Kind: "exec", Call: strings.Repeat("<", 160), Status: failed, Output: strings.Repeat(">", 160),
			})
		}
	}
	f.mu.Unlock()

	bundle := f.wait(bundleOwner, "")
	var delivered []string
	for _, status := range bundle.Statuses {
		entry := status.CoordinatorBundleResult(false)
		if len(entry.StepSummary.Failures) != bundleStepFailureLimit || entry.StepSummary.FailuresOmitted != 1 {
			t.Fatalf("%s has %d failure details and %d omitted", entry.RequestID, len(entry.StepSummary.Failures), entry.StepSummary.FailuresOmitted)
		}
		delivered = append(delivered, entry.RequestID)
	}
	if !slices.Equal(delivered, ids) {
		t.Fatalf("one wait delivered %v", delivered)
	}
}

func TestFinishedRequestsComeInOneBundleThatOnlyItsAckConfirms(t *testing.T) {
	f := newBundleFixture(t, "request_1", "request_2", "request_3")

	first := f.wait(bundleOwner, "")
	requireBundle(t, first, false, "request_1", "request_2", "request_3")
	if f.delivered("request_1") {
		t.Fatal("sending the bundle marked its request delivered")
	}

	// A wait without the ID confirms nothing, also long after.
	f.clock = f.clock.Add(30 * 24 * time.Hour)
	again := f.wait(bundleOwner, "")
	requireBundle(t, again, true, "request_1", "request_2", "request_3")
	if again.ID != first.ID || bundleContent(t, again) != bundleContent(t, first) {
		t.Fatalf("repeat %q differs from the first send %q", again.ID, first.ID)
	}

	f.requireBlocks(bundleOwner, first.ID)
	for _, id := range []string{"request_1", "request_2", "request_3"} {
		if !f.delivered(id) {
			t.Fatalf("%s is not delivered after the ack", id)
		}
	}
	// The same ack again is a no-op.
	f.requireBlocks(bundleOwner, first.ID)
}

func TestARequestThatFinishesAfterTheSendComesInANewBundle(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	first := f.wait(bundleOwner, "")
	f.finish("worker_a", "request_2")

	requireBundle(t, f.wait(bundleOwner, ""), true, "request_1")
	next := f.wait(bundleOwner, first.ID)
	requireBundle(t, next, false, "request_2")
	if next.ID == first.ID {
		t.Fatal("the new bundle reused the confirmed ID")
	}
}

func TestTwoWaitsOfOneOwnerGetTheSameBundleAndNoResultTwice(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	var group sync.WaitGroup
	bundles := make([]DeliveryBundle, 2)
	for i := range bundles {
		group.Go(func() { bundles[i] = f.wait(bundleOwner, "") })
	}
	group.Wait()
	if bundles[0].ID != bundles[1].ID || bundles[0].Repeat == bundles[1].Repeat {
		t.Fatalf("two waits got %q (repeat %v) and %q (repeat %v), want one bundle sent once and repeated once",
			bundles[0].ID, bundles[0].Repeat, bundles[1].ID, bundles[1].Repeat)
	}

	f.finish("worker_a", "request_2")
	requireBundle(t, f.wait(bundleOwner, bundles[0].ID), false, "request_2")
}

func TestAnAckOfAnotherOwnersBundleIsRefusedAndConfirmsNothing(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	first := f.wait(bundleOwner, "")

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := f.WaitAnyBundle(ctx, otherOwner, first.ID, 0); !errors.Is(err, ErrUnknownAck) {
		t.Fatalf("ack of another owner's bundle = %v, want it refused", err)
	}
	if _, err := f.WaitAnyBundle(ctx, bundleOwner, "bundle_neverissued", 0); !errors.Is(err, ErrUnknownAck) {
		t.Fatalf("ack of an ID never issued = %v, want it refused", err)
	}
	if f.delivered("request_1") {
		t.Fatal("a refused ack confirmed the bundle")
	}
	requireBundle(t, f.wait(bundleOwner, ""), true, "request_1")
}

func TestABundleSurvivesARestartBeforeItsAck(t *testing.T) {
	f := newBundleFixture(t, "request_1", "request_2")
	first := f.wait(bundleOwner, "")

	// The service stops after it recorded the bundle, whether or not the
	// answer reached the client.
	f.restart()
	again := f.wait(bundleOwner, "")
	requireBundle(t, again, true, "request_1", "request_2")
	if again.ID != first.ID || bundleContent(t, again) != bundleContent(t, first) {
		t.Fatalf("after the restart bundle %q = %s, want %q = %s", again.ID, bundleContent(t, again), first.ID, bundleContent(t, first))
	}

	f.finish("worker_a", "request_3")
	requireBundle(t, f.wait(bundleOwner, first.ID), false, "request_3")
}

func TestACorruptConfirmedFileDoesNotStopTheServiceAndKeepsTheUnconfirmedBundles(t *testing.T) {
	f := newBundleFixture(t, "request_1", "request_2")
	first := f.wait(bundleOwner, "")
	confirmed := filepath.Join(f.state, bundleDirectory, confirmedAcksFile)
	if err := os.WriteFile(confirmed, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	f.restart()
	again := f.wait(bundleOwner, "")
	if again.ID != first.ID || !again.Repeat {
		t.Fatalf("after the restart bundle %q repeat %v, want %q again", again.ID, again.Repeat, first.ID)
	}
}

func TestAnUnreadableOrForeignBundleFileIsSkippedAndDoesNotStopTheService(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	first := f.wait(bundleOwner, "")
	directory := filepath.Join(f.state, bundleDirectory)
	// A file another mode than the service writes, and a directory where a
	// bundle file should be.
	if err := os.WriteFile(filepath.Join(directory, "bundle_loose.json"), []byte(`{"id":"bundle_loose","owner":"conversation-a"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(directory, "bundle_dir.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, confirmedAcksFile), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}

	f.restart()
	again := f.wait(bundleOwner, "")
	requireBundle(t, again, true, "request_1")
	if again.ID != first.ID {
		t.Fatalf("after the restart bundle %q, want %q", again.ID, first.ID)
	}
}

func TestARepeatedAckAfterARestartIsANoOp(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	first := f.wait(bundleOwner, "")
	f.requireBlocks(bundleOwner, first.ID)

	f.restart()
	f.clock = f.clock.Add(6 * 24 * time.Hour)
	f.requireBlocks(bundleOwner, first.ID)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := f.WaitAnyBundle(ctx, otherOwner, first.ID, 0); !errors.Is(err, ErrUnknownAck) {
		t.Fatalf("another owner's ack of a confirmed ID = %v, want it refused", err)
	}
}

func TestTheLastAckIsAppliedBeforeTheOwnerIsToldItOwnsNoWorkers(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	first := f.wait(bundleOwner, "")
	f.mu.Lock()
	f.workers[0].worker.Closed = true
	f.mu.Unlock()

	// The unconfirmed bundle still comes before the refusal.
	requireBundle(t, f.wait(bundleOwner, ""), true, "request_1")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := f.WaitAnyBundle(ctx, bundleOwner, first.ID, 0); !errors.Is(err, ErrNoOwnedWorkers) {
		t.Fatalf("final wait = %v, want no owned workers", err)
	}
	if !f.delivered("request_1") {
		t.Fatal("the refused wait did not apply its ack")
	}
}

func TestATakenOverWorkersUnconfirmedResultReachesTheNewOwner(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	formerBundle := f.wait(bundleOwner, "")

	// Conversation B sends the worker a follow-up and so takes it over.
	f.mu.Lock()
	f.workers[0].worker.OwnerID = otherOwner
	f.mu.Unlock()
	f.finish("worker_a", "request_2")

	requireBundle(t, f.wait(otherOwner, ""), false, "request_1", "request_2")
	// The previous owner's bundle stays as it was and can still be acked.
	requireBundle(t, f.wait(bundleOwner, ""), true, "request_1")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := f.WaitAnyBundle(ctx, bundleOwner, formerBundle.ID, 0); !errors.Is(err, ErrNoOwnedWorkers) {
		t.Fatalf("former owner's ack = %v, want it applied and then no owned workers", err)
	}
}

func TestAnAckOfThePreviousOwnerAfterATakeoverStillLeavesTheResultForTheNewOwner(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	formerBundle := f.wait(bundleOwner, "")
	f.mu.Lock()
	f.workers[0].worker.OwnerID = otherOwner
	f.mu.Unlock()

	// The previous owner confirms its bundle before the new owner waits.
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := f.WaitAnyBundle(ctx, bundleOwner, formerBundle.ID, 0); !errors.Is(err, ErrNoOwnedWorkers) {
		t.Fatalf("former owner's ack = %v, want it applied and then no owned workers", err)
	}

	newOwners := f.wait(otherOwner, "")
	requireBundle(t, newOwners, false, "request_1")
	f.requireBlocks(otherOwner, newOwners.ID)
	if !f.delivered("request_1") {
		t.Fatal("the new owner's ack did not deliver the request")
	}
}

func TestNewOwnerStillReceivesBundleAfterTheFormerOwnerReadsTheResult(t *testing.T) {
	for _, name := range []string{"live", "after_restart"} {
		t.Run(name, func(t *testing.T) {
			f := newBundleFixture(t, "request_1")
			requireBundle(t, f.wait(bundleOwner, ""), false, "request_1")

			// A follow-up from the new owner transfers the worker.
			f.workers[0].worker.OwnerID = otherOwner
			f.finish("worker_a", "request_2")
			first := f.wait(otherOwner, "")
			requireBundle(t, first, false, "request_1", "request_2")

			// The coordinator's targeted status read accepts an ID from
			// any conversation, including the former owner.
			if _, err := f.DeliveryStatus("request_1"); err != nil {
				t.Fatal(err)
			}
			if name == "after_restart" {
				f.restart()
			}
			replay := f.wait(otherOwner, "")
			requireBundle(t, replay, true, "request_1", "request_2")
			if replay.ID != first.ID || bundleContent(t, replay) != bundleContent(t, first) {
				t.Fatalf("replayed bundle %q differs from %q", replay.ID, first.ID)
			}
		})
	}
}

func TestABundleReplaysEveryFinishedRequestAfterATargetedRead(t *testing.T) {
	f := newBundleFixture(t, "request_1", "request_2")
	first := f.wait(bundleOwner, "")
	if _, err := f.DeliveryStatus("request_1"); err != nil {
		t.Fatal(err)
	}
	replay := f.wait(bundleOwner, "")
	requireBundle(t, replay, true, "request_1", "request_2")
	if replay.ID != first.ID || bundleContent(t, replay) != bundleContent(t, first) {
		t.Fatalf("replayed bundle %q differs from %q", replay.ID, first.ID)
	}
	f.requireBlocks(bundleOwner, first.ID)
}

func TestAQuestionComesBackUntilItsAckAndNotAfter(t *testing.T) {
	owner := WorkerOwner{OwnerID: bundleOwner}
	service, run, request := questionService(t, owner)
	service.now = time.Now
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "Which branch?"}},
		func(worker.QuestionAnswers) error { return nil }, nil)

	// A single wait returns it with an ack ID, again and again until the ack.
	options := WaitOptions{}
	first, err := service.WaitRequests(t.Context(), []string{"request_one"}, owner.OwnerID, false, options)
	if err != nil || !first.AwaitingAnswer || first.AckID == "" {
		t.Fatalf("single wait = %+v, %v; want the question with an ack ID", first, err)
	}
	again, err := service.WaitRequests(t.Context(), []string{"request_one"}, owner.OwnerID, false, options)
	if err != nil || !again.AwaitingAnswer || again.AckID != first.AckID {
		t.Fatalf("next single wait = %+v, %v; want the same question and ack ID", again, err)
	}
	// A bundle carries it too while it is unconfirmed.
	bundle, err := service.WaitAnyBundle(t.Context(), owner.OwnerID, "", 0)
	if err != nil || len(bundle.Statuses) != 1 || !bundle.Statuses[0].AwaitingAnswer {
		t.Fatalf("bundle = %+v, %v; want the question", bundle, err)
	}

	// The single wait's ack confirms it for bundles as well.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if status, err := service.WaitRequests(ctx, []string{"request_one"}, owner.OwnerID, false, WaitOptions{Ack: first.AckID}); err == nil {
		t.Fatalf("wait after the ack returned %+v", status)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if result, err := service.WaitAnyBundle(ctx, owner.OwnerID, bundle.ID, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait --any after both acks = %+v, %v; want it to block", result, err)
	}
}

func TestAnExpiredQuestionNoLongerWakesASingleWaitThatNeverAckedIt(t *testing.T) {
	owner := WorkerOwner{OwnerID: bundleOwner}
	service, run, request := questionService(t, owner)
	service.now = time.Now
	observer := service.questionObserver(run, request)
	observer.Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "Which branch?"}},
		func(worker.QuestionAnswers) error { return nil }, nil)
	options := WaitOptions{}
	first, err := service.WaitRequests(t.Context(), []string{"request_one"}, owner.OwnerID, false, options)
	if err != nil || !first.AwaitingAnswer {
		t.Fatalf("single wait = %+v, %v; want the question", first, err)
	}

	// The runtime withdraws the form, as an ACP disconnect does.
	observer.Resolved("server")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if status, err := service.WaitRequests(ctx, []string{"request_one"}, owner.OwnerID, false, options); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait after the question expired = %+v, %v; want it to block until the request ends", status, err)
	}
}

func TestAnUnconfirmedSingleAckIsDroppedAfterTheRetention(t *testing.T) {
	owner := WorkerOwner{OwnerID: bundleOwner}
	service, run, request := questionService(t, owner)
	clock := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return clock }
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "Which branch?"}},
		func(worker.QuestionAnswers) error { return nil }, nil)
	options := WaitOptions{}
	first, err := service.WaitRequests(t.Context(), []string{"request_one"}, owner.OwnerID, false, options)
	if err != nil || first.AckID == "" {
		t.Fatalf("single wait = %+v, %v; want an ack ID", first, err)
	}

	// The client never passes it back. A week later the next single wait
	// drops it, so unconfirmed single acks do not pile up.
	clock = clock.Add(confirmedAckRetention + time.Hour)
	later, err := service.WaitRequests(t.Context(), []string{"request_one"}, owner.OwnerID, false, options)
	if err != nil || later.AckID == "" || later.AckID == first.AckID {
		t.Fatalf("single wait a week later = %+v, %v; want a new ack ID", later, err)
	}
	files, err := os.ReadDir(filepath.Join(service.stateDir, bundleDirectory))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != later.AckID+".json" {
		t.Fatalf("bundle directory holds %v, want only %s", files, later.AckID)
	}
}

func TestAQuestionInAnUnconfirmedBundleComesBackWithTheBundle(t *testing.T) {
	owner := WorkerOwner{OwnerID: bundleOwner}
	service, run, request := questionService(t, owner)
	service.now = time.Now
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "Which branch?"}},
		func(worker.QuestionAnswers) error { return nil }, nil)

	first, err := service.WaitAnyBundle(t.Context(), owner.OwnerID, "", 0)
	if err != nil || len(first.Statuses) != 1 || !first.Statuses[0].AwaitingAnswer {
		t.Fatalf("bundle = %+v, %v; want the question", first, err)
	}
	// The receiver exits before the ack: the next wait returns it again.
	again, err := service.WaitAnyBundle(t.Context(), owner.OwnerID, "", 0)
	if err != nil || again.ID != first.ID || !again.Repeat {
		t.Fatalf("next wait = %+v, %v; want the same bundle again", again, err)
	}

	// After the ack the unanswered question is not returned again.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if bundle, err := service.WaitAnyBundle(ctx, owner.OwnerID, first.ID, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait after the ack = %+v, %v; want it to block", bundle, err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if status, err := service.WaitRequests(ctx, []string{"request_one"}, owner.OwnerID, false, WaitOptions{}); err == nil {
		t.Fatalf("single wait after the bundle's ack = %+v", status)
	}
}

func TestSingleWaitAckRemovesQuestionFromAnUnconfirmedBundle(t *testing.T) {
	for _, name := range []string{"live", "after_restart", "ack_after_restart"} {
		t.Run(name, func(t *testing.T) {
			f := newRunFixture(t)
			f.addWorker("questioner", bundleOwner, runLabel)
			f.addWorker("finished", bundleOwner, runLabel)
			f.ask(f.work("questioner", "request_question"))
			f.finishNow("finished", "request_done")

			ids := []string{"request_question"}
			single, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{})
			if err != nil || len(single.Questions) != 1 || single.AckID == "" {
				t.Fatalf("single wait = %+v, %v; want the question and its ack ID", single, err)
			}
			bundle := f.wait(bundleOwner, "")
			requireBundle(t, bundle, false, "request_done", "request_question")

			// Confirm only the single wait. The unanswered question still
			// keeps the request running.
			ack := ""
			if name == "ack_after_restart" {
				f.restartRun()
				ack = single.AckID
			} else {
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				defer cancel()
				if status, err := f.WaitRequests(ctx, ids, bundleOwner, false, WaitOptions{Ack: single.AckID}); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("single wait after its ack = %+v, %v; want it to block", status, err)
				}
			}
			if name == "after_restart" {
				f.restartRun()
			}

			replay := f.wait(bundleOwner, ack)
			requireBundle(t, replay, true, "request_done")
			if replay.ID != bundle.ID {
				t.Fatalf("replayed bundle ID = %q, want %q", replay.ID, bundle.ID)
			}
			if name != "live" {
				// Recovery interrupted the request that had asked the question.
				// Its final result is a separate event and follows the old bundle.
				next := f.wait(bundleOwner, bundle.ID)
				requireBundle(t, next, false, "request_question")
				if next.Statuses[0].AwaitingAnswer || next.Statuses[0].Status != interrupted {
					t.Fatalf("next bundle = %+v, want the interruption without a question event", next.Statuses[0])
				}
			} else {
				f.requireBlocks(bundleOwner, bundle.ID)
			}
		})
	}
}

func TestFailedAlsoStalledAckSaveLeavesFinishedReplyAvailable(t *testing.T) {
	f := newRunFixture(t)
	f.addWorker("finished", bundleOwner, runLabel)
	f.addWorker("silent", bundleOwner, runLabel)
	f.finishNow("finished", "request_done")
	f.stall(f.work("silent", "request_stall"))

	// A file at the bundle directory path blocks ack writes, while request
	// history in the parent directory stays writable.
	path := f.bundleDirectoryPath()
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ids := []string{"request_done", "request_stall"}
	_, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{Stalls: true})
	if err == nil || !strings.Contains(err.Error(), "record delivery bundle") {
		t.Fatalf("wait with an unwritable ack path = %v, want an ack save error", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if status, err := f.Status("request_done"); err != nil || status.Reply != "Reply of request_done" {
		t.Fatalf("stored reply = %q, %v; want the finished reply", status.Reply, err)
	}
	requireBundle(t, f.wait(bundleOwner, ""), false, "request_done", "request_stall")
}

func TestSingleWaitAckRemovesStallFromAnUnconfirmedBundle(t *testing.T) {
	for _, source := range []string{"main_stall", "also_stalled"} {
		for _, timing := range []string{"live", "after_restart", "ack_after_restart"} {
			t.Run(source+"/"+timing, func(t *testing.T) {
				f := newRunFixture(t)
				f.addWorker("finished", bundleOwner, runLabel)
				f.addWorker("silent", bundleOwner, runLabel)
				f.finishNow("finished", "request_done")
				f.stall(f.work("silent", "request_stall"))
				first := f.wait(bundleOwner, "")
				requireBundle(t, first, false, "request_done", "request_stall")

				ids := []string{"request_stall"}
				if source == "also_stalled" {
					f.finishNow("finished", "request_main")
					ids = append(ids, "request_main")
				}
				single, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{Stalls: true})
				if err != nil || single.AckID == "" {
					t.Fatalf("single wait = %+v, %v; want a stall ack", single, err)
				}
				if source == "main_stall" && (single.RequestID != "request_stall" || single.Stalled == nil) {
					t.Fatalf("single wait = %+v, want the main stall", single)
				}
				if source == "also_stalled" && (len(single.AlsoStalled) != 1 || single.AlsoStalled[0].RequestID != "request_stall") {
					t.Fatalf("also_stalled = %+v, want request_stall", single.AlsoStalled)
				}

				var replay DeliveryBundle
				switch timing {
				case "live":
					replay = f.wait(bundleOwner, single.AckID)
				case "after_restart":
					f.wait(bundleOwner, single.AckID)
					f.restartRun()
					replay = f.wait(bundleOwner, "")
				case "ack_after_restart":
					f.restartRun()
					replay = f.wait(bundleOwner, single.AckID)
				}
				requireBundle(t, replay, true, "request_done")
				if replay.ID != first.ID {
					t.Fatalf("replayed bundle ID = %q, want %q", replay.ID, first.ID)
				}
			})
		}
	}
}

func TestSingleWaitAckKeepsAnotherStallEpisodeOfTheSameRequest(t *testing.T) {
	const secondRun = "run-b"
	f := newRunFixture(t)
	f.addWorker("silent", bundleOwner, runLabel)
	request := f.work("silent", "request_stall")
	f.stall(request)
	first := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel}))
	single, err := f.WaitRequests(t.Context(), []string{"request_stall"}, bundleOwner, false, WaitOptions{Stalls: true})
	if err != nil || single.AckID == "" {
		t.Fatalf("single wait = %+v, %v; want a stall ack", single, err)
	}

	f.relabel("silent", secondRun)
	f.stall(request)
	second := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: secondRun}))
	replay := f.wait(bundleOwner, single.AckID)
	requireBundle(t, replay, true, "request_stall")
	if replay.ID != second.BundleID {
		t.Fatalf("ack of the first episode replayed %q, want the later episode in %q", replay.ID, second.BundleID)
	}
	f.requireBlocks(bundleOwner, second.BundleID)
	f.requireBlocks(bundleOwner, first.BundleID)
}

func TestSingleAckCanBeRetriedAfterTrimmingOnlyOneOfTwoBundles(t *testing.T) {
	const secondRun = "run-b"
	f := newRunFixture(t)
	f.addWorker("questioner", bundleOwner, runLabel)
	f.addWorker("finished", bundleOwner, runLabel)
	f.finishNow("finished", "request_done")
	request := f.work("questioner", "request_question")
	f.ask(request)
	first := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel}))
	requireRunBundle(t, first, WokeForQuestion, "request_question", "request_done")
	question1 := first.Entries[0].Questions[0].ID

	f.relabel("questioner", secondRun)
	f.ask(request)
	f.addWorker("finished_second", bundleOwner, secondRun)
	f.finishNow("finished_second", "request_done_second")
	second := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: secondRun}))
	requireRunBundle(t, second, WokeForQuestion, "request_question", "request_done_second")
	question2 := second.Entries[0].Questions[0].ID
	ids := []string{"request_question"}
	single, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{})
	if err != nil || single.AckID == "" || !slices.Equal(questionIDs(single.Questions), []string{question1, question2}) {
		t.Fatalf("single wait = %+v, %v; want both questions and an ack", single, err)
	}

	// Block just the second bundle's rewrite.
	path := filepath.Join(f.bundleDirectoryPath(), second.BundleID+".json")
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := f.WaitAnyBundle(ctx, bundleOwner, single.AckID, 0); err == nil || !strings.Contains(err.Error(), second.BundleID) {
		t.Fatalf("partial confirmation = %v, want a save error for %s", err, second.BundleID)
	}
	requireBundle(t, f.wait(bundleOwner, ""), true, "request_done")

	// Acknowledging the first bundle still confirms its question, even
	// though the failed single ack already removed it from the replay.
	status, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{Ack: first.BundleID})
	if err != nil || !slices.Equal(questionIDs(status.Questions), []string{question2}) {
		t.Errorf("wait after the first bundle's ack sees %v, %v; want only the second question", questionIDs(status.Questions), err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	replay := f.wait(bundleOwner, single.AckID)
	requireBundle(t, replay, true, "request_done_second")
	if replay.ID != second.BundleID {
		t.Fatalf("replayed bundle ID = %q, want %q", replay.ID, second.BundleID)
	}
	f.requireBlocks(bundleOwner, second.BundleID)
}

func TestSingleAckRetiresAQuestionOnlyBundle(t *testing.T) {
	f := newRunFixture(t)
	f.addWorker("questioner", bundleOwner, runLabel)
	f.ask(f.work("questioner", "request_question"))
	first := f.wait(bundleOwner, "")
	requireBundle(t, first, false, "request_question")
	single, err := f.WaitRequests(t.Context(), []string{"request_question"}, bundleOwner, false, WaitOptions{})
	if err != nil || single.AckID == "" {
		t.Fatalf("single wait = %+v, %v; want a question ack", single, err)
	}

	f.requireBlocks(bundleOwner, single.AckID)
	path := filepath.Join(f.bundleDirectoryPath(), first.ID+".json")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("question-only bundle file still exists: stat = %v", err)
	}
	f.requireBlocks(bundleOwner, first.ID)
	f.restartRun()
	// Recovery interrupted the request. Read that separate result by ID.
	if _, err := f.DeliveryStatus("request_question"); err != nil {
		t.Fatal(err)
	}
	f.requireBlocks(bundleOwner, first.ID)
}

func TestRecoveryRetiresAnEmptyBundleWrittenByThePreviousBuild(t *testing.T) {
	f := newBundleFixture(t)
	const id = "bundle_previously_trimmed"
	legacy := deliveryBundle{ID: id, Owner: bundleOwner, Sequence: 1, CreatedAt: f.clock}
	if err := f.writeBundleFile(id+".json", &legacy); err != nil {
		t.Fatal(err)
	}
	f.restart()
	if _, err := os.Stat(filepath.Join(f.bundleDirectoryPath(), id+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty bundle file still exists after recovery: stat = %v", err)
	}
	if _, err := f.WaitAnyBundle(t.Context(), bundleOwner, id, 0); !errors.Is(err, ErrNoOwnedWorkers) {
		t.Fatalf("wait with the retired bundle's ack = %v, want the no-workers error", err)
	}
}

func TestAStallComesBackOnTheNextSingleWaitUntilItsAck(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	f.do(func(req worker.Request) { req.PromptSent() })
	wait := func(ctx context.Context, ack string) (RequestStatus, error) {
		return f.service.WaitRequests(ctx, []string{f.receipt.RequestID}, stallOwner, false, WaitOptions{Stalls: true, Ack: ack})
	}

	first, err := wait(t.Context(), "")
	if err != nil || first.Stalled == nil || first.AckID == "" {
		t.Fatalf("wait = %+v, %v; want the stall with an ack ID", first.Stalled, err)
	}
	again, err := wait(t.Context(), "")
	if err != nil || again.Stalled == nil || again.AckID != first.AckID {
		t.Fatalf("next wait without the ack = %+v (%q), %v; want the same stall", again.Stalled, again.AckID, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*stallLimit)
	defer cancel()
	if status, err := wait(ctx, first.AckID); err == nil {
		t.Fatalf("wait with the ack returned %+v", status.Stalled)
	}
	// The ack confirmed the episode for the owner's bundles too.
	ctx, cancel = context.WithTimeout(t.Context(), 4*stallLimit)
	defer cancel()
	if bundle, err := f.service.WaitAnyBundle(ctx, stallOwner, "", 0); err == nil {
		t.Fatalf("wait --any returned the confirmed stall: %+v", bundle)
	}

	// A new episode is returned again.
	f.do(func(req worker.Request) { req.ObserveEvent() })
	next, err := wait(t.Context(), "")
	if err != nil || next.Stalled == nil || next.AckID == first.AckID {
		t.Fatalf("wait after a new silence = %+v (%q), %v", next.Stalled, next.AckID, err)
	}
	f.end()
}

func TestAStallInABundleComesBackUntilTheBundlesAck(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	f.do(func(req worker.Request) { req.PromptSent() })

	first, err := f.service.WaitAnyBundle(t.Context(), stallOwner, "", 0)
	if err != nil || len(first.Statuses) != 1 || first.Statuses[0].Stalled == nil {
		t.Fatalf("wait --any = %+v, %v; want the stall", first, err)
	}
	again, err := f.service.WaitAnyBundle(t.Context(), stallOwner, "", 0)
	if err != nil || again.ID != first.ID || !again.Repeat {
		t.Fatalf("next wait --any = %+v, %v; want the bundle again", again, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*stallLimit)
	defer cancel()
	if bundle, err := f.service.WaitAnyBundle(ctx, stallOwner, first.ID, 0); err == nil {
		t.Fatalf("wait --any after the ack returned %+v", bundle)
	}
	f.end()
}
