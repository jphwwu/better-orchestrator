package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// acpFixture drives a Session's message handling without an OpenCode process.
// What the session writes to OpenCode arrives on replies.
type acpFixture struct {
	session  *Session
	turn     *turnUpdates
	replies  *os.File
	checkout string

	operations []runtime.Operation
	resolved   []string

	questions         []string
	resolvedQuestions []string
}

func newACPFixture(t *testing.T) *acpFixture {
	t.Helper()
	// The host sandbox hides the user's temporary directory, where
	// t.TempDir lies.
	checkout := sandboxtest.HostTempDir(t)
	replies, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = replies.Close()
		_ = input.Close()
	})

	f := &acpFixture{replies: replies, checkout: checkout}
	f.session = &Session{context: t.Context(), input: input, checkout: checkout, sessionID: "session-1", private: true}
	f.turn = &turnUpdates{
		tool:  func(runtime.ToolUpdate) {},
		reply: func(string) {},
		approvals: &runtime.ApprovalObserver{
			Pending: func(_ string, operation runtime.Operation, _ func(runtime.Decision) error) {
				f.operations = append(f.operations, operation)
			},
			Resolved:  func(id string) { f.resolved = append(f.resolved, id) },
			Changed:   func(string) {},
			Completed: func(string, string, *int) {},
		},
		questions: &worker.QuestionObserver{
			Pending: func(id string, _ []worker.QuestionPrompt, _ func(worker.QuestionAnswers) error, _ func() error) {
				f.questions = append(f.questions, id)
			},
			Resolved: func(id string) { f.resolvedQuestions = append(f.resolvedQuestions, id) },
		},
		shellCalls:  make(map[string]approvalCall[shellInput]),
		fetchCalls:  make(map[string]approvalCall[fetchInput]),
		callbackIDs: make(map[string]bool),
		checkout:    checkout,
	}

	return f
}

func (f *acpFixture) handle(t *testing.T, raw string) {
	t.Helper()
	var event message
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		t.Fatal(err)
	}
	if err := f.session.handle(context.Background(), event, f.turn); err != nil {
		t.Fatal(err)
	}
}

func toolCallJSON(kind, status string, input map[string]any, name, title string) string {
	call := map[string]any{
		"toolCallId": "call-1", "title": title, "name": name, "kind": kind, "status": status, "rawInput": input,
	}
	data, _ := json.Marshal(call)
	return string(data)
}

// ask shows a tool call and then requests permission for it, the way OpenCode does.
func (f *acpFixture) ask(t *testing.T, id int, kind, name, title string, input map[string]any) {
	t.Helper()
	f.display(t, kind, name, title, input)
	f.handle(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/request_permission","params":{"sessionId":"session-1","toolCall":%s,`+
		`"options":[{"kind":"allow_once","optionId":"once"},{"kind":"reject_once","optionId":"reject"}]}}`,
		id, toolCallJSON(kind, "pending", input, name, title)))
}

// display reports the call as running, which is when OpenCode shows the
// operation the later permission request is matched against.
func (f *acpFixture) display(t *testing.T, kind, name, title string, input map[string]any) {
	t.Helper()
	update := toolCallJSON(kind, "in_progress", input, name, title)
	f.handle(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":%s}}`,
		strings.Replace(update, "{", `{"sessionUpdate":"tool_call_update",`, 1)))
}

func (f *acpFixture) reply(t *testing.T) string {
	t.Helper()
	buffer := make([]byte, 4096)
	n, err := f.replies.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}

	return string(buffer[:n])
}

func TestOpenCodeReportsPermissionsDeclinedWithoutAsking(t *testing.T) {
	for _, sample := range []struct {
		name, kind, tool, title string
		input                   map[string]any
	}{
		{"network", "execute", "shell", "curl https://example.com", nil},
		{"simulator", "execute", "shell", "xcrun simctl list", nil},
		{"background", "execute", "shell", "sleep 1", map[string]any{"background": true}},
		{"background timeout", "execute", "shell", "pwd", map[string]any{"timeout": 1}},
		{"web fetch", "fetch", "webfetch", "https://example.com", map[string]any{"url": "https://example.com"}},
		{"protected edit", "edit", "edit", "Edit protected file", nil},
	} {
		t.Run(sample.name, func(t *testing.T) {
			f := newACPFixture(t)
			f.turn.approvals = nil
			var refusals []runtime.ToolUpdate
			f.turn.tool = func(update runtime.ToolUpdate) {
				if update.Refusal != "" {
					refusals = append(refusals, update)
				}
			}
			f.session.shellScope = shellScope(WorkerPolicy{Checkout: f.checkout}, os.Environ())
			input := map[string]any{"command": sample.title, "workdir": f.checkout}
			for key, value := range sample.input {
				input[key] = value
			}

			f.ask(t, 1, sample.kind, sample.tool, sample.title, input)
			if len(refusals) != 1 || refusals[0].ItemID != "call-1" || refusals[0].Refusal != runtime.ApprovalsDisabled {
				t.Errorf("the request history is not told why the step was refused: %+v", refusals)
			}

			if decision := f.reply(t); !strings.Contains(decision, `"optionId":"reject"`) || len(f.operations) != 0 {
				t.Fatalf("permission decision = %s, approvals = %+v", decision, f.operations)
			}
			reports := f.turn.takeToolReports()
			if len(reports) != 1 || !strings.Contains(reports[0], "approvals are disabled") ||
				!strings.Contains(reports[0], sample.title) {
				t.Fatalf("permission reports = %q", reports)
			}
		})
	}
}

func TestOpenCodeAllowsWorktreeReadsWithoutAsking(t *testing.T) {
	f := newACPFixture(t)
	f.turn.approvals = nil
	f.session.shellScope = shellScope(WorkerPolicy{Checkout: f.checkout}, os.Environ())

	f.ask(t, 1, "execute", "shell", "pwd", map[string]any{"command": "pwd", "workdir": f.checkout})

	if decision := f.reply(t); !strings.Contains(decision, `"optionId":"once"`) || len(f.operations) != 0 {
		t.Fatalf("permission decision = %s, approvals = %+v", decision, f.operations)
	}
}

func TestReadOnlyOpenCodeDeclinesUnexpectedShellPermission(t *testing.T) {
	f := newACPFixture(t)
	f.turn.approvals = nil
	f.session.private = false

	f.ask(t, 1, "execute", "shell", "pwd", map[string]any{"command": "pwd", "workdir": f.checkout})

	if decision := f.reply(t); !strings.Contains(decision, `"optionId":"reject"`) || len(f.operations) != 0 {
		t.Fatalf("permission decision = %s, approvals = %+v", decision, f.operations)
	}
	// Read-only workers have no shell tool, so this is an anomaly: it is
	// denied without a follow-up report.
	if reports := f.turn.takeToolReports(); len(reports) != 0 {
		t.Fatalf("permission reports = %q", reports)
	}
}

func TestShellApprovalAcceptsWorkdirLikeCwd(t *testing.T) {
	f := newACPFixture(t)
	directory := filepath.Join(f.checkout, "pkg")
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatal(err)
	}

	f.ask(t, 1, "execute", "shell", "go test ./...", map[string]any{"command": "go test ./...", "workdir": directory})

	if len(f.operations) != 1 || f.operations[0].Cwd != directory {
		t.Fatalf("operations = %+v, want one approval in %s", f.operations, directory)
	}
}

func TestShellApprovalRunsInWorkdirWhenBothDirectoriesAreGiven(t *testing.T) {
	f := newACPFixture(t)
	outside := t.TempDir()

	// OpenCode runs the command in workdir, so a harmless cwd must not hide it.
	f.ask(t, 1, "execute", "shell", "ls", map[string]any{"command": "ls", "cwd": f.checkout, "workdir": outside})

	if len(f.operations) != 0 || !strings.Contains(f.reply(t), `"optionId":"reject"`) {
		t.Fatalf("a workdir outside the checkout was offered for approval: %+v", f.operations)
	}
}

func TestShellApprovalRejectsRelativeAndOutsideDirectories(t *testing.T) {
	for name, input := range map[string]map[string]any{
		"relative workdir": {"command": "ls", "workdir": "pkg"},
		"outside cwd":      {"command": "ls", "cwd": os.TempDir()},
	} {
		t.Run(name, func(t *testing.T) {
			f := newACPFixture(t)

			f.ask(t, 1, "execute", "shell", "ls", input)

			if len(f.operations) != 0 || !strings.Contains(f.reply(t), `"optionId":"reject"`) {
				t.Fatalf("approval was offered: %+v", f.operations)
			}
		})
	}
}

func TestShellApprovalDescribesBackgroundAndTimeout(t *testing.T) {
	for name, test := range map[string]struct {
		input map[string]any
		want  []string
		not   string
	}{
		"foreground timeout": {
			input: map[string]any{"command": "make", "cwd": "DIR", "timeout": 5000},
			want:  []string{"after 5000 ms OpenCode moves the command to the background", "keeps running"},
			not:   "timeout 5000 ms)",
		},
		"background": {
			input: map[string]any{"command": "make", "cwd": "DIR", "background": true},
			want:  []string{"runs in the background"},
		},
		"background with timeout": {
			input: map[string]any{"command": "make", "cwd": "DIR", "background": true, "timeout": 900},
			want:  []string{"runs in the background", "stopped after 900 ms"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newACPFixture(t)
			test.input["cwd"] = f.checkout

			f.ask(t, 1, "execute", "shell", "make", test.input)

			if len(f.operations) != 1 {
				t.Fatalf("operations = %+v", f.operations)
			}
			for _, want := range test.want {
				if !strings.Contains(f.operations[0].Rights, want) {
					t.Errorf("rights %q lack %q", f.operations[0].Rights, want)
				}
			}
			if test.not != "" && strings.Contains(f.operations[0].Rights, test.not) {
				t.Errorf("rights %q still say %q", f.operations[0].Rights, test.not)
			}
		})
	}
}

func TestShellApprovalRejectsAChangedBackgroundFlag(t *testing.T) {
	f := newACPFixture(t)
	shown := map[string]any{"command": "make", "cwd": f.checkout}
	f.display(t, "execute", "shell", "make", shown)

	asked := map[string]any{"command": "make", "cwd": f.checkout, "background": true}
	f.handle(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{"sessionId":"session-1","toolCall":%s,`+
		`"options":[{"kind":"allow_once","optionId":"once"},{"kind":"reject_once","optionId":"reject"}]}}`,
		toolCallJSON("execute", "pending", asked, "shell", "make")))

	if len(f.operations) != 0 {
		t.Fatalf("an approval was offered for a command that differs from the one displayed: %+v", f.operations)
	}
}

func TestWebFetchApprovalShowsTheFormat(t *testing.T) {
	for name, test := range map[string]struct {
		input map[string]any
		want  string
	}{
		"explicit": {map[string]any{"url": "https://example.com/doc", "format": "html"}, "Return the page as html"},
		"default":  {map[string]any{"url": "https://example.com/doc"}, "Return the page as markdown"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newACPFixture(t)

			f.ask(t, 1, "fetch", "webfetch", "https://example.com/doc", test.input)

			if len(f.operations) != 1 || f.operations[0].Purpose != test.want ||
				strings.Contains(f.operations[0].Purpose, "No reason supplied") ||
				!strings.HasPrefix(f.operations[0].Rights, "Fetch this URL once") {
				t.Fatalf("operations = %+v, want purpose %q and the redirect rights", f.operations, test.want)
			}
		})
	}
}

func TestCancelRequestResolvesAbandonedQuestionsAndApprovals(t *testing.T) {
	f := newACPFixture(t)
	f.handle(t, `{"jsonrpc":"2.0","id":4,"method":"elicitation/create","params":{"sessionId":"session-1","mode":"form",`+
		`"message":"Which one?","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","title":"Choice"}},"required":["choice"]}}}`)
	f.ask(t, 5, "execute", "shell", "ls", map[string]any{"command": "ls", "cwd": f.checkout})
	if len(f.questions) != 1 || len(f.operations) != 1 {
		t.Fatalf("questions %v, operations %+v", f.questions, f.operations)
	}

	f.handle(t, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":4}}`)
	f.handle(t, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":99}}`)
	f.handle(t, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":5}}`)

	// Each observer ignores IDs it does not know; an ID OpenCode never sent is not forwarded.
	if !slices.Contains(f.resolvedQuestions, "4") || slices.Contains(f.resolvedQuestions, "99") {
		t.Fatalf("resolved questions = %v, want the abandoned request 4 and not 99", f.resolvedQuestions)
	}
	if !slices.Contains(f.resolved, "5") || slices.Contains(f.resolved, "99") {
		t.Fatalf("resolved approvals = %v, want the abandoned request 5 and not 99", f.resolved)
	}
}

// OpenCode would move a read with a timeout to the background, so it never
// runs there without asking. Without the host sandbox, which runs it in the
// foreground instead (TestCommandWithATimeoutRunsInTheHostSandbox), it asks.
func TestReadWithBackgroundTimeoutAsksWithoutTheHostSandbox(t *testing.T) {
	f := newACPFixture(t)
	f.session.shellScope = shellScope(WorkerPolicy{Checkout: f.checkout}, os.Environ(), t.TempDir())
	f.ask(t, 4, "execute", "shell", "pwd", map[string]any{"command": "pwd", "workdir": f.checkout, "timeout": 1})
	if len(f.operations) != 1 {
		t.Fatal("a command with a background timeout needs its own approval")
	}
}

func TestOpenCodeKeepsOnlyTheOriginalHelperSet(t *testing.T) {
	f := newACPFixture(t)
	f.session.processes = &sandbox.ProcessMarker{}
	f.session.process = &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}
	f.session.ownProcesses = map[int]bool{os.Getpid(): true, 0: true}
	f.session.recordOwnProcesses()
	if !f.session.ownProcesses[0] {
		t.Fatal("the runtime replaced its original helper set")
	}
}

func TestGitDriverRequiresApproval(t *testing.T) {
	f := newACPFixture(t)
	for _, args := range [][]string{{"init", "-q"}, {"config", "filter.fixture.clean", "cat"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = f.checkout
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
	f.session.shellScope = shellScope(WorkerPolicy{Checkout: f.checkout}, os.Environ(), t.TempDir())
	f.ask(t, 5, "execute", "shell", "git status", map[string]any{"command": "git status", "workdir": f.checkout})
	if len(f.operations) != 1 {
		t.Fatal("Git with a configured driver must ask")
	}
}

func TestBrokerFailureDoesNotAuthorizeRuntimeGit(t *testing.T) {
	f := newACPFixture(t)
	f.session.shellScope = &sandbox.Scope{Checkout: f.checkout, LookPath: exec.LookPath, Commits: true}
	// The broker cannot run without verified metadata. Even its failure must
	// suppress the original runtime command.
	cmd := "git add ."
	f.ask(t, 1, "execute", "shell", cmd, map[string]any{"command": cmd, "cwd": f.checkout})

	if len(f.operations) != 0 || !strings.Contains(f.reply(t), `"optionId":"reject"`) {
		t.Fatal("the runtime received permission to run the brokered command")
	}
}

func TestOpenCodeDeniesUnsupportedGitWritesWithoutApproval(t *testing.T) {
	for _, test := range []struct {
		command string
		timeout int
	}{
		{"git commit -m change -- file", 0},
		{"git commit -C HEAD", 0},
		{"git commit --reuse-message=HEAD", 0},
		{"git add file && go test ./...", 0},
		{"git switch other && git commit -m change", 0},
		{"git -C ../other add file", 0},
		{"git add file", 1},
	} {
		t.Run(test.command, func(t *testing.T) {
			f := newACPFixture(t)
			f.session.shellScope = &sandbox.Scope{Checkout: f.checkout, LookPath: exec.LookPath, Commits: true}
			f.ask(t, 1, "execute", "shell", test.command, map[string]any{
				"command": test.command, "cwd": f.checkout, "timeout": test.timeout,
			})

			if len(f.operations) != 0 {
				t.Fatalf("unsupported Git write was offered for approval: %+v", f.operations)
			}
			if !strings.Contains(f.reply(t), `"optionId":"reject"`) || !slices.Equal(f.turn.toolReports, []string{sandbox.DeclinedGit(test.command)}) {
				t.Errorf("expected a runtime denial and Git guidance, got reports %q", f.turn.toolReports)
			}
		})
	}
}

func TestOpenCodeRefusesCommitsOfAWorkerWithCommitNever(t *testing.T) {
	policy := func(f *acpFixture) WorkerPolicy {
		return WorkerPolicy{Checkout: f.checkout, SourceCheckout: f.checkout, Git: sandbox.GitMetadata{NoCommit: true}}
	}
	for _, command := range []string{
		"git commit -m change",
		"git add -A && git commit -m change",
		"git commit --amend --no-edit",
		`git commit -m "$(cat message)"`,
	} {
		t.Run(command, func(t *testing.T) {
			f := newACPFixture(t)
			f.session.shellScope = shellScope(policy(f), os.Environ(), t.TempDir())
			f.ask(t, 1, "execute", "shell", command, map[string]any{"command": command, "cwd": f.checkout})

			if len(f.operations) != 0 {
				t.Fatalf("a refused commit was offered for approval: %+v", f.operations)
			}
			if !strings.Contains(f.reply(t), `"optionId":"reject"`) || !slices.Equal(f.turn.toolReports, []string{sandbox.CommitRefusal()}) {
				t.Errorf("expected a runtime denial and the refusal naming git commit, got reports %q", f.turn.toolReports)
			}
		})
	}
}

func TestOpenCodeStillStagesForAWorkerWithCommitNever(t *testing.T) {
	f := newACPFixture(t)
	f.session.shellScope = shellScope(WorkerPolicy{Checkout: f.checkout, SourceCheckout: f.checkout, Git: sandbox.GitMetadata{NoCommit: true}}, os.Environ(), t.TempDir())
	// The fixture has no verified worktree, so the broker itself fails; what
	// matters is that staging is not refused as a commit.
	f.ask(t, 1, "execute", "shell", "git add file", map[string]any{"command": "git add file", "cwd": f.checkout})

	for _, report := range f.turn.toolReports {
		if strings.Contains(report, "commit: never") {
			t.Errorf("staging was refused as a commit: %q", report)
		}
	}
}

func TestOpenCodeStillAllowsCommitsOfAWorkerWithCommitAuto(t *testing.T) {
	f := newACPFixture(t)
	f.session.shellScope = shellScope(WorkerPolicy{Checkout: f.checkout, SourceCheckout: f.checkout, Commit: worker.CommitAuto}, os.Environ(), t.TempDir())
	f.ask(t, 1, "execute", "shell", "git commit -m change", map[string]any{"command": "git commit -m change", "cwd": f.checkout})

	for _, report := range f.turn.toolReports {
		if strings.Contains(report, "commit: never") {
			t.Errorf("a worker with commit: auto was refused: %q", report)
		}
	}
}
