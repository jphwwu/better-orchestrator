package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type grantFixture struct {
	t        *testing.T
	service  *Service
	checkout string
	scope    sandbox.Scope
}

func newGrantFixture(t *testing.T) *grantFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "checkout")
	state := filepath.Join(root, "state")
	for _, dir := range []string{checkout, state} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	service := &Service{
		requestState: newRequestState(state), pendingApprovals: make(map[string]pendingApproval),
		trustedCommandsFile: filepath.Join(state, "trusted-commands.json"),
	}
	return &grantFixture{t: t, service: service, checkout: checkout,
		scope: sandbox.Scope{Checkout: checkout, LookPath: exec.LookPath}}
}

func (f *grantFixture) worker(repository string) *workerRun {
	run := &workerRun{worker: Worker{ID: "worker_" + filepath.Base(f.t.TempDir()), Repository: repository, Role: readOnly}}
	f.service.workers = append(f.service.workers, run)
	return run
}

func (f *grantFixture) request(run *workerRun) *requestRun {
	cancelContext, cancel := context.WithCancel(context.Background())
	f.t.Cleanup(cancel)
	request := &requestRun{request: Request{Receipt: Receipt{WorkerID: run.worker.ID, RequestID: "request_" + filepath.Base(f.t.TempDir())}, Status: working}, cancelContext: cancelContext}
	addFixtureRequest(f.t, f.service, run, request)
	run.active = request
	return request
}

// command returns the operation a backend reports for a shell command,
// with the grant it can offer.
func (f *grantFixture) command(item, command string) runtime.Operation {
	f.t.Helper()
	operation := runtime.Operation{ItemID: item, Kind: "command", Command: command, Cwd: f.checkout, Purpose: "test", Rights: "once"}
	if invocation, err := sandbox.Grantable(command, f.checkout, f.scope); err == nil {
		operation.Invocation = &invocation
		operation.Grant = invocation.Pattern().String()
	}
	return operation
}

// answers records the decisions a backend received.
type answers map[string][]runtime.Decision

func (a answers) answer(item string) func(runtime.Decision) error {
	return func(decision runtime.Decision) error {
		a[item] = append(a[item], decision)
		return nil
	}
}

func (f *grantFixture) pendingID(request *requestRun, item string) string {
	f.t.Helper()
	for _, approval := range request.request.Approvals {
		if approval.ItemID == item && approval.State == "pending" {
			return approval.ID
		}
	}
	f.t.Fatalf("no pending approval for %s: %+v", item, request.request.Approvals)
	return ""
}

func (f *grantFixture) approval(request *requestRun, item string) Approval {
	for _, approval := range request.request.Approvals {
		if approval.ItemID == item {
			return approval
		}
	}
	f.t.Fatalf("no approval for %s", item)
	return Approval{}
}

func TestAllowForThisWorkerCoversLaterMatchingCommandsOfThatWorkerOnly(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	got := answers{}
	run := f.worker("/repo")
	request := f.request(run)
	observer := f.service.approvalObserver(run, request)

	observer.Pending("1", f.command("first", "make check"), got.answer("first"))
	if err := f.service.DecideApproval(f.pendingID(request, "first"), "allow-worker"); err != nil {
		t.Fatal(err)
	}
	if first := f.approval(request, "first"); first.State != "allowed" || !strings.Contains(first.Reason, "make check *") {
		t.Errorf("decided approval = %+v", first)
	}

	observer.Pending("2", f.command("later", "make check V=1"), got.answer("later"))
	observer.Pending("3", f.command("other-pattern", "make lint"), got.answer("other-pattern"))
	observer.Pending("4", f.command("not-grantable", "make check && curl https://example.com"), got.answer("not-grantable"))

	if len(got["first"]) != 1 || got["first"][0] != runtime.AllowGranted {
		t.Errorf("first decision = %v, want the granted allow", got["first"])
	}
	if len(got["later"]) != 1 || got["later"][0] != runtime.AllowGranted {
		t.Errorf("matching command decisions = %v, want an allow without asking", got["later"])
	}
	if later := f.approval(request, "later"); later.State != "allowed" || !strings.Contains(later.Reason, "for this worker") {
		t.Errorf("matching command record = %+v", later)
	}
	for _, item := range []string{"other-pattern", "not-grantable"} {
		if len(got[item]) != 0 || f.approval(request, item).State != "pending" {
			t.Errorf("%s was answered %v; it must ask", item, got[item])
		}
	}

	otherWorker := f.worker("/repo")
	otherRequest := f.request(otherWorker)
	f.service.approvalObserver(otherWorker, otherRequest).Pending("5", f.command("other-worker", "make check"), got.answer("other-worker"))
	if len(got["other-worker"]) != 0 {
		t.Error("another worker's command ran under the grant")
	}
}

func TestGrantEndsWithTheRequest(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	got := answers{}
	run := f.worker("/repo")
	request := f.request(run)
	f.service.approvalObserver(run, request).Pending("1", f.command("first", "make check"), got.answer("first"))
	if err := f.service.DecideApproval(f.pendingID(request, "first"), "allow-worker"); err != nil {
		t.Fatal(err)
	}

	// The worker's next request (a follow-up, or the one after a cancel or
	// a restart) starts without grants.
	next := f.request(run)
	f.service.approvalObserver(run, next).Pending("2", f.command("next", "make check"), got.answer("next"))
	if len(got["next"]) != 0 || f.approval(next, "next").State != "pending" {
		t.Errorf("the grant outlived its request: %v", got["next"])
	}
}

func TestCanceledRequestGetsNoGrantedAllow(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	got := answers{}
	run := f.worker("/repo")
	request := f.request(run)
	observer := f.service.approvalObserver(run, request)
	observer.Pending("1", f.command("first", "make check"), got.answer("first"))
	if err := f.service.DecideApproval(f.pendingID(request, "first"), "allow-worker"); err != nil {
		t.Fatal(err)
	}

	request.cancel = func() {}
	cancelContext, cancel := context.WithCancel(context.Background())
	cancel()
	request.cancelContext = cancelContext
	observer.Pending("2", f.command("after-cancel", "make check"), got.answer("after-cancel"))
	if len(got["after-cancel"]) != 0 {
		t.Errorf("a canceled request ran a command under its grant: %v", got["after-cancel"])
	}
}

func TestAllowForThisWorkerNeedsAGrantableCommand(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	got := answers{}
	run := f.worker("/repo")
	request := f.request(run)
	observer := f.service.approvalObserver(run, request)

	push := f.command("push", "git push origin main")
	push.Grant = "git push *" // a backend bug must not make it grantable
	observer.Pending("1", push, got.answer("push"))
	if err := f.service.DecideApproval(f.pendingID(request, "push"), "allow-worker"); err == nil {
		t.Error("a command that leaves the worktree was granted for the worker")
	}
	if f.approval(request, "push").Grant != "" {
		t.Error("the review offered a grant for a command without a parsed invocation")
	}
	if err := f.service.DecideApproval(f.pendingID(request, "push"), "trust-repository"); err == nil {
		t.Error("a command without a repository list was trusted")
	}
	if len(got["push"]) != 0 {
		t.Errorf("refused decisions still answered the worker: %v", got["push"])
	}
}

func TestAllowForThisWorkerAlsoAnswersMatchingPendingCommands(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	got := answers{}
	run := f.worker("/repo")
	request := f.request(run)
	observer := f.service.approvalObserver(run, request)
	observer.Pending("1", f.command("first", "make check"), got.answer("first"))
	observer.Pending("2", f.command("second", "make check -j4"), got.answer("second"))
	observer.Pending("3", f.command("third", "make lint"), got.answer("third"))

	if err := f.service.DecideApproval(f.pendingID(request, "first"), "allow-worker"); err != nil {
		t.Fatal(err)
	}
	if len(got["second"]) != 1 || got["second"][0] != runtime.AllowGranted || f.approval(request, "second").State != "allowed" {
		t.Errorf("waiting matching command: %v, %+v", got["second"], f.approval(request, "second"))
	}
	if len(got["third"]) != 0 {
		t.Error("a different pattern was answered")
	}
}

// A list confirmed while reviewing one runtime's worker covers only that
// runtime: the sandboxes differ (Codex blocks the network, OpenCode and
// Claude Code do not), and the review showed only the first one's rights.
func TestRepositoryTrustedCommandsConfirmedForOneRuntimeAskForAnother(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	got := answers{}
	list := trustedList(t, "digest-one", "make check *")

	codexWorker := f.worker("/repo")
	codexWorker.worker.Runtime = RuntimeCodex
	codexRequest := f.request(codexWorker)
	codexRequest.trusted = list
	f.service.approvalObserver(codexWorker, codexRequest).Pending("1", f.command("codex", "make check"), got.answer("codex"))
	offer := f.approval(codexRequest, "codex").TrustedCommands
	if offer == nil || offer.Runtime != RuntimeCodex {
		t.Fatalf("the offer does not name the runtime it covers: %+v", offer)
	}

	openCodeWorker := f.worker("/repo")
	openCodeWorker.worker.Runtime = RuntimeOpenCode
	openCodeRequest := f.request(openCodeWorker)
	openCodeRequest.trusted = list
	f.service.approvalObserver(openCodeWorker, openCodeRequest).Pending("2", f.command("opencode", "make check"), got.answer("opencode"))

	if err := f.service.DecideApproval(f.pendingID(codexRequest, "codex"), "trust-repository"); err != nil {
		t.Fatal(err)
	}
	if len(got["opencode"]) != 0 || f.approval(openCodeRequest, "opencode").State != "pending" {
		t.Errorf("a list confirmed for Codex allowed an OpenCode command: %v", got["opencode"])
	}

	later := f.worker("/repo")
	later.worker.Runtime = RuntimeClaudeCode
	laterRequest := f.request(later)
	laterRequest.trusted = list
	f.service.approvalObserver(later, laterRequest).Pending("3", f.command("claude", "make check"), got.answer("claude"))
	if len(got["claude"]) != 0 {
		t.Errorf("a list confirmed for Codex allowed a Claude Code command: %v", got["claude"])
	}
}

// A confirmation that cannot be recorded allows nothing and leaves the
// approval waiting for the user.
func TestUnrecordedTrustConfirmationAllowsNothing(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	f.service.trustedCommandsFile = filepath.Join(f.checkout, "missing", "trusted-commands.json")
	got := answers{}
	run := f.worker("/repo")
	request := f.request(run)
	request.trusted = trustedList(t, "digest-one", "make check *")
	f.service.approvalObserver(run, request).Pending("1", f.command("first", "make check"), got.answer("first"))

	if err := f.service.DecideApproval(f.pendingID(request, "first"), "trust-repository"); err == nil {
		t.Fatal("the decision succeeded without a recorded confirmation")
	}
	if len(got["first"]) != 0 {
		t.Errorf("the worker was answered: %v", got["first"])
	}
	if approval := f.approval(request, "first"); approval.State != "pending" || approval.Reason != "" {
		t.Errorf("approval after the failed confirmation = %+v", approval)
	}
	data, err := os.ReadFile(filepath.Join(f.service.stateDir, request.request.RequestID+".json"))
	if err != nil || !strings.Contains(string(data), `"state":"pending"`) || strings.Contains(string(data), `"state":"allowed"`) {
		t.Errorf("recorded state after the failed confirmation: %s (%v)", data, err)
	}
}

func trustedList(t *testing.T, digest string, lines ...string) worker.TrustedCommands {
	t.Helper()
	list := worker.TrustedCommands{Digest: digest}
	for _, line := range lines {
		pattern, err := sandbox.ParsePattern(line)
		if err != nil {
			t.Fatal(err)
		}
		list.Patterns = append(list.Patterns, pattern)
	}
	return list
}

func TestRepositoryTrustedCommandsAreConfirmedOncePerRepositoryAndContent(t *testing.T) {
	t.Parallel()
	f := newGrantFixture(t)
	got := answers{}
	list := trustedList(t, "digest-one", "make check *", "make lint")

	run := f.worker("/repo")
	request := f.request(run)
	request.trusted = list
	observer := f.service.approvalObserver(run, request)
	observer.Pending("1", f.command("first", "make check"), got.answer("first"))
	offer := f.approval(request, "first").TrustedCommands
	if offer == nil || offer.Digest != "digest-one" || strings.Join(offer.Patterns, "|") != "make check *|make lint" {
		t.Fatalf("the review did not show the repository's list: %+v", offer)
	}
	observer.Pending("2", f.command("unlisted", "make docs"), got.answer("unlisted"))
	if f.approval(request, "unlisted").TrustedCommands != nil {
		t.Error("a command the list does not cover offered the list")
	}

	if err := f.service.DecideApproval(f.pendingID(request, "first"), "trust-repository"); err != nil {
		t.Fatal(err)
	}
	if len(got["first"]) != 1 || got["first"][0] != runtime.AllowGranted {
		t.Errorf("first decision = %v", got["first"])
	}
	info, err := os.Stat(f.service.trustedCommandsFile)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("confirmation file: %v, %v", info, err)
	}

	// Another worker of the same repository with the same list.
	sibling := f.worker("/repo")
	siblingRequest := f.request(sibling)
	siblingRequest.trusted = list
	f.service.approvalObserver(sibling, siblingRequest).Pending("3", f.command("sibling", "make lint"), got.answer("sibling"))
	if len(got["sibling"]) != 1 || got["sibling"][0] != runtime.AllowGranted {
		t.Errorf("the confirmed list asked again: %v", got["sibling"])
	}
	if reason := f.approval(siblingRequest, "sibling").Reason; !strings.Contains(reason, "trusted commands") {
		t.Errorf("reason = %q", reason)
	}

	// A changed list and another repository ask again.
	for _, other := range []struct {
		item, repository string
		list             worker.TrustedCommands
	}{
		{"changed", "/repo", trustedList(t, "digest-two", "make check *", "make lint")},
		{"elsewhere", "/other", list},
	} {
		run := f.worker(other.repository)
		request := f.request(run)
		request.trusted = other.list
		f.service.approvalObserver(run, request).Pending("x", f.command(other.item, "make lint"), got.answer(other.item))
		if len(got[other.item]) != 0 || f.approval(request, other.item).TrustedCommands == nil {
			t.Errorf("%s: answered %v without a new confirmation", other.item, got[other.item])
		}
	}
}
