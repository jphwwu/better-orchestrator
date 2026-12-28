package integration

import (
	"bufio"
	"context"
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
	commitInitialFile(h)
	owner, other := inCodexThread(h, deliveryOwnerSession), inCodexThread(h, deliveryOtherSession)
	foreign := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--role", "writing", "--commit", "never", "--ask-approvals", "--run", "shop", "--name", "price", "--task", independent, "--check", "test -f shared.txt")
	file := guideFile(t, owner, `"runtime":"codex","ask_approvals":true,"check_commands":["test -f shared.txt"]`)
	first := guideCLI(t, owner, file, "start\n")
	if !strings.Contains(first, "What output format?") || strings.Contains(first, foreign.WorkerID) {
		t.Fatal(first)
	}
	t.Log("CLI guide + start, disconnect before ack")
	workers := map[string]testReceipt{}
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		if w.ID != foreign.WorkerID {
			workers[w.Name] = testReceipt{WorkerID: w.ID, RequestID: w.LatestRequestID}
		}
	}
	a, b, c := workers["price"], workers["prices"], workers["prices-net"]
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
	if got := peer("bundle"); !strings.Contains(got, `"repeat":true`) || !strings.Contains(got, a.RequestID) {
		t.Fatalf("missing original bundle: %s", got)
	}
	if got := send("answer price Markdown"); !strings.Contains(got, "Answer sent") {
		t.Fatal(got)
	}
	if got := peer("answer price other"); !strings.Contains(got, "Refused") {
		t.Fatal(got)
	}
	if got := send("ack"); !strings.Contains(got, "Receipt confirmed") {
		t.Fatal(got)
	}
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
	final := send("follow prices-net Revised shipping rule")
	if strings.Count(final, "check verified") != 3 || !strings.Contains(final, "Noted") || !strings.Contains(final, "Costs") || !strings.Contains(final, "not requested") || strings.Contains(final, foreign.WorkerID) {
		t.Fatal(final)
	}
	if got := send("ack"); !strings.Contains(got, "Receipt confirmed") {
		t.Fatal(got)
	}
	t.Log("CLI follow + ack with three fresh inspections")
	if got := peer("follow prices-net Revised shipping rule"); !strings.Contains(got, "Refused") {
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
	h := newSessionFixture(t)
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	file := filepath.Join(t.TempDir(), "joint.json")
	plan := fmt.Sprintf(`{"run":"pair","repository":%q,"tasks":[
 {"name":"alpha","task":%q,"runtime":"codex","check_commands":["test -f shared.txt"],"reviewer":{"runtime":"codex"}},
 {"name":"other","task":%q,"runtime":"codex"},
 {"name":"beta","task":%q,"runtime":"codex","required_cases":[{"version":"one","input":"yes","command":"echo","expected":"yes"}]}],
 "joint":{"writers":["alpha","beta"],"reviewer":{"runtime":"codex"}}}`, h.repo, independent, independent, independent)
	writeTestFile(t, file, plan)
	first := guideCLI(t, owner, file, "start\n")
	if !strings.Contains(first, "Joint alpha + beta") {
		t.Fatal(first)
	}
	// The first delivery can arrive while other writers are still queued.
	// Inspect all three results before changing either selected checkout.
	workers := map[string]core.Worker{}
	pollUntil(t, func() bool {
		clear(workers)
		for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
			workers[w.Name] = w
		}
		return workers["alpha"].Status == "ready" && workers["other"].Status == "ready" && workers["beta"].Status == "ready"
	})
	send := openGuide(t, owner, file)
	if got := send(""); !strings.Contains(got, "no check configured") {
		t.Fatal(got)
	}
	for _, name := range []string{"alpha", "beta"} {
		w := workers[name]
		if w.Worktree == nil {
			t.Fatalf("missing worktree %s: %s", name, first)
		}
		writeTestFile(t, filepath.Join(w.Worktree.Path, name), "fixture change\n")
		gitInCheckout(h, w.Worktree.Path, "add", name)
		gitInCheckout(h, w.Worktree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Implement "+name)
	}
	send("ack")
	for _, name := range []string{"alpha", "beta"} {
		got := send("follow " + name + " " + readPathReviewWriterTask)
		if !strings.Contains(got, "check verified") {
			t.Fatal(got)
		}
		send("ack")
	}
	if got := send("review alpha"); !strings.Contains(got, "review clean") {
		t.Fatal(got)
	}
	send("ack")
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
	var selected []string
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		if w.ID == workers["alpha"].ID || w.ID == workers["beta"].ID {
			selected = append(selected, w.LatestRequestID)
		}
	}
	if len(selected) != 2 {
		t.Fatalf("missing selected writers: %v", selected)
	}
	h.crash()
	h.startService()
	for _, id := range selected {
		pollUntil(t, func() bool { return cliJSON[core.RequestChanges](owner, "changes", id).Acceptance.Ready })
	}
	resumed := guideCLI(t, owner, file, "joint-status\n")
	if !strings.Contains(resumed, "Joint alpha + beta: ready for a manual decision") || gitInCheckout(h, h.repo, "show-ref") != refs {
		t.Fatal(resumed)
	}
	// A new individual review changes the combined scope without changing
	// the writer request. The original submission must never spend again.
	var alpha string
	for _, w := range cliJSON[core.WorkerList](owner, "list").Workers {
		if w.ID == workers["alpha"].ID {
			alpha = w.LatestRequestID
		}
	}
	reviewer := cliJSON[testReceipt](owner, "review", alpha, "--reviewer-runtime", "codex")
	pollUntil(t, func() bool {
		change := cliJSON[core.RequestChanges](owner, "changes", alpha)
		return change.Acceptance.Ready && change.Review != nil && change.Review.ReviewerRequestID == reviewer.RequestID
	})
	assertReviewCount := func(want int) {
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
	}
	stale := guideCLI(t, owner, file, "joint-status\njoint\njoint-status refreshed\n")
	if strings.Count(stale, "different submission") != 2 || strings.Contains(stale, "ready for a manual decision") {
		t.Fatalf("stale review reused: %s", stale)
	}
	assertReviewCount(3)
	renewed := guideCLI(t, owner, file, "joint-new refreshed\n")
	if !strings.Contains(stale, "joint-new NAME") || !strings.Contains(renewed, "Joint alpha + beta: pending") || strings.Contains(renewed, "Refused") {
		t.Fatalf("no deliberate fresh submission: %s", renewed)
	}
	replay := guideCLI(t, owner, file, "joint-new refreshed\njoint-status refreshed\n")
	if !strings.Contains(replay, "Joint alpha + beta: ready for a manual decision") || strings.Contains(replay, "Refused") || gitInCheckout(h, h.repo, "show-ref") != refs {
		t.Fatalf("named submission did not replay: %s", replay)
	}
	assertReviewCount(4)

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
