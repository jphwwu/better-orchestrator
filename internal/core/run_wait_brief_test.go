package core

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestBriefRunWaitIncludesNineWorkersWithLongRepliesAndFailures(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	ids := addBriefRunResults(f, 9, strings.Repeat("界", 2200), "make test")
	bundle := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: true}))
	requireRunBundle(t, bundle, WokeForQuiescent, ids...)
	if bundle.More {
		t.Fatal("brief bundle has more results after the nine workers")
	}
	for _, entry := range bundle.Entries {
		if entry.StepSummary == nil || len(entry.StepSummary.Failures) != 3 {
			t.Fatalf("entry %s = %+v, want three failures in the service response", entry.RequestID, entry.StepSummary)
		}
	}
}

func addBriefRunResults(f *runFixture, count int, reply, command string) []string {
	var ids []string
	for i := range count {
		workerID, requestID := fmt.Sprintf("worker_%03d", i), fmt.Sprintf("request_%03d", i)
		f.addWorker(workerID, bundleOwner, runLabel)
		f.finishNow(workerID, requestID)
		f.mu.Lock()
		request := &f.requests[requestID].request
		request.Reply = reply
		for range 3 {
			request.ToolGroups = append(request.ToolGroups, ToolGroup{
				Kind: "exec", Call: command, Status: failed, Output: "error: " + command,
			})
		}
		f.mu.Unlock()
		ids = append(ids, requestID)
	}
	return ids
}

func TestBriefRunLineLimitsUnicodeFieldsAndKeepsMarkers(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("界", 201)
	short := strings.Repeat("界", 199) + "…"
	bundle := RunBundle{Entries: []RunEntry{{
		WorkerName: long + "\nsecond line", RequestID: "req", Status: "failed",
		Error: long + "\nsecond line", Reply: long + "\nsecond line", AwaitingAnswer: true,
		Stalled: &Stall{Seconds: 30}, Check: "failed", Review: &RunReview{Status: "findings"}, Incomplete: true,
	}}}
	want := short + " req failed | steps: unavailable | cost: not reported | question pending | stalled (30s silent) | check: failed | review: findings | incomplete | error: " + short + " | " + short
	if got := bundle.BriefLines()[0]; got != want {
		t.Fatalf("brief line = %q, want %q", got, want)
	}
}

func TestBriefRunWaitShortensFieldsBeforeSendingThem(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	long := strings.Repeat("界", 201)
	short := strings.Repeat("界", 199) + "…"
	w := f.addWorker("worker_1", bundleOwner, runLabel)
	w.worker.Name = long + "\nsecond line"
	f.finishNow("worker_1", "request_1")
	request := &f.requests["request_1"].request
	request.Status, request.Error, request.Reply = failed, long+"\u2028second line", "A short first line\nA second line"
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: true}

	brief := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, brief, WokeForFailure, "request_1")
	entry := brief.Entries[0]
	if entry.WorkerName != short || entry.Error != short || entry.Reply != "A short first line" || !entry.ReplyTruncated {
		t.Errorf("brief fields = %q, %q, %q (truncated %t)", entry.WorkerName, entry.Error, entry.Reply, entry.ReplyTruncated)
	}
	input.Brief = false
	full := f.returned(f.waitRun(bundleOwner, input))
	if full.Entries[0].Reply != request.Reply || full.Entries[0].ReplyTruncated {
		t.Errorf("full repeat lost reply text: %+v", full.Entries[0])
	}
}

func TestBriefRunFullRepeatFitsWithoutChangingStoredEntries(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, command string
		omitFailures  bool
	}{
		{name: "reply excerpts alone", command: "make test"},
		{name: "failure details too", command: strings.Repeat("<", 300), omitFailures: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRunFixture(t)
			ids := addBriefRunResults(f, 9, strings.Repeat("界", 2200), test.command)
			input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: true}
			first := f.returned(f.waitRun(bundleOwner, input))
			requireRunBundle(t, first, WokeForQuiescent, ids...)

			f.restartRun()
			input.Brief = false
			full := f.returned(f.waitRun(bundleOwner, input))
			requireRunBundle(t, full, WokeForRepeat, ids...)
			if full.BundleID != first.BundleID || !full.Repeat || full.More {
				t.Fatalf("full repeat = %s, repeat %t, more %t, want %s repeated without more",
					full.BundleID, full.Repeat, full.More, first.BundleID)
			}
			size := 0
			sawOmittedFailures := false
			excerptLength := utf8.RuneCountInString(full.Entries[0].Reply)
			for _, entry := range full.Entries {
				size += len(mustJSON(t, entry))
				length := utf8.RuneCountInString(entry.Reply)
				if !entry.ReplyTruncated || length != excerptLength || length >= runReplyExcerpt || !test.omitFailures && length == 0 {
					t.Errorf("entry %s has a %d-character excerpt (truncated %t), want the same shortened excerpt for every worker", entry.RequestID, length, entry.ReplyTruncated)
				}
				if entry.StepSummary == nil || entry.StepSummary.Failed != 3 || entry.StepSummary.OrdinaryFailures != 3 ||
					len(entry.StepSummary.Failures)+entry.StepSummary.FailuresOmitted != 3 {
					t.Fatalf("entry %s lost failure counts: %+v", entry.RequestID, entry.StepSummary)
				}
				sawOmittedFailures = sawOmittedFailures || entry.StepSummary.FailuresOmitted > 0
				if test.omitFailures && entry.Reply != "" {
					t.Errorf("entry %s still carries a reply although failure details had to be omitted", entry.RequestID)
				}
			}
			if size > RunBundleBudget || sawOmittedFailures != test.omitFailures {
				t.Errorf("full repeat: %d bytes, failures omitted %t (want %t)", size, sawOmittedFailures, test.omitFailures)
			}

			input.Brief = true
			brief := f.returned(f.waitRun(bundleOwner, input))
			requireSameRunBundle(t, first, brief)
			if !slices.Equal(first.BriefLines(), brief.BriefLines()) {
				t.Fatal("the full repeat changed the stored brief lines")
			}
		})
	}
}

func TestBriefRunWaitReturnsRemainingLinesAfterAck(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	ids := addBriefRunResults(f, 16, strings.Repeat("<", 2200), "make test")
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: true}
	first := f.returned(f.waitRun(bundleOwner, input))
	if !first.More || len(first.Entries) < 10 {
		t.Fatalf("first brief bundle = %v, more %t, want at least ten entries with leftovers", entryIDs(first), first.More)
	}
	input.Ack = first.BundleID
	next := f.returned(f.waitRun(bundleOwner, input))
	if next.More || len(next.Entries) == 0 || !slices.Equal(append(entryIDs(first), entryIDs(next)...), ids) {
		t.Fatalf("bundles returned %v, then %v, more %t, want %v", entryIDs(first), entryIDs(next), next.More, ids)
	}
	size := 0
	for _, line := range first.BriefLines() {
		size += len(mustJSON(t, line))
	}
	if size > RunBundleBudget || size+len(mustJSON(t, next.BriefLines()[0])) <= RunBundleBudget {
		t.Fatalf("first bundle takes %d bytes and should fill the budget of %d", size, RunBundleBudget)
	}
}

func TestBriefRunWaitLetsOneOversizedFullEntryThrough(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	ids := addBriefRunResults(f, 2, "short reply", "make test")
	f.workers[0].worker.Name = strings.Repeat("a", RunBundleBudget)
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: true}
	first := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, first, WokeForQuiescent, ids[0])
	if !first.More {
		t.Fatal("an oversized full entry should go alone")
	}
	input.Ack = first.BundleID
	requireRunBundle(t, f.returned(f.waitRun(bundleOwner, input)), WokeForQuiescent, ids[1])
}

func TestFullRunWaitStillSplitsAndRepeatsWithSameEntriesInBrief(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	ids := addBriefRunResults(f, 9, strings.Repeat("界", 2200), "make test")
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}
	full := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, full, WokeForQuiescent, ids[:2]...)
	if !full.More {
		t.Fatal("full wait must leave more results")
	}

	input.Brief = true
	brief := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, brief, WokeForRepeat, ids[:2]...)
	if !brief.Repeat || brief.BundleID != full.BundleID || !brief.More || !slices.Equal(brief.BriefLines(), full.BriefLines()) {
		t.Fatal("brief repeat changed the bundle membership or its brief lines")
	}
}

func TestBriefRunAckConfirmsQuestionButWorkerStaysBusy(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("questioner", bundleOwner, runLabel)
	f.ask(f.work("questioner", "request_question"))
	input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: true}
	first := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, first, WokeForQuestion, "request_question")
	if !strings.Contains(first.BriefLines()[0], "question pending") {
		t.Fatal("missing question marker in brief line")
	}

	input.Brief = false
	full := f.returned(f.waitRun(bundleOwner, input))
	if full.BundleID != first.BundleID || !reflect.DeepEqual(full.Entries[0].Questions, first.Entries[0].Questions) {
		t.Fatal("full repeat lost the question")
	}

	input.Brief, input.Ack, input.TimeoutSeconds = true, first.BundleID, 30
	waiting := f.waitRun(bundleOwner, input)
	f.requireWaiting(waiting)
	f.advance(30 * time.Second)
	next := f.returned(waiting)
	requireRunBundle(t, next, WokeForTimeout)
	requireRunBusy(t, next, RunBusy{WorkerID: "questioner", WorkerName: "questioner", RequestID: "request_question", Reasons: []string{"question"}})
}

func TestRunWaitShowsWriterWorktreeOutcomeAndWIPCommit(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel).worker.Role = writing
	f.work("worker_1", "request_1")
	f.end("worker_1", failed)
	request := &f.requests["request_1"].request
	if err := json.Unmarshal([]byte(`{"commits":0,"uncommitted":false,"wip_commit":"0123456789abcdef"}`), request); err != nil {
		t.Fatal(err)
	}
	request.FinishedRevision = RequestRevision{Head: request.WIPCommit, Tree: "saved-tree"}
	request.CleanTree = request.FinishedRevision.Tree
	full := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))
	requireRunBundle(t, full, WokeForFailure, "request_1")
	assertWorktreeOutcome(t, full.Entries[0], "0", "false", "")
	if data, err := json.Marshal(full.Entries[0]); err != nil || !strings.Contains(string(data), `"wip_commit":"0123456789abcdef"`) {
		t.Errorf("run entry = %s (%v), want a WIP commit", data, err)
	}

	brief := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: true}))
	for _, want := range []string{"commits: 0", "uncommitted: false", "WIP commit 0123456789ab"} {
		if line := brief.BriefLines()[0]; !strings.Contains(line, want) {
			t.Errorf("brief run line = %q, want %q", line, want)
		}
	}
}
