package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func guideFile(t *testing.T, h *harness, last string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.json")
	plan := fmt.Sprintf(`{"run":"shop","repository":%q,"tasks":[
 {"name":"price","commit":"never","runtime":"codex","task":%q,"ask_approvals":true,"check_commands":["test -f shared.txt"]},
 {"name":"prices","commit":"never","runtime":"codex","task":"Reject synthetic edit","ask_approvals":true,"check_commands":["test -f shared.txt"]},
 {"name":"prices-net","commit":"never","task":%q,%s}]}`, h.repo, pendingQuestionTask, independent, last)
	if err := os.WriteFile(path, []byte(plan), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGuideRefusesWholePlan(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	file := guideFile(t, h, `"runtime":"copilot","project_only":true,"reviewer":{"runtime":"codex"}`)
	cmd := owner.command("guide", file)
	cmd.Stdin = strings.NewReader("start\n")
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "prices-net") || !strings.Contains(string(output), "project_only") || !strings.Contains(string(output), "review") {
		t.Fatalf("incompatible last task: %v %s", err, output)
	}
	if list := cliJSON[core.WorkerList](owner, "list"); len(list.Workers) != 0 {
		t.Fatalf("partial start: %+v", list.Workers)
	}
}

func guideCLI(t *testing.T, h *harness, file, commands string) string {
	t.Helper()
	cmd := h.command("guide", file)
	cmd.Stdin = strings.NewReader(commands)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("guide %q: %v %s", commands, err, output)
	}
	return string(output)
}

func TestGuideStartsAndReplays(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	file := guideFile(t, h, `"runtime":"codex","ask_approvals":true,"check_commands":["test -f shared.txt"]`)
	preview := guideCLI(t, owner, file, "")
	for _, want := range []string{"price", "prices", "prices-net", "worktree", "network", "approvals", "budget", "test -f shared.txt"} {
		if !strings.Contains(preview, want) {
			t.Fatalf("preview lacks %s: %s", want, preview)
		}
	}
	if list := cliJSON[core.WorkerList](owner, "list"); len(list.Workers) != 0 {
		t.Fatal("EOF started workers")
	}
	first := guideCLI(t, owner, file, "start\n")
	if !strings.Contains(first, "What output format?") {
		t.Fatal(first)
	}
	pollUntil(t, func() bool {
		list := cliJSON[core.WorkerList](owner, "list")
		for _, w := range list.Workers {
			if w.Worktree == nil {
				return false
			}
		}
		return len(list.Workers) == 3
	})
	again := guideCLI(t, owner, file, "status price\nstatus prices\nstatus prices-net\n")
	if !strings.Contains(again, "What output format?") || !strings.Contains(again, "Repeated delivery") {
		t.Fatal(again)
	}
	list := cliJSON[core.WorkerList](owner, "list")
	if len(list.Workers) != 3 {
		t.Fatalf("replayed starts: %s", again)
	}
	paths := map[string]bool{}
	for _, w := range list.Workers {
		if w.Worktree == nil || paths[w.Worktree.Path] || !strings.Contains(again, w.ID) {
			t.Fatalf("worktree identity: %+v %s", w, again)
		}
		paths[w.Worktree.Path] = true
	}
}

// Keep stdin open across the TUI visit. Each command consumes only the
// decision shown at the previous prompt, including after a lost response.
func openGuide(t *testing.T, owner *harness, file string) func(string) string {
	t.Helper()
	cmd := owner.command("guide", file)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	lines := bufio.NewScanner(stdout)
	lines.Buffer(nil, 2<<20)
	return func(command string) string {
		t.Helper()
		if command != "" {
			if _, err := fmt.Fprintln(stdin, command); err != nil {
				t.Fatal(err)
			}
		}
		var out strings.Builder
		for lines.Scan() {
			out.WriteString(lines.Text() + "\n")
			if strings.HasPrefix(lines.Text(), "guide>") {
				return out.String()
			}
		}
		t.Fatalf("no prompt after %q: %v %s", command, lines.Err(), out.String())
		return ""
	}
}

func TestGuideJourney(t *testing.T) {
	h := newSessionFixture(t)
	base := commitInitialFile(h)
	owner, other := inCodexThread(h, deliveryOwnerSession), inCodexThread(h, deliveryOtherSession)
	foreign := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--role", "writing", "--commit", "never", "--ask-approvals", "--run", "shop", "--name", "price", "--task", independent, "--check", "test -f shared.txt")
	file := guideFile(t, owner, `"runtime":"codex","ask_approvals":true,"check_commands":["test -f shared.txt"]`)
	first := guideCLI(t, owner, file, "start\n")
	if !strings.Contains(first, "What output format?") || strings.Contains(first, foreign.WorkerID) {
		t.Fatal(first)
	}
	t.Log("CLI guide + start, disconnect before ack")
	pending := map[string]testReceipt{}
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		if w.ID != foreign.WorkerID {
			pending[w.Name] = testReceipt{WorkerID: w.ID, RequestID: w.LatestRequestID}
		}
	}
	a, b, c := pending["price"], pending["prices"], pending["prices-net"]
	waitForDeliveryWorkerReady(owner, c.WorkerID)
	pollUntil(t, func() bool { return len(cliJSON[core.CoordinatorRequest](owner, "status", b.RequestID).Approvals) == 1 })
	if _, err := other.command("answer", a.RequestID, "--text", "malicious").CombinedOutput(); err == nil {
		t.Fatal("foreign answer")
	}
	if _, err := other.command("guide", file).CombinedOutput(); err == nil {
		t.Fatal("foreign namesake acquired run")
	}
	send := openGuide(t, owner, file)
	resumed := send("")
	if !strings.Contains(resumed, "Repeated delivery") || !strings.Contains(resumed, "What output format?") || !strings.Contains(resumed, "prices awaiting approval") || strings.Contains(resumed, foreign.WorkerID) {
		t.Fatal(resumed)
	}
	peer := openGuide(t, owner, file)
	if replay := peer(""); !strings.Contains(replay, "Repeated delivery") {
		t.Fatal(replay)
	}
	if strings.Contains(resumed, `"bundle_id"`) {
		t.Fatal("the guide requires reading a raw bundle")
	}
	questionBundle := guideJSON[core.RunBundle](t, send, "bundle")
	if got := guideJSON[core.RunBundle](t, peer, "bundle"); !got.Repeat || got.BundleID != questionBundle.BundleID ||
		!slices.ContainsFunc(got.Entries, func(entry core.RunEntry) bool { return entry.RequestID == a.RequestID }) {
		t.Fatalf("second reader did not get the original question bundle: %+v", got)
	}
	ackInitial := func(bundle core.RunBundle, expectQuestion bool) {
		t.Helper()
		if bundle.BundleID == "" || bundle.RunLabel != "shop" || bundle.Repeat != expectQuestion || len(bundle.Entries) == 0 {
			t.Fatalf("unexpected initial shop bundle: %+v", bundle)
		}
		for _, entry := range bundle.Entries {
			want, ok := pending[entry.WorkerName]
			if !ok || entry.WorkerID != want.WorkerID || entry.RequestID != want.RequestID ||
				entry.Kind != "" || len(entry.Reviews) != 0 {
				t.Fatalf("unexpected initial delivery: %+v", entry)
			}
			if entry.AwaitingAnswer {
				if !expectQuestion || entry.RequestID != a.RequestID || len(entry.Questions) != 1 {
					t.Fatalf("unexpected question delivery: %+v", entry)
				}
				question := entry.Questions[0]
				if question.ID == "" || question.State != "pending" || len(question.Prompts) != 1 ||
					question.Prompts[0].Question != "What output format?" {
					t.Fatalf("unexpected delivered question: %+v", question)
				}
				expectQuestion = false
				continue
			}
			if entry.Status != "completed" || entry.Check != "passed" {
				t.Fatalf("expected a completed initial request with a passed check: %+v", entry)
			}
			delete(pending, entry.WorkerName)
		}
		if expectQuestion {
			t.Fatalf("missing question in initial bundle: %+v", bundle)
		}
		ackGuideBundle(t, send, bundle.BundleID)
	}
	if got := send("answer price Markdown"); !strings.Contains(got, "Answer sent") {
		t.Fatal(got)
	}
	if got := peer("answer price other"); !strings.Contains(got, "Refused") {
		t.Fatal(got)
	}
	ackInitial(questionBundle, true)
	n := cliJSON[core.CoordinatorRequest](owner, "status", a.RequestID)
	if len(n.Questions) != 1 || !slices.Equal(n.Questions[0].Answers["format"], []string{"Markdown"}) {
		t.Fatalf("answer: %+v", n.Questions)
	}
	t.Log("CLI guide + answer + ack, second receiver refused, no foreign delivery")
	term := openTerminal(h)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	term.expect(ctx, t, "prices awaiting approval")
	term.typeKeys(t, "\x1b[15~")
	term.expect(ctx, t, b.WorkerID)
	term.typeKeys(t, "d")
	term.expect(ctx, t, "Approval denied")
	requireApprovalState(owner, b, "denied")
	t.Log("TUI open + F5 + deny, CLI to TUI to CLI")
	waitForDeliveryWorkerReady(owner, b.WorkerID)
	waitForDeliveryWorkerReady(owner, a.WorkerID)
	// The question bundle may already have confirmed a finished request.
	// Each remaining bundle must account for at least one outstanding result.
	for len(pending) > 0 {
		send("wait")
		ackInitial(guideJSON[core.RunBundle](t, send, "bundle"), false)
	}
	initial := guideJSON[core.CoordinatorRequest](t, send, "status prices-net")
	if initial.WorkerID != c.WorkerID || initial.RequestID != c.RequestID || initial.Status != "completed" ||
		initial.FinishedRevision.Head != base || initial.FinishedRevision.Tree == "" {
		t.Fatalf("expected the initial prices-net result on %s: %+v", base, initial)
	}
	const followTask = "Revised shipping rule"
	final := send("follow prices-net " + followTask)
	if strings.Count(final, "check verified") != 3 || !strings.Contains(final, "Noted") || !strings.Contains(final, "Costs") || !strings.Contains(final, "not requested") || strings.Contains(final, foreign.WorkerID) {
		t.Fatal(final)
	}
	follow := guideFollowStatus(t, send, initial, followTask)
	if follow.Revision != initial.FinishedRevision || follow.FinishedRevision != initial.FinishedRevision {
		t.Fatalf("prices-net follow-up %s did not recheck the initial revision: start %+v, finish %+v, want %+v",
			follow.RequestID, follow.Revision, follow.FinishedRevision, initial.FinishedRevision)
	}
	verifyAndAckGuideFollow(t, send, "shop", follow, base, final)
	t.Log("CLI follow + ack with three fresh inspections")
	if got := peer("follow prices-net " + followTask); !strings.Contains(got, "Refused") {
		t.Fatal(got)
	}
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		want := 1
		if w.ID == c.WorkerID {
			want = 2
		}
		if len(w.RequestIDs) != want {
			t.Fatalf("wrong submission count: %+v", w)
		}
	}
}

func TestGuideJointSelectionAndRestart(t *testing.T) {
	gateDir := t.TempDir()
	t.Setenv(guideJointGatesEnv, gateDir)
	h := newSessionFixtureWithHandler(t, nil)
	release := newGuideJointGates(t, gateDir)
	base := commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	file := filepath.Join(t.TempDir(), "joint.json")
	plan := fmt.Sprintf(`{"run":"pair","repository":%q,"tasks":[
 {"name":"alpha","task":%q,"runtime":"codex","check_commands":["test -f shared.txt"],"reviewer":{"runtime":"codex"}},
 {"name":"other","task":%q,"runtime":"codex"},
 {"name":"beta","task":%q,"runtime":"codex","required_cases":[{"version":"one","input":"yes","command":"echo","expected":"yes"}]}],
 "joint":{"writers":["alpha","beta"],"reviewer":{"runtime":"codex"}}}`, h.repo, guideAlphaFirst, guideOtherFirst, guideBetaFirst)
	writeTestFile(t, file, plan)
	release(guideOtherFirst)
	first := guideCLI(t, owner, file, "start\n")
	if !strings.Contains(first, "Joint alpha + beta") {
		t.Fatal(first)
	}
	// Record every initial request before any follow-up can change the latest ID.
	workers := map[string]core.Worker{}
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		workers[w.Name] = w
	}
	send := openGuide(t, owner, file)
	if got := send(""); !strings.Contains(got, "Repeated delivery") || !strings.Contains(got, "no check configured") {
		t.Fatal(got)
	}
	initial := func(name string) (core.CoordinatorRequest, core.RunBundle) {
		t.Helper()
		w := workers[name]
		status := guideJSON[core.CoordinatorRequest](t, send, "status "+name)
		if w.ID == "" || !slices.Equal(w.RequestIDs, []string{status.RequestID}) || w.LatestRequestID != status.RequestID ||
			status.WorkerID != w.ID || status.Status != "completed" || status.Worktree == nil || status.FinishedRevision.Head != base ||
			status.FinishedRevision.Tree == "" || status.FinishedRevision != status.Revision {
			t.Fatalf("initial %s request %s did not finish on %s: %+v", name, w.LatestRequestID, base, status)
		}
		bundle := guideBundle(t, send, "pair")
		entry := bundle.Entries[0]
		if entry.RequestID != status.RequestID || entry.WorkerID != w.ID || entry.WorkerName != name || entry.Kind != "" ||
			len(entry.Reviews) != 0 {
			t.Fatalf("initial %s delivery does not match request %s: %+v", name, status.RequestID, entry)
		}
		return status, bundle
	}
	otherFirst, otherBundle := initial("other")
	ackGuideBundle(t, send, otherBundle.BundleID)
	release(guideAlphaFirst)
	send("wait")
	alphaFirst, alphaBundle := initial("alpha")
	ackGuideBundle(t, send, alphaBundle.BundleID)
	release(guideBetaFirst)
	send("wait")
	betaFirst, betaBundle := initial("beta")
	if betaBundle.Repeat || betaBundle.Entries[0].Check != "passed" {
		t.Fatalf("expected a fresh beta bundle with its initial passed check: %+v", betaBundle)
	}

	heads := map[string]string{}
	for _, writer := range []core.CoordinatorRequest{alphaFirst, betaFirst} {
		name, path := writer.Name, writer.Worktree.Path
		writeTestFile(t, filepath.Join(path, name), "fixture change\n")
		gitInCheckout(h, path, "add", name)
		gitInCheckout(h, path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Implement "+name)
		heads[name] = gitInCheckout(h, path, "rev-parse", "HEAD")
		if heads[name] == writer.FinishedRevision.Head {
			t.Fatalf("%s still on its initial revision %s", name, heads[name])
		}
	}

	// The first wait inside follow returns beta's unconfirmed initial result.
	// Hold alpha's new turn until the exact bundle has been read and confirmed.
	partial := send("follow alpha " + guideAlphaFollow)
	repeated := guideBundle(t, send, "pair")
	if !strings.Contains(partial, "Repeated delivery") || !strings.Contains(partial, "check stale") ||
		!repeated.Repeat || repeated.BundleID != betaBundle.BundleID ||
		repeated.Entries[0].RequestID != betaFirst.RequestID || repeated.Entries[0].WorkerID != betaFirst.WorkerID ||
		repeated.Entries[0].Check != "passed" {
		t.Fatalf("alpha follow did not replay the unconfirmed beta result: %s\n%+v", partial, repeated)
	}
	alpha := guideFollowStatus(t, send, alphaFirst, guideAlphaFollow)
	pollUntil(t, func() bool {
		status := cliJSON[core.CoordinatorRequest](owner, "status", alpha.RequestID)
		if core.RequestFinished(status.Status) || status.Revision.Head != "" && status.Revision.Head != heads["alpha"] {
			t.Fatalf("expected alpha working on %s before beta's ack: %+v", heads["alpha"], status)
		}
		return status.Status == "working" && status.Revision.Head == heads["alpha"]
	})
	ackGuideBundle(t, send, repeated.BundleID)
	release(guideAlphaFollow)
	alphaResult := send("wait")
	verifyAndAckGuideFollow(t, send, "pair", alpha, heads["alpha"], alphaResult)

	betaResult := send("follow beta " + readPathReviewWriterTask)
	beta := guideFollowStatus(t, send, betaFirst, readPathReviewWriterTask)
	verifyAndAckGuideFollow(t, send, "pair", beta, heads["beta"], betaResult)

	if got := send("review alpha"); !strings.Contains(got, "review clean") {
		t.Fatal(got)
	}
	reviewBundle := guideBundle(t, send, "pair")
	reviewDelivery := reviewBundle.Entries[0]
	reviewed := guideJSON[core.RequestChanges](t, send, "diff alpha")
	if reviewBundle.Repeat || reviewed.RequestID != alpha.RequestID || !reviewed.Acceptance.Ready || reviewed.Review == nil ||
		reviewed.Review.ReviewerRequestID != reviewDelivery.RequestID || reviewed.Review.ReviewerWorkerID != reviewDelivery.WorkerID ||
		reviewDelivery.UpdateOf != alpha.RequestID || reviewDelivery.Kind != "review" {
		t.Fatalf("review delivery does not match alpha follow-up %s: %+v, evidence %+v", alpha.RequestID, reviewDelivery, reviewed)
	}
	ackGuideBundle(t, send, reviewBundle.BundleID)
	refs := gitInCheckout(h, h.repo, "show-ref")
	start := send("joint")
	if !strings.Contains(start, "Joint alpha + beta") || strings.Contains(start, "Refused") {
		t.Fatal(start)
	}
	if got := send("wait"); !strings.Contains(got, "review clean") {
		t.Fatal(got)
	}
	// The service can report an idle worker while it is still settling
	// processes from before the crash. Wait for the selected evidence, not
	// just the worker's activity, as a joint check requires both.
	h.crash()
	h.startService()
	for _, id := range []string{alpha.RequestID, beta.RequestID} {
		pollUntil(t, func() bool { return cliJSON[core.RequestChanges](owner, "changes", id).Acceptance.Ready })
	}
	resumed := guideCLI(t, owner, file, "joint-status\n")
	if !strings.Contains(resumed, "Joint alpha + beta: ready for a manual decision") || gitInCheckout(h, h.repo, "show-ref") != refs {
		t.Fatal(resumed)
	}
	// A new individual review changes the combined scope without changing
	// the writer request. The original submission must never spend again.
	reviewer := cliJSON[testReceipt](owner, "review", alpha.RequestID, "--reviewer-runtime", "codex")
	pollUntil(t, func() bool {
		change := cliJSON[core.RequestChanges](owner, "changes", alpha.RequestID)
		return change.Acceptance.Ready && change.Review != nil && change.Review.ReviewerRequestID == reviewer.RequestID
	})
	assertReviewCount := func(want int) []core.Worker {
		t.Helper()
		list := cliJSON[core.WorkerList](owner, "list")
		if len(list.RunCostReports) != 1 {
			t.Fatal("missing run costs")
		}
		for _, costs := range list.RunCostReports {
			if got := costs.ByStep["review"].Parts; got != want {
				t.Fatalf("review starts %d, want %d", got, want)
			}
		}
		return list.Workers
	}
	stale := guideCLI(t, owner, file, "joint-status\njoint\njoint-status refreshed\n")
	if strings.Count(stale, "different submission") != 2 || strings.Contains(stale, "ready for a manual decision") {
		t.Fatalf("stale review reused: %s", stale)
	}
	beforeRenewal := assertReviewCount(3)
	renewed := guideCLI(t, owner, file, "joint-new refreshed\n")
	if !strings.Contains(stale, "joint-new NAME") || !strings.Contains(renewed, "Joint alpha + beta: pending") || strings.Contains(renewed, "Refused") {
		t.Fatalf("no deliberate fresh submission: %s", renewed)
	}
	// The first joint bundle is still unconfirmed. Reopening the guide can
	// replay it immediately, even while the named reviewer is still working.
	var refreshed string
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		if !slices.ContainsFunc(beforeRenewal, func(prior core.Worker) bool { return prior.ID == w.ID }) {
			if refreshed != "" || w.ReviewOf == "" || w.LatestRequestID == "" {
				t.Fatalf("expected one new reviewer for the named submission: %+v", w)
			}
			refreshed = w.LatestRequestID
		}
	}
	if refreshed == "" {
		t.Fatal("missing reviewer for the named submission")
	}
	pollUntil(t, func() bool {
		result := cliJSON[core.CoordinatorRequest](owner, "status", refreshed)
		if !core.RequestFinished(result.Status) {
			return false
		}
		if result.Status != "completed" || result.Review == nil || result.Review.Status != "clean" {
			t.Fatalf("named reviewer %s did not finish cleanly: %+v", refreshed, result)
		}
		return true
	})
	replay := guideCLI(t, owner, file, "joint-new refreshed\njoint-status refreshed\n")
	if !strings.Contains(replay, "Joint alpha + beta: ready for a manual decision") || strings.Contains(replay, "Refused") || gitInCheckout(h, h.repo, "show-ref") != refs {
		t.Fatalf("named submission did not replay: %s", replay)
	}
	assertReviewCount(4)
	wantRequests := map[string][]string{
		alpha.WorkerID:      {alphaFirst.RequestID, alpha.RequestID},
		beta.WorkerID:       {betaFirst.RequestID, beta.RequestID},
		otherFirst.WorkerID: {otherFirst.RequestID},
	}
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		if want, ok := wantRequests[w.ID]; ok {
			if !slices.Equal(w.RequestIDs, want) || w.LatestRequestID != want[len(want)-1] {
				t.Fatalf("%s requests = %v (latest %s), want %v", w.Name, w.RequestIDs, w.LatestRequestID, want)
			}
			delete(wantRequests, w.ID)
		}
	}
	if len(wantRequests) != 0 {
		t.Fatalf("missing writers: %v", wantRequests)
	}
}

func guideJSON[T any](t *testing.T, send func(string) string, command string) T {
	t.Helper()
	output := send(command)
	data, _, _ := strings.Cut(output, "\nguide>")
	var result T
	if err := json.Unmarshal([]byte(data), &result); err != nil {
		t.Fatalf("decode guide %q: %v\n%s", command, err, output)
	}
	return result
}

func guideBundle(t *testing.T, send func(string) string, run string) core.RunBundle {
	t.Helper()
	bundle := guideJSON[core.RunBundle](t, send, "bundle")
	if bundle.BundleID == "" || bundle.RunLabel != run || bundle.More || len(bundle.Entries) != 1 ||
		bundle.Entries[0].Status != "completed" {
		t.Fatalf("expected a single completed request in the %s bundle: %+v", run, bundle)
	}
	return bundle
}

func ackGuideBundle(t *testing.T, send func(string) string, id string) {
	t.Helper()
	// The guide sends the ID of its displayed bundle when the user types ack.
	if got := send("ack"); !strings.Contains(got, "Receipt confirmed") {
		t.Fatalf("acknowledge displayed bundle %s: %s", id, got)
	}
}

func guideFollowStatus(t *testing.T, send func(string) string, first core.CoordinatorRequest, task string) core.CoordinatorRequest {
	t.Helper()
	follow := guideJSON[core.CoordinatorRequest](t, send, "status "+first.Name)
	if follow.WorkerID != first.WorkerID || follow.RequestID == "" || follow.RequestID == first.RequestID ||
		follow.Sequence != first.Sequence+1 || follow.Task != task {
		t.Fatalf("expected the next request for %s after %s: %+v", first.Name, first.RequestID, follow)
	}
	return follow
}

func verifyAndAckGuideFollow(t *testing.T, send func(string) string, run string, follow core.CoordinatorRequest, head, output string) {
	t.Helper()
	bundle := guideBundle(t, send, run)
	entry := bundle.Entries[0]
	if bundle.Repeat || entry.RequestID != follow.RequestID || entry.WorkerID != follow.WorkerID ||
		entry.WorkerName != follow.Name || entry.Kind != "" || len(entry.Reviews) != 0 || entry.Check != "passed" {
		t.Fatalf("expected the completed %s follow-up %s: %s\n%+v", follow.Name, follow.RequestID, output, bundle)
	}
	change := guideJSON[core.RequestChanges](t, send, "diff "+follow.Name)
	if !strings.Contains(output, "check verified") || change.WorkerID != follow.WorkerID || change.RequestID != follow.RequestID ||
		change.RequestStatus != "completed" || change.FinishedRevision.Head != head || change.FinishedRevision.Tree == "" ||
		change.FinishedRevision != change.Worktree.Revision || change.Check == nil || change.Check.Status != "passed" ||
		change.Check.Revision != change.FinishedRevision || change.Acceptance.CheckMatch != "verified" {
		t.Fatalf("expected a verified check on %s follow-up %s at %s: %s\n%+v", follow.Name, follow.RequestID, head, output, change)
	}
	ackGuideBundle(t, send, bundle.BundleID)
}

func TestGuideRejectsConflictingInstructions(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	for _, last := range []string{
		`"runtime":"codex","project_only":true,"Project_Only":false`,
		`"runtime":"codex","check_commands":["test -f required"],"check_commands":[]`,
		`"runtime":"codex","profile":"private"`,
		`"runtime":"codex","model":"astra"`,
		`"runtime":"codex","max_credits":40`,
	} {
		file := guideFile(t, owner, last)
		if out, err := owner.command("guide", file).CombinedOutput(); err == nil {
			t.Fatalf("accepted conflicting instructions %q: %s", last, out)
		}
	}
	if list := cliJSON[core.WorkerList](owner, "list"); len(list.Workers) != 0 {
		t.Fatal("unexpected admission")
	}
}
