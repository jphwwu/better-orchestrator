package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestRepeatedRunBundleReportsCurrentStateUntilAcknowledged(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}
	first := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, first, WokeForQuiescent, "request_1")
	requireRunBusy(t, first)

	f.finishNow("worker_1", "request_2")
	f.work("worker_2", "request_3")
	again := f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, first, again)
	busy := RunBusy{WorkerID: "worker_2", WorkerName: "worker_2", RequestID: "request_3", Reasons: []string{"working"}}
	requireRunBusy(t, again, busy)

	input.Ack, input.TimeoutSeconds = first.BundleID, 30
	waiting := f.waitRun(bundleOwner, input)
	f.requireWaiting(waiting)
	f.advance(30 * time.Second)
	next := f.returned(waiting)
	requireRunBundle(t, next, WokeForTimeout, "request_2")
	requireRunBusy(t, next, busy)
	if next.BundleID == first.BundleID || next.Repeat {
		t.Fatalf("wait after confirming %s = %+v, want a new bundle", first.BundleID, next)
	}

	// A late second ack leaves the next bundle available even after the
	// remaining follow-up finishes.
	f.end("worker_2", completed)
	again = f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, next, again)
	requireRunBusy(t, again)
	input.Ack = next.BundleID
	requireRunBundle(t, f.returned(f.waitRun(bundleOwner, input)), WokeForQuiescent, "request_3")
}

func TestRepeatedRunBundleReportsOnlyOpenQuestionsAndStalls(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("questioner", bundleOwner, runLabel)
	silent := f.addWorker("silent", bundleOwner, runLabel)
	f.ask(f.work("questioner", "request_question"))
	stalled := f.work("silent", "request_stall")
	f.stall(stalled)
	// A wait can discover the stall before the service's silence timer.
	f.mu.Lock()
	stalled.stalled = false
	f.mu.Unlock()

	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}
	first := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, first, WokeForQuestion, "request_question", "request_stall")
	if first.Entries[1].Stalled == nil {
		t.Fatalf("stall entry = %+v, want the stall", first.Entries[1])
	}
	question := RunBusy{WorkerID: "questioner", WorkerName: "questioner", RequestID: "request_question", Reasons: []string{"question"}}
	stall := RunBusy{WorkerID: "silent", WorkerName: "silent", RequestID: "request_stall", Reasons: []string{"stalled"}}

	again := f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, first, again)
	requireRunBusy(t, again, question, stall)

	if err := f.AnswerQuestion(first.Entries[0].Questions[0].ID, worker.QuestionAnswers{"text": {"main"}}); err != nil {
		t.Fatal(err)
	}
	f.noteModelEvent(silent, stalled)
	again = f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, first, again)
	question.Reasons, stall.Reasons = []string{"working"}, []string{"working"}
	requireRunBusy(t, again, question, stall)

	f.end("questioner", completed)
	f.end("silent", completed)
	again = f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, first, again)
	requireRunBusy(t, again)
}

func TestRepeatedRunBundleReportsTheCallingWaitsScope(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_a", bundleOwner, runLabel)
	f.addWorker("worker_b", bundleOwner, "run-b")
	f.addWorker("worker_theirs", otherOwner, runLabel)
	f.finishNow("worker_a", "request_a")
	f.work("worker_b", "request_b")
	f.work("worker_theirs", "request_theirs")
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}
	first := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, first, WokeForQuiescent, "request_a")
	again := f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, first, again)
	requireRunBusy(t, again)

	input.RunLabel = ""
	all := f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, first, all)
	requireRunBusy(t, all, RunBusy{WorkerID: "worker_b", WorkerName: "worker_b", RequestID: "request_b", Reasons: []string{"working"}})
}

func TestRepeatedRunBundleAfterRestartUsesLiveStateWithOlderOnDiskMetadata(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	if err := f.writeRecord(f.workers[0].worker, f.requests["request_1"].request); err != nil {
		t.Fatal(err)
	}
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}
	first := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, first, WokeForQuiescent, "request_1")
	path := filepath.Join(f.bundleDirectoryPath(), first.BundleID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var oldBundle map[string]json.RawMessage
	if err := json.Unmarshal(data, &oldBundle); err != nil {
		t.Fatal(err)
	}
	oldBundle["quiescent"] = json.RawMessage(`true`)
	if err := os.WriteFile(path, mustJSON(t, oldBundle), 0600); err != nil {
		t.Fatal(err)
	}

	f.restartRun()
	f.work("worker_1", "request_2")
	again := f.returned(f.waitRun(bundleOwner, input))
	requireSameRunBundle(t, first, again)
	requireRunBusy(t, again, RunBusy{WorkerID: "worker_1", WorkerName: "worker_1", RequestID: "request_2", Reasons: []string{"working"}})

	f.end("worker_1", completed)
	input.Ack = first.BundleID
	requireRunBundle(t, f.returned(f.waitRun(bundleOwner, input)), WokeForQuiescent, "request_2")
}

func requireSameRunBundle(t *testing.T, first, again RunBundle) {
	t.Helper()
	if again.BundleID != first.BundleID || !again.Repeat || again.WokeFor != WokeForRepeat ||
		again.More != first.More || !reflect.DeepEqual(again.Entries, first.Entries) {
		t.Fatalf("repeated bundle = %+v, want the entries and metadata of %+v", again, first)
	}
}

func requireRunBusy(t *testing.T, bundle RunBundle, want ...RunBusy) {
	t.Helper()
	if bundle.Quiescent != (len(want) == 0) || !reflect.DeepEqual(bundle.Busy, want) {
		t.Fatalf("bundle %s woke for %s with quiescent %t and busy %+v, want quiescent %t and busy %+v",
			bundle.BundleID, bundle.WokeFor, bundle.Quiescent, bundle.Busy, len(want) == 0, want)
	}
}
