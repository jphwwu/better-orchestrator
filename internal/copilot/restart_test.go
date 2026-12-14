package copilot

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// recorded collects what a request records as the worker's sessions.
type recorded struct {
	mu    sync.Mutex
	calls [][2]any
}

func (r *recorded) record(opened string, abandoned []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, [2]any{opened, abandoned})
	return nil
}

func (r *recorded) last(t *testing.T) (string, []string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		t.Fatal("the request recorded no session")
	}
	call := r.calls[len(r.calls)-1]
	return call[0].(string), call[1].([]string)
}

// loads are the session/load calls the fake logged, with the fake processes
// of the home that still ran then.
func (f *fixture) loads() []struct {
	ID      string `json:"load"`
	Running []int  `json:"running"`
} {
	var loads []struct {
		ID      string `json:"load"`
		Running []int  `json:"running"`
	}
	for _, line := range f.rawEntries() {
		var entry struct {
			ID      *string `json:"load"`
			Running []int   `json:"running"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.ID != nil {
			loads = append(loads, struct {
				ID      string `json:"load"`
				Running []int  `json:"running"`
			}{*entry.ID, entry.Running})
		}
	}
	return loads
}

// endedWorker opens a worker, runs one request and ends its process, as a
// service restart or a cancel without an answer leaves it.
func (f *fixture) endedWorker(t *testing.T) (worker.Descriptor, string) {
	t.Helper()
	session, d := f.openWorker(t)
	var seen observed
	if _, _, err := (Backend{}).Run(session, seen.request(f, d, "Earlier task", t.Context())); err != nil {
		t.Fatal(err)
	}
	id := session.(*Session).ID()
	session.Close()
	return d, id
}

// resumeRequest is the request after a restart: the descriptor names the
// stored session to resume.
func (f *fixture) resumeRequest(seen *observed, d worker.Descriptor, id string, sessions *recorded) worker.Request {
	d.ResumeSessionID = id
	req := seen.request(f, d, "Next task.", f.t.Context())
	req.History = "Earlier request: Earlier task\nReply: Earlier answer."
	req.RecordSession = sessions.record
	return req
}

func TestRequestAfterARestartLoadsTheStoredSessionAndSetsItsSettingsAgain(t *testing.T) {
	f := newFixture(t)
	d, id := f.endedWorker(t)
	var seen observed
	var sessions recorded

	session, reply, err := Backend{}.Run(nil, f.resumeRequest(&seen, d, id, &sessions))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if session.(*Session).ID() != id {
		t.Fatalf("session = %s, want the stored %s", session.(*Session).ID(), id)
	}
	if opened, abandoned := sessions.last(t); opened != id || len(abandoned) != 0 {
		t.Fatalf("recorded %s %v, want the stored session", opened, abandoned)
	}
	loads := f.loads()
	if len(loads) != 1 || loads[0].ID != id || len(loads[0].Running) != 0 {
		t.Fatalf("loads = %+v, want one of %s with no earlier process running", loads, id)
	}

	methods := f.methods()
	load := slices.Index(methods, "session/load")
	if load < 0 || slices.Contains(methods[load:], "session/new") {
		t.Fatalf("methods = %v, want session/load and no new session", methods)
	}
	// The sandbox policy is asked first, then model (effort is not requested
	// here), allow_all and mode are set.
	want := append([]string{"session/prompt"}, slices.Repeat([]string{"session/set_config_option"}, 3)...)
	if settings := methods[load+1:]; len(settings) < 4 || !slices.Equal(settings[:4], want) {
		t.Fatalf("after the load = %v, want the policy check and the settings again", settings)
	}
	var values []string
	for _, entry := range f.entries()[len(f.entries())-len(methods[load:]):] {
		var params struct {
			ConfigID string `json:"configId"`
			Value    string `json:"value"`
		}
		if entry.Method == "session/set_config_option" && json.Unmarshal(entry.Params, &params) == nil {
			values = append(values, params.ConfigID+"="+params.Value)
		}
	}
	if len(values) < 3 || values[0] != "model=gpt-6.2-sol" || values[1] != "allow_all=off" || !strings.HasPrefix(values[2], "mode=") {
		t.Fatalf("settings after the load = %v", values)
	}

	prompts := f.prompts()
	if last := prompts[len(prompts)-1]; last != "Next task." {
		t.Fatalf("the first prompt after the load = %q, want no charter or excerpts", last)
	}
	if strings.Contains(reply, copilottest.ReplayedText) || slices.ContainsFunc(seen.tools, func(update runtime.ToolUpdate) bool { return update.ItemID == "replayed-tool" }) {
		t.Fatalf("the replay entered the request: %q, %+v", reply, seen.tools)
	}
}

func TestStoredSessionCopilotNoLongerHasIsDroppedAndTheRequestRunsWithExcerpts(t *testing.T) {
	f := newFixture(t, copilottest.LoadNotFound)
	d, id := f.endedWorker(t)
	var seen observed
	var sessions recorded

	session, _, err := Backend{}.Run(nil, f.resumeRequest(&seen, d, id, &sessions))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	fresh := session.(*Session).ID()
	if opened, abandoned := sessions.last(t); fresh == id || opened != fresh || len(abandoned) != 0 {
		t.Fatalf("recorded %s %v, want only the fresh session %s", opened, abandoned, fresh)
	}
	assertExcerptsAndNote(t, f, &seen)
}

func TestStoredSessionThatCouldNotBeLoadedStaysRecordedForALaterRestart(t *testing.T) {
	f := newFixture(t, copilottest.LoadFails)
	d, id := f.endedWorker(t)
	var seen observed
	var sessions recorded

	session, _, err := Backend{}.Run(nil, f.resumeRequest(&seen, d, id, &sessions))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	fresh := session.(*Session).ID()
	if opened, abandoned := sessions.last(t); opened != id || !slices.Equal(abandoned, []string{fresh}) {
		t.Fatalf("recorded %s %v, want the stored session kept and the fresh one owned", opened, abandoned)
	}
	assertExcerptsAndNote(t, f, &seen)
}

func assertExcerptsAndNote(t *testing.T, f *fixture, seen *observed) {
	t.Helper()
	prompts := f.prompts()
	if last := prompts[len(prompts)-1]; !strings.Contains(last, "Earlier answer.") || !strings.HasSuffix(last, "Next task.") {
		t.Fatalf("the fresh session's prompt has no excerpts: %q", last)
	}
	if !slices.ContainsFunc(seen.tools, func(update runtime.ToolUpdate) bool { return strings.Contains(update.Activity, "could not restore") }) {
		t.Fatalf("the request does not say the session was not restored: %+v", seen.tools)
	}
}

// A cancel Copilot does not answer ends the process; the core then asks the
// next request to resume the session, which loads it in a new process once
// the old one is gone.
func TestCancelWithoutAnAnswerIsFollowedByALoadOfTheSessionInANewProcess(t *testing.T) {
	shortCancelLimit(t)
	f := newFixture(t, copilottest.IgnoreCancel)
	session, d := f.openWorker(t)
	var seen observed
	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)
	if run.session.Reusable() {
		t.Fatal("the process survived a cancel it did not answer")
	}
	id := session.(*Session).ID()

	var next observed
	var sessions recorded
	resumed, _, err := Backend{}.Run(run.session, f.resumeRequest(&next, d, id, &sessions))
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	loads := f.loads()
	if len(loads) != 1 || loads[0].ID != id || len(loads[0].Running) != 0 || len(f.starts()) != 2 {
		t.Fatalf("loads = %+v with %d processes, want one load of %s after the old process ended", loads, len(f.starts()), id)
	}
}

// The process ends on its own between two requests: the next request starts
// a new process, says so and carries the excerpts.
func TestProcessThatEndedBetweenRequestsIsReplacedAndTheRequestSaysSo(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	var seen observed
	if _, _, err := (Backend{}).Run(session, seen.request(f, d, "Earlier task", t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(f.starts()[0].PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-session.(*Session).conn.exited

	var next observed
	req := next.request(f, d, "Next task.", t.Context())
	req.History = "Earlier request: Earlier task\nReply: Earlier answer."
	replaced, _, err := Backend{}.Run(session, req)
	if err != nil {
		t.Fatal(err)
	}
	defer replaced.Close()
	if len(f.starts()) != 2 {
		t.Fatalf("%d processes, want a new one", len(f.starts()))
	}
	if !slices.ContainsFunc(next.tools, func(update runtime.ToolUpdate) bool { return strings.Contains(update.Activity, "process ended") }) {
		t.Fatalf("the request does not say the process was replaced: %+v", next.tools)
	}
	prompts := f.prompts()
	if last := prompts[len(prompts)-1]; !strings.Contains(last, "Earlier answer.") {
		t.Fatalf("the new session's prompt has no excerpts: %q", last)
	}
}
