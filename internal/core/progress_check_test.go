package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

const (
	progressWorkerID  = "worker_build"
	progressRequestID = "request_build"
	progressLimit     = 10 * time.Second
)

func progressFixture(t *testing.T) (*runFixture, *workerRun, *requestRun) {
	t.Helper()
	f := newRunFixture(t)
	f.SetStallLimit(progressLimit)
	run := f.addWorker(progressWorkerID, bundleOwner, runLabel)
	request := f.work(progressWorkerID, progressRequestID)
	request.watching = true
	f.restartQuietClockLocked(request)
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if request.progressTimer != nil {
			request.progressTimer.Stop()
		}
		run.active = nil
	})
	f.recordToolUpdate(run, request, runtime.ToolUpdate{
		TurnID: "turn", ItemID: "build", Kind: "exec", Status: toolRunning, Activity: "Running fixture-build",
	}, RequestRevision{})
	return f, run, request
}

func TestToolProgressCheckTracksOutputInsteadOfHeartbeats(t *testing.T) {
	f, run, request := progressFixture(t)
	status := func() RequestStatus {
		t.Helper()
		status, err := f.Status(progressRequestID)
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	output := func(text string) {
		f.recordToolUpdate(run, request, runtime.ToolUpdate{TurnID: "turn", ItemID: "build", Output: &text}, RequestRevision{})
	}
	for _, line := range []string{"building packages", "building packages\nlinking binary", "building packages\nlinking binary\nwriting artifacts"} {
		f.advance(progressLimit / 2)
		output(line)
		if got := status(); got.ProgressCheck != nil || got.Stalled != nil || got.ToolGroups[0].Output != line {
			t.Fatalf("productive build = %+v, want the new output and no inactivity", got)
		}
	}
	lastProgress := f.clock
	before := f.TUISnapshot(TUISnapshotQuery{})
	f.advance(progressLimit / 2)
	f.noteModelEvent(run, request)
	output(status().ToolGroups[0].Output) // A duplicate cumulative update adds no output.
	f.advance(progressLimit / 2)

	got := status()
	if got.ProgressCheck == nil || !got.ProgressCheck.LastProgress.Equal(lastProgress) ||
		!got.ProgressCheck.Since.Equal(f.clock) || got.Stalled != nil || got.AckID != "" || got.AwaitingAnswer {
		t.Fatalf("silent build = %+v, want an inspectable progress check", got)
	}
	delta := f.TUISnapshot(TUISnapshotQuery{Since: before.Revision})
	if delta == nil || delta.Workers[progressWorkerID].ProgressCheck == nil || len(delta.Requests) != 0 {
		t.Fatalf("progress hint without a runtime event = %+v", delta)
	}

	output("building packages\nlinking binary\nwriting artifacts\nnext package")
	update := f.TUISnapshot(TUISnapshotQuery{Since: delta.Revision})
	if update == nil || update.Workers[progressWorkerID].ID == "" || update.Workers[progressWorkerID].ProgressCheck != nil ||
		status().ProgressCheck != nil {
		t.Fatalf("new output did not clear the hint: %+v", update)
	}
	f.advance(progressLimit)
	next := status().ProgressCheck
	if next == nil || next.Episode == got.ProgressCheck.Episode {
		t.Fatalf("second progress check = %+v, first = %+v", next, got.ProgressCheck)
	}
}

func TestProgressCheckTargetedAcksPreserveTheLiveHintAndFenceEpisodes(t *testing.T) {
	f, run, request := progressFixture(t)
	f.advance(progressLimit)
	wait := func(ack string) RequestStatus {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		status, err := f.WaitRequests(ctx, []string{progressRequestID}, bundleOwner, false, WaitOptions{ProgressChecks: true, Ack: ack})
		if err != nil || status.ProgressCheck == nil || status.AckID == "" || status.Stalled != nil {
			t.Fatalf("wait = %+v, %v", status, err)
		}
		return status
	}
	first := wait("")
	if second := wait(""); second.AckID != first.AckID || *second.ProgressCheck != *first.ProgressCheck {
		t.Fatalf("second receiver got a different event: %+v", second)
	}
	if err := f.AckDelivery(otherOwner, false, first.AckID); !errors.Is(err, ErrUnknownAck) {
		t.Fatalf("foreign ack = %v", err)
	}

	f.recordToolUpdate(run, request, runtime.ToolUpdate{TurnID: "turn", ItemID: "build", Delta: "linked\n"}, RequestRevision{})
	assertProgressWaitBlocks(t, f.Service, WaitOptions{ProgressChecks: true})
	f.advance(progressLimit)
	second := wait(first.AckID)
	if second.AckID == first.AckID || second.ProgressCheck.Episode == first.ProgressCheck.Episode {
		t.Fatalf("ack of an old episode did not leave the new one available: %+v", second)
	}
	for range 2 {
		if err := f.AckDelivery(bundleOwner, false, second.AckID); err != nil {
			t.Fatalf("retry ack = %v", err)
		}
	}
	assertProgressWaitBlocks(t, f.Service, WaitOptions{ProgressChecks: true})
	if worker := f.TUISnapshot(TUISnapshotQuery{}).Workers[progressWorkerID]; worker.ProgressCheck == nil ||
		worker.ProgressCheck.Episode != second.ProgressCheck.Episode {
		t.Fatalf("ack cleared the open hint: %+v", worker)
	}
}

func TestProgressCheckRearmsWaitAfterAck(t *testing.T) {
	type outcome struct {
		check *ProgressCheck
		ack   string
		err   error
	}

	for _, mode := range []string{"targeted without stalls", "targeted with longer stall limit", "run"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, run, request := progressFixture(t)
				start := time.Now()
				f.now = func() time.Time { return f.clock.Add(time.Since(start)) }
				backend, _ := f.backendRequest(run, request, run.worker.Repository)
				wait := func(ctx context.Context, ack string) outcome {
					if mode == "run" {
						bundle, err := f.WaitRun(ctx, bundleOwner, false, RunWaitInput{
							RunLabel: runLabel, UntilQuiescent: true, ProgressChecks: true, Ack: ack,
						})
						if bundle.WokeFor == WokeForProgressCheck && len(bundle.Entries) == 1 {
							return outcome{bundle.Entries[0].ProgressCheck, bundle.BundleID, err}
						}
						return outcome{err: err}
					}
					var stall time.Duration
					if mode == "targeted with longer stall limit" {
						stall = time.Hour
					}
					status, err := f.WaitRequests(ctx, []string{progressRequestID}, bundleOwner, false, WaitOptions{
						Stalls: true, Stall: &stall, ProgressChecks: true, Ack: ack,
					})
					return outcome{status.ProgressCheck, status.AckID, err}
				}

				time.Sleep(progressLimit)
				ctx, cancel := context.WithTimeout(t.Context(), 3*progressLimit)
				defer cancel()
				first := wait(ctx, "")
				if first.err != nil || first.check == nil || first.ack == "" {
					t.Fatalf("first progress check = %+v", first)
				}

				result := make(chan outcome, 1)
				go func() { result <- wait(ctx, first.ack) }()
				synctest.Wait()
				f.mu.Lock()
				changed := f.deliveryChanged
				f.mu.Unlock()
				if changed == nil {
					t.Fatal("wait did not block after confirming the first episode")
				}

				time.Sleep(time.Second)
				lastProgress := f.currentTime()
				if mode == "run" {
					backend.ObserveReply("Linking the binary now.")
				} else {
					backend.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "build", Delta: "linking\n"})
				}
				synctest.Wait()
				select {
				case <-changed:
				default:
					t.Fatal("resumed progress did not wake the blocked wait to re-arm its timer")
				}

				time.Sleep(progressLimit - time.Nanosecond)
				synctest.Wait()
				select {
				case early := <-result:
					t.Fatalf("wait returned before the next episode was due: %+v", early)
				default:
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				select {
				case next := <-result:
					if next.err != nil || next.check == nil || next.check.Episode <= first.check.Episode ||
						next.ack == "" || next.ack == first.ack || !next.check.LastProgress.Equal(lastProgress) {
						t.Fatalf("second progress check = %+v, first = %+v", next, first)
					}
				default:
					t.Fatal("the same wait did not return the second episode when it became due")
				}
			})
		})
	}
}

func TestProgressCheckPausesForApprovalAndClearsWhenToolEnds(t *testing.T) {
	f, run, request := progressFixture(t)
	f.advance(progressLimit)
	observer := f.approvalObserver(run, request)
	observer.Pending("approval", runtime.Operation{Kind: "command"}, func(runtime.Decision) error {
		t.Error("the progress clock acted on an approval")
		return nil
	})
	f.advance(progressLimit)
	worker := f.TUISnapshot(TUISnapshotQuery{}).Workers[progressWorkerID]
	if worker.ProgressCheck != nil || worker.Stalled != nil || worker.Status != "awaiting approval" {
		t.Fatalf("worker with pending approval = %+v", worker)
	}
	observer.Resolved("approval")
	assertProgressWaitBlocks(t, f.Service, WaitOptions{ProgressChecks: true})
	f.advance(progressLimit)
	if worker := f.TUISnapshot(TUISnapshotQuery{}).Workers[progressWorkerID]; worker.ProgressCheck == nil || worker.Stalled != nil {
		t.Fatalf("worker after the approval ended = %+v", worker)
	}
	f.recordToolUpdate(run, request, runtime.ToolUpdate{TurnID: "turn", ItemID: "build", Status: "completed"}, RequestRevision{})
	if worker := f.TUISnapshot(TUISnapshotQuery{}).Workers[progressWorkerID]; worker.ProgressCheck != nil {
		t.Fatalf("finished tool still has a progress check: %+v", worker)
	}
}

func TestProgressCheckCanShareAnAckWithAFinishedResult(t *testing.T) {
	f, _, _ := progressFixture(t)
	const finished = "request_finished"
	f.finish(progressWorkerID, finished)
	f.advance(progressLimit)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result, err := f.WaitRequests(ctx, []string{progressRequestID, finished, progressRequestID}, bundleOwner, false, WaitOptions{ProgressChecks: true})
	if err != nil || result.RequestID != finished || result.AckID == "" || len(result.AlsoProgressChecks) != 1 ||
		result.AlsoProgressChecks[0].RequestID != progressRequestID {
		t.Fatalf("combined wait = %+v, %v", result, err)
	}
	if err := f.AckDelivery(bundleOwner, false, result.AckID); err != nil || !f.delivered(finished) {
		t.Fatalf("combined ack = %v, delivered = %v", err, f.delivered(finished))
	}
	assertProgressWaitBlocks(t, f.Service, WaitOptions{ProgressChecks: true})
}

func assertProgressWaitBlocks(t *testing.T, service *Service, options WaitOptions) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if status, err := service.WaitRequests(ctx, []string{progressRequestID}, bundleOwner, false, options); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait = %+v, %v; want it to block", status, err)
	}
}

func TestProgressCheckBundleReplaysResolvedEpisodeAndFencesOlderClient(t *testing.T) {
	f, run, request := progressFixture(t)
	f.advance(progressLimit)
	assertProgressWaitBlocks(t, f.Service, WaitOptions{Stalls: true})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	first, err := f.WaitRun(ctx, bundleOwner, false, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, ProgressChecks: true})
	if err != nil || first.BundleID == "" || first.WokeFor != WokeForProgressCheck || len(first.Entries) != 1 ||
		first.Entries[0].ProgressCheck == nil || first.Quiescent || len(first.Busy) != 1 ||
		!slices.Contains(first.Busy[0].Reasons, busyProgressCheck) {
		t.Fatalf("wait for run = %+v, %v", first, err)
	}
	if _, err := f.WaitAnyBundleForClient(ctx, bundleOwner, "", 0, false); !errors.Is(err, ErrProgressCheckClient) {
		t.Fatalf("old client's replay = %v", err)
	}

	f.recordToolUpdate(run, request, runtime.ToolUpdate{TurnID: "turn", ItemID: "build", Delta: "linking\n"}, RequestRevision{})
	replay, err := f.WaitAnyBundle(ctx, bundleOwner, "", 0)
	if err != nil || replay.ID != first.BundleID || !replay.Repeat || len(replay.Statuses) != 1 ||
		replay.Statuses[0].ProgressCheck == nil || !replay.Statuses[0].ProgressCheck.Resolved {
		t.Fatalf("late replay = %+v, %v, want the same episode marked resolved", replay, err)
	}
	if err := f.AckDelivery(bundleOwner, false, replay.ID); err != nil {
		t.Fatal(err)
	}
	assertProgressWaitBlocks(t, f.Service, WaitOptions{ProgressChecks: true})

	f.advance(progressLimit)
	next, err := f.WaitAnyBundle(ctx, bundleOwner, "", 0)
	if err != nil || next.ID == first.BundleID || len(next.Statuses) != 1 || next.Statuses[0].ProgressCheck == nil ||
		next.Statuses[0].ProgressCheck.Resolved || next.Statuses[0].ProgressCheck.Episode == first.Entries[0].ProgressCheck.Episode {
		t.Fatalf("next bundle = %+v, %v, want the new live episode", next, err)
	}
	targeted, err := f.WaitRequests(ctx, []string{progressRequestID}, bundleOwner, false, WaitOptions{ProgressChecks: true})
	if err != nil || targeted.ProgressCheck == nil || targeted.ProgressCheck.Episode != next.Statuses[0].ProgressCheck.Episode || targeted.AckID == "" {
		t.Fatalf("targeted wait during bundle delivery = %+v, %v", targeted, err)
	}
	if err := f.AckDelivery(bundleOwner, false, targeted.AckID); err != nil {
		t.Fatal(err)
	}
	f.requireBlocks(bundleOwner, "")
	if err := f.AckDelivery(bundleOwner, false, next.ID); err != nil {
		t.Fatalf("bundle ack after targeted ack = %v", err)
	}
}
