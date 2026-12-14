package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// writerFixture is a fixture whose checkout is a writer's worktree, in a
// closed directory of its own as the service makes it.
type writerFixture struct {
	*fixture
	repository string
}

const writerBranch = "better-orchestrator/worker-1"

func newWriter(t *testing.T, scenario ...string) *writerFixture {
	t.Helper()
	if goruntime.GOOS != "darwin" {
		t.Skip("the Git broker requires macOS")
	}
	f := newFixture(t, scenario...)
	EnableWritersForTest(t)
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "fixture")
	}
	state := canonical(t, f.state())
	f.home = state + "/copilot-home/worker-1"
	w := &writerFixture{fixture: f, repository: canonical(t, t.TempDir())}
	git(t, w.repository, "init", "-q", "-b", "main")
	w.write(t, w.repository+"/a.txt", "one\n")
	git(t, w.repository, "add", ".")
	git(t, w.repository, "commit", "-q", "-m", "start")

	f.checkout = state + "/worktrees/worker-1/worker-1"
	parent := filepath.Dir(f.checkout)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, w.repository, "worktree", "add", "-q", "-b", writerBranch, f.checkout)
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	return w
}

// write writes a file. A change needs another length than before: Git compares
// times by the second here.
func (w *writerFixture) write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (w *writerFixture) descriptor() worker.Descriptor {
	d := w.fixture.descriptor("gpt-6.2-sol")
	d.Role, d.Branch, d.MergeBase = worker.Writing, writerBranch, "refs/heads/main"
	d.CommonGitDir, d.GitDir = w.repository+"/.git", w.repository+"/.git/worktrees/worker-1"
	return d
}

func (w *writerFixture) open(t *testing.T, d worker.Descriptor) *Session {
	t.Helper()
	session, _, err := w.fixture.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	return session.(*Session)
}

// run lets the worker do steps in one request.
func (w *writerFixture) run(t *testing.T, session *Session, steps ...copilottest.Step) (*observed, string, error) {
	t.Helper()
	seen := &observed{}
	_, reply, err := Backend{}.Run(session, seen.request(w.fixture, w.descriptor(), copilottest.Steps(steps...), t.Context()))
	return seen, reply, err
}

// commits are the subjects of the branch's commits, the newest first.
func (w *writerFixture) commits(t *testing.T) []string {
	t.Helper()
	return strings.Split(w.git(t, "log", "--format=%s"), "\n")
}

func (w *writerFixture) git(t *testing.T, arguments ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", w.checkout}, arguments...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", arguments, err)
	}
	return strings.TrimSpace(string(output))
}

// final is the last state of each step by its tool call ID.
func (o *observed) final() map[string]runtime.ToolUpdate {
	o.mu.Lock()
	defer o.mu.Unlock()
	last := map[string]runtime.ToolUpdate{}
	for _, update := range o.tools {
		merged := last[update.ItemID]
		if update.Call != "" {
			merged.Call = update.Call
		}
		if update.Kind == "exec" || merged.Kind == "" {
			merged.Kind = update.Kind
		}
		if update.Status != "" {
			merged.Status, merged.ExitCode = update.Status, update.ExitCode
		}
		if update.Refusal != "" {
			merged.Refusal = update.Refusal
		}
		if update.Output != nil {
			merged.Output = update.Output
		}
		last[update.ItemID] = merged
	}
	return last
}

func TestWriterStaysRefusedWithoutTheTestSwitch(t *testing.T) {
	f := newFixture(t)
	EnableForTest(t)
	d := f.descriptor("gpt-6.2-sol")
	d.Role = worker.Writing
	if _, _, err := f.open(d, ""); err != ErrWriters {
		t.Errorf("open = %v, want ErrWriters", err)
	}
	if restrictions := (Backend{}).StartRestrictions(worker.Writing); restrictions.Role != ErrWriters {
		t.Errorf("start restriction = %v, want ErrWriters", restrictions.Role)
	}
}

func TestWriterEditsRunsATestAndCommitsOnceWhileTheTurnGoesOn(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	seen, reply, err := w.run(t, session,
		copilottest.Step{Edit: w.checkout + "/hello.txt", Content: "hello\n"},
		copilottest.Step{Run: "grep -q hello hello.txt"},
		copilottest.Step{Git: "git add hello.txt"},
		copilottest.Step{Git: "git commit -m 'feat: say hello'"},
		copilottest.Step{Run: "git log --oneline -1"},
		copilottest.Step{Run: "exit 3"},
	)
	if err != nil || !strings.HasSuffix(reply, "Done.") {
		t.Fatalf("reply = %q, %v", reply, err)
	}
	if got := w.commits(t); !slices.Equal(got, []string{"feat: say hello", "start"}) {
		t.Errorf("commits = %q, want exactly one new", got)
	}

	steps := seen.final()
	for id, exit := range map[string]int{"step-2": 0, "step-3": 0, "step-4": 0, "step-5": 0, "step-6": 3} {
		step := steps[id]
		if step.Kind != "exec" || step.Status != "completed" || step.ExitCode == nil || *step.ExitCode != exit {
			t.Errorf("%s = %+v, want a completed command with exit code %d", id, step, exit)
		}
	}
	if call := steps["step-4"].Call; call != "git commit -m 'feat: say hello'" {
		t.Errorf("the commit's step shows %q", call)
	}
	for _, entry := range w.entries() {
		if strings.Contains(string(entry.Result), "allow_always") {
			t.Errorf("an answer allows more than once: %s", entry.Result)
		}
	}
}

func TestRefusedOperationsAreNamedAndTheTurnGoesOn(t *testing.T) {
	w := newWriter(t)
	outside := canonical(t, t.TempDir())
	session := w.open(t, w.descriptor())
	seen, reply, err := w.run(t, session,
		copilottest.Step{Run: "git push origin main"},
		copilottest.Step{Run: "git branch other"},
		copilottest.Step{Edit: outside + "/o.txt", Content: "x", Ask: true},
		copilottest.Step{Git: "git push origin main"},
		copilottest.Step{Git: "git reset --hard HEAD~1"},
		copilottest.Step{Git: "git merge elsewhere"},
		copilottest.Step{Git: "git add a.txt && touch b.txt"},
		copilottest.Step{Edit: w.checkout + "/after.txt", Content: "x"},
		copilottest.Step{Edit: outside + "/o.txt", Content: "x"},
		copilottest.Step{Edit: w.checkout + "/.codex/config.toml", Content: "x"},
		copilottest.Step{Git: "git mv a.txt .codex/config.toml"},
	)
	if err != nil || !strings.Contains(reply, "Done.") {
		t.Fatalf("reply = %q, %v", reply, err)
	}
	steps := seen.final()
	for id, want := range map[string][2]string{
		"step-1": {"git push origin main", "`git push` does not run in the shell"},
		"step-2": {"git branch other", "`git branch` does not run in the shell"},
		"step-3": {outside + "/o.txt", outsideRefusal},
		"step-4": {"git push origin main", "refused `git push`"},
		"step-5": {"git reset --hard HEAD~1", "refused `git reset`"},
		"step-6": {"git merge elsewhere", "refused `git merge`"},
		"step-7": {"git add a.txt && touch b.txt", "refused `touch`"},
		// Copilot refuses these itself and asks for no permission.
		"step-9":  {outside + "/o.txt", outsideRefusal},
		"step-10": {w.checkout + "/.codex/config.toml", agentSettingsRefusal},
	} {
		if step := steps[id]; step.Status != "declined" || step.Call != want[0] || !strings.Contains(step.Refusal, want[1]) {
			t.Errorf("%s = %+v, want %q declined with %q", id, step, want[0], want[1])
		}
	}
	if step := steps["step-3"]; step.Output == nil || *step.Output != outsideRefusal {
		t.Errorf("the refused edit does not show its reason: %+v", step)
	}
	if step := steps["step-11"]; step.ExitCode == nil || *step.ExitCode == 0 {
		t.Errorf("the move into .codex = %+v, want a failure", step)
	}
	if step := steps["step-8"]; step.Status != "completed" {
		t.Errorf("the step after the refusals = %+v", step)
	}
	// The rules of --deny-tool and the Git tool answer the model themselves.
	for text, named := range map[string]bool{"`git branch other`": true, outside + "/o.txt": true, "git push": false} {
		if strings.Contains(reply, text) != named {
			t.Errorf("the reply names %s = %v, want %v: %q", text, !named, named, reply)
		}
	}
	if _, err := os.Lstat(outside + "/o.txt"); err == nil {
		t.Error("the refused edit was made")
	}
	if got := w.commits(t); len(got) != 1 {
		t.Errorf("commits = %q", got)
	}
}

func TestRefusalThatEndsAWritersTurnFailsTheRequest(t *testing.T) {
	w := newWriter(t, copilottest.RefusalEndsTurn)
	session := w.open(t, w.descriptor())
	seen, reply, err := w.run(t, session,
		copilottest.Step{Edit: w.checkout + "/kept.txt", Content: "x"},
		copilottest.Step{Run: "git tag v1"},
		copilottest.Step{Edit: w.checkout + "/never.txt", Content: "x"},
	)
	if err == nil || !strings.Contains(err.Error(), "ended the turn after Better Orchestrator refused the command `git tag v1`") {
		t.Fatalf("request = %q, %v; want a failure that names the operation", reply, err)
	}
	if len(seen.usage) != 1 || seen.usage[0].Final {
		t.Errorf("usage = %+v, want partial tokens", seen.usage)
	}
	if !strings.Contains(reply, "OK") || !strings.Contains(reply, "ended the turn after the last refusal") {
		t.Errorf("reply = %q", reply)
	}
	// The next request of the same session starts clean.
	if _, _, err := w.run(t, session, copilottest.Step{Run: "true"}); err != nil {
		t.Errorf("the next request = %v", err)
	}
}

// A message sent now starts a turn of its own after the one a refusal ended.
// Its model does not finish what the first one left.
func TestRefusalThatEndedATurnCountsAlsoWhenAnotherPromptFollows(t *testing.T) {
	writer := &Session{role: worker.Writing, sessionID: "session-1"}
	turn := &turn{session: writer, open: map[string]bool{"1": true, "2": true}, unanswered: &refusal{"the command `git tag v1`", "a reason"}}
	event := func(agent string) {
		data, _ := json.Marshal(object{"sessionId": "session-1", "agentId": agent, "type": "model.call_start", "data": object{"model": "m"}})
		turn.sessionEvent(data)
	}
	answer := func(id string) {
		turn.takeAnswer(message{ID: json.RawMessage(id), Result: json.RawMessage(`{"stopReason":"end_turn"}`)})
	}
	answer("1")
	event("")
	answer("2")
	if !turn.cutOff() {
		t.Error("the request counts as completed")
	}

	// A refusal in the middle of a turn that goes on does not count.
	turn.cut, turn.unanswered, turn.open = nil, &refusal{}, map[string]bool{"3": true}
	event("subagent")
	if turn.unanswered == nil {
		t.Error("a subagent's model answered the refusal")
	}
	event("")
	answer("3")
	if turn.cutOff() {
		t.Error("a turn that went on counts as cut off")
	}
}

func TestShellStepNamesTheDirectoryItRanIn(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	seen, _, err := w.run(t, session, copilottest.Step{Run: "true", Directory: "/elsewhere"}, copilottest.Step{Run: "true"})
	if err != nil {
		t.Fatal(err)
	}
	var directories []string
	for _, update := range seen.tools {
		if update.Status == "completed" {
			directories = append(directories, update.Directory)
		}
	}
	if !slices.Equal(directories, []string{"/elsewhere", w.checkout}) {
		t.Errorf("directories = %q", directories)
	}
}

func TestWriterThatMustNotCommitMayStage(t *testing.T) {
	w := newWriter(t)
	d := w.descriptor()
	d.Commit = worker.CommitNever
	session := w.open(t, d)
	w.write(t, w.checkout+"/a.txt", "changed\n")
	seen, _, err := w.run(t, session,
		copilottest.Step{Git: "git add a.txt"}, copilottest.Step{Git: "git commit -m x"}, copilottest.Step{Git: "git merge main"},
	)
	if err != nil {
		t.Fatal(err)
	}
	steps := seen.final()
	if step := steps["step-1"]; step.Status != "completed" || *step.ExitCode != 0 {
		t.Errorf("git add = %+v", step)
	}
	if step := steps["step-2"]; step.Status != "declined" || !strings.Contains(step.Refusal, "--commit never") {
		t.Errorf("git commit = %+v, want a refusal that names the option", step)
	}
	if step := steps["step-3"]; step.Status != "declined" {
		t.Errorf("git merge = %+v", step)
	}
	if got := w.commits(t); len(got) != 1 {
		t.Errorf("commits = %q", got)
	}
	if reason := session.shellRefusal("git commit -m x"); !strings.Contains(reason, "--commit never") {
		t.Errorf("git commit in the shell = %q", reason)
	}
}

func TestWriterMergesOnlyItsBase(t *testing.T) {
	w := newWriter(t)
	git(t, w.repository, "branch", "other")
	w.write(t, w.repository+"/b.txt", "base\n")
	git(t, w.repository, "add", ".")
	git(t, w.repository, "commit", "-q", "-m", "base moved")
	session := w.open(t, w.descriptor())
	seen, _, err := w.run(t, session, copilottest.Step{Git: "git merge other"}, copilottest.Step{Git: "git merge main"})
	if err != nil {
		t.Fatal(err)
	}
	steps := seen.final()
	if step := steps["step-1"]; step.Status != "declined" {
		t.Errorf("a merge of another branch = %+v", step)
	}
	if step := steps["step-2"]; step.Status != "completed" || *step.ExitCode != 0 {
		t.Errorf("the merge of the base = %+v", step)
	}
	if _, err := os.Stat(w.checkout + "/b.txt"); err != nil {
		t.Errorf("the base's file is missing: %v", err)
	}
}

func TestTwoGitCallsInOneStepEachRunOnceWithTheirOwnResult(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	w.write(t, w.checkout+"/a.txt", "changed\n")
	seen, _, err := w.run(t, session, copilottest.Step{Together: []copilottest.Step{
		{Git: "git commit -am first"}, {Git: "git add missing.txt"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	steps := seen.final()
	first, second := steps["step-1-1"], steps["step-1-2"]
	if first.Call != "git commit -am first" || *first.ExitCode != 0 || second.Call != "git add missing.txt" || *second.ExitCode == 0 ||
		!strings.Contains(*first.Output, "first") || !strings.Contains(*second.Output, "missing.txt") {
		t.Errorf("first = %q, second = %q", *first.Output, *second.Output)
	}
	if got := w.commits(t); !slices.Equal(got, []string{"first", "start"}) {
		t.Errorf("commits = %q", got)
	}
}

// Copilot exits while the broker runs the commit, or after the branch moved
// and before the result was sent. The commit stands either way, and the index
// belongs to it.
func TestCommitStandsWhenCopilotExitsBeforeItReadsTheResult(t *testing.T) {
	for name, afterCommit := range map[string]bool{"before the branch moved": false, "after the branch moved": true} {
		t.Run(strings.ReplaceAll(name, " ", "-"), func(t *testing.T) {
			w := newWriter(t)
			session := w.open(t, w.descriptor())
			w.write(t, w.checkout+"/a.txt", "changed\n")
			marker := filepath.Join(t.TempDir(), "reached")
			runs := 0
			exitHere := func() {
				if err := os.WriteFile(marker, nil, 0o600); err != nil {
					t.Error(err)
				}
				<-session.conn.exited
			}
			session.gitTool.run = func(ctx context.Context, command string) gitOutcome {
				runs++
				if !afterCommit {
					exitHere()
				}
				outcome := session.runGit(ctx, command)
				if afterCommit {
					if got := w.commits(t); got[0] != "once" {
						t.Errorf("the branch has not moved: %q", got)
					}
					exitHere()
				}
				return outcome
			}

			seen, _, err := w.run(t, session, copilottest.Step{Git: "git commit -am once", ExitWhen: marker})
			if err == nil || !strings.Contains(err.Error(), "ended during the request") {
				t.Fatalf("request = %v, want the exit", err)
			}
			if got := w.commits(t); !slices.Equal(got, []string{"once", "start"}) || runs != 1 {
				t.Errorf("commits = %q after %d runs, want the commit once", got, runs)
			}
			if status := w.git(t, "status", "--porcelain"); status != "" {
				t.Errorf("git status = %q, want the index of the commit", status)
			}
			if _, err := os.Lstat(w.repository + "/.git/worktrees/worker-1/index.lock"); err == nil {
				t.Error("the index stayed locked")
			}
			if step := seen.final()["step-1"]; step.Status != "completed" || step.ExitCode == nil || *step.ExitCode != 0 {
				t.Errorf("the commit's step = %+v", step)
			}
		})
	}
}

func TestRestoredWriterGetsANewToolAndTheOldTokenIsRefused(t *testing.T) {
	w := newWriter(t)
	d := w.descriptor()
	first := w.open(t, d)
	before := first.gitTool
	first.Close()
	if status, _ := callGitTool(t, before, before.token, nil, "git add a.txt", "late"); status != 0 {
		t.Errorf("the closed tool answered with status %d", status)
	}

	d.ResumeSessionID = first.ID()
	second := w.open(t, d)
	if !second.resumed || second.gitTool.token == before.token {
		t.Fatalf("resumed %v, new token %v", second.resumed, second.gitTool.token != before.token)
	}
	if status, _ := callGitTool(t, second.gitTool, before.token, nil, "git add a.txt", "old"); status != 401 {
		t.Errorf("the old token = status %d, want 401", status)
	}
	w.write(t, w.checkout+"/a.txt", "changed\n")
	if _, _, err := w.run(t, second, copilottest.Step{Git: "git commit -am restored"}); err != nil {
		t.Fatal(err)
	}
	if got := w.commits(t); got[0] != "restored" {
		t.Errorf("commits = %q", got)
	}

	// Neither token is in a file of the home.
	for _, token := range []string{before.token, second.gitTool.token} {
		if output, err := exec.Command("grep", "-rl", "-e", token, w.home).Output(); err == nil {
			t.Errorf("the token is in %s", output)
		}
	}
}

func TestWriterDoesNotStartWithoutItsGitTool(t *testing.T) {
	for scenario, want := range map[string]string{
		copilottest.ToolNeedsAuth:     "needs-auth",
		copilottest.ToolNeverConnects: "in time",
	} {
		t.Run(scenario, func(t *testing.T) {
			w := newWriter(t, scenario)
			startup := shortStartup(t)
			_, _, err := Backend{}.Open(t.Context(), startup, w.descriptor(), w.checkout, "")
			if err == nil || !strings.Contains(err.Error(), "Git tool") || !strings.Contains(err.Error(), want) {
				t.Fatalf("open = %v, want the reason %q", err, want)
			}
			if prompts := w.prompts(); len(prompts) != 0 {
				t.Errorf("Copilot got prompts: %q", prompts)
			}
			waitGone(t, w.starts()[0].PID, 2*time.Second)
		})
	}
	w := newWriter(t, copilottest.ToolConnectsLate)
	w.open(t, w.descriptor())
}

func TestOnlyWritersGetTheGitToolAndTheRulesForTheirShell(t *testing.T) {
	w := newWriter(t)
	w.open(t, w.descriptor())
	arguments := w.starts()[0].Args
	if !slices.Contains(arguments, "--allow-tool=better_orchestrator") {
		t.Errorf("the Git tool is not allowed: %q", arguments)
	}
	for _, command := range sandbox.GitWrites() {
		if !slices.Contains(arguments, "--deny-tool=shell(git "+command+")") {
			t.Errorf("the shell may run git %s", command)
		}
	}
	for _, argument := range arguments {
		if strings.HasPrefix(argument, "--allow") && argument != "--allow-tool=better_orchestrator" || argument == "--yolo" {
			t.Errorf("Copilot starts with %s", argument)
		}
	}

	reader := newFixture(t)
	session, _ := reader.openWorker(t)
	defer session.Close()
	if arguments := reader.starts()[0].Args; !slices.Equal(arguments, Arguments) || session.(*Session).gitTool != nil {
		t.Errorf("a read-only worker starts with %q and the tool %v", arguments, session.(*Session).gitTool)
	}
}

func TestWritersCharterNamesTheGitTool(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	if _, _, err := w.run(t, session, copilottest.Step{Run: "true"}); err != nil {
		t.Fatal(err)
	}
	if first := w.prompts()[0]; !strings.Contains(first, gitRule) || strings.Contains(first, readOnlyRule) {
		t.Errorf("the first prompt = %q", first)
	}
}

func TestWriterKeepsAgentSettingsDirectoriesItCannotWrite(t *testing.T) {
	w := newWriter(t)
	w.open(t, w.descriptor())
	files := startPolicy(t, w.starts()[0])
	for _, name := range []string{".codex", ".agents"} {
		path := w.checkout + "/" + name
		if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
			t.Errorf("%s = %v, %v; want an empty directory", name, entries, err)
		}
		if files.writable(path+"/config.toml") || files.writable(path) || !files.readable(path) {
			t.Errorf("%s is writable or closed: %+v", name, files)
		}
	}
	// An empty directory is no change of the worktree.
	if status := w.git(t, "status", "--porcelain", "--ignored"); status != "" {
		t.Errorf("git status = %q", status)
	}
}

func TestWriterIsRefusedWhereItsSandboxCannotProtectTheWorktree(t *testing.T) {
	for name, test := range map[string]struct {
		change func(t *testing.T, w *writerFixture)
		want   string
	}{
		"open parent": {func(t *testing.T, w *writerFixture) {
			if err := os.Chmod(filepath.Dir(w.checkout), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "directory of its own"},
		"settings are a link": {func(t *testing.T, w *writerFixture) {
			// To a directory, so that only the link is wrong.
			if err := errors.Join(os.Mkdir(w.checkout+"/elsewhere", 0o700), os.Symlink("elsewhere", w.checkout+"/.agents")); err != nil {
				t.Fatal(err)
			}
		}, ".agents is not a directory"},
		"settings are a file": {func(t *testing.T, w *writerFixture) { w.write(t, w.checkout+"/.codex", "x") }, ".codex is not a directory"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWriter(t)
			test.change(t, w)
			if _, _, err := w.fixture.open(w.descriptor(), ""); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("open = %v, want a refusal with %q", err, test.want)
			}
			if _, err := os.Stat(w.log); err == nil {
				t.Error("Copilot started")
			}
		})
	}
}

// Nobody else removes the temporary directory when the service dies.
func TestGuardRemovesTheTemporaryDirectoryWhenTheServiceDies(t *testing.T) {
	temporary, err := newTemporaryDirectory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(temporary.remove)
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), temporary.dir.Path()+"/link"); err != nil {
		t.Fatal(err)
	}
	closeNested(t, temporary.dir.Path())
	if err := temporary.close(); err != nil {
		t.Fatal(err)
	}
	running := exec.Command("sleep", "60")
	running.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = running.Wait(); close(ended) }()
	t.Cleanup(func() { _ = processgroup.Kill(running.Process.Pid); <-ended })

	lease, exited, err := guardProcessGroup(running.Process.Pid, temporary.root)
	if err != nil {
		t.Fatal(err)
	}
	// The death of the service closes the lease without a word.
	_ = lease.Close()
	<-exited
	<-ended
	if _, err := os.Lstat(temporary.root); !os.IsNotExist(err) {
		t.Errorf("the temporary directory stayed: %v", err)
	}
	if _, err := os.Lstat(outside); err != nil {
		t.Errorf("a file behind a link was removed: %v", err)
	}
}

// npm's global configuration is closed where Copilot opens the prefix by
// itself, where Node gives no grant, and where a link leads.
func TestPolicyDeniesGlobalCredentialFilesInReadablePlaces(t *testing.T) {
	f := newFixture(t)
	home, readPath := canonical(t, os.Getenv("HOME")), canonical(t, t.TempDir())
	if err := errors.Join(
		os.MkdirAll(home+"/node/bin", 0o700), os.Mkdir(home+"/node/etc", 0o700), os.WriteFile(home+"/node/bin/node", []byte("#!/bin/sh\n"), 0o700),
		os.WriteFile(readPath+"/npmrc", nil, 0o600), os.Symlink(readPath+"/npmrc", home+"/node/etc/npmrc"),
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home+"/node/bin:"+os.Getenv("PATH"))
	d := f.descriptor("gpt-6.2-sol")
	d.ReadDirectories = []string{readPath}
	// The open also compares Copilot's report with these denials.
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	session.Close()
	start := f.starts()[0]
	files := startPolicy(t, start)
	for _, path := range []string{"/usr/local/etc/npmrc", "/opt/homebrew/etc/npmrc", "/opt/homebrew/etc/gitconfig", readPath + "/npmrc"} {
		if !slices.Contains(files.DeniedPaths, canonical(t, path)) {
			t.Errorf("%s is not denied: %v", path, files.DeniedPaths)
		}
	}
	// Git stops at a configuration it may not read.
	if !slices.Contains(start.Variables, "GIT_CONFIG_NOSYSTEM") {
		t.Error("git still looks for its system configuration")
	}
}

// A hard link in the temporary directory is another name of a file elsewhere,
// whose mode the cleanup must not touch.
func TestCleanupKeepsTheModeOfAHardLinkedFile(t *testing.T) {
	for name, clean := range map[string]func(t *testing.T, temporary temporaryDirectory){
		"process end": func(_ *testing.T, temporary temporaryDirectory) { temporary.remove() },
		"guard": func(t *testing.T, temporary temporaryDirectory) {
			running := exec.Command("sleep", "60")
			running.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := running.Start(); err != nil {
				t.Fatal(err)
			}
			lease, exited, err := guardProcessGroup(running.Process.Pid, temporary.root)
			if err != nil {
				t.Fatal(err)
			}
			_ = lease.Close()
			<-exited
			_ = running.Wait()
		},
	} {
		t.Run(strings.ReplaceAll(name, " ", "-"), func(t *testing.T) {
			temporary, err := newTemporaryDirectory()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(temporary.remove)
			tracked := filepath.Join(t.TempDir(), "tracked")
			if err := errors.Join(os.WriteFile(tracked, nil, 0o600), os.Chmod(tracked, 0o440), os.Link(tracked, temporary.dir.Path()+"/linked")); err != nil {
				t.Fatal(err)
			}
			closeNested(t, temporary.dir.Path())
			if err := temporary.close(); err != nil {
				t.Fatal(err)
			}
			clean(t, temporary)
			if _, err := os.Lstat(temporary.root); !os.IsNotExist(err) {
				t.Errorf("the temporary directory stayed: %v", err)
			}
			if info, err := os.Stat(tracked); err != nil || info.Mode().Perm() != 0o440 {
				t.Errorf("the linked file = %v, %v; want its mode kept", info, err)
			}
		})
	}
}

// closeNested leaves directories in path that nobody can write or read.
func closeNested(t *testing.T, path string) {
	t.Helper()
	nested := path + "/closed/deeper"
	if err := errors.Join(os.MkdirAll(nested, 0o700), os.WriteFile(nested+"/file", nil, 0o400), os.Chmod(nested, 0o000), os.Chmod(path+"/closed", 0o500)); err != nil {
		t.Fatal(err)
	}
}

func TestTemporaryDirectoryGoesWithWhatAWorkerClosedInIt(t *testing.T) {
	temporary, err := newTemporaryDirectory()
	if err != nil {
		t.Fatal(err)
	}
	// Behind links lie a directory and its mode that are not the worker's.
	outside := t.TempDir()
	if err := errors.Join(os.Chmod(outside, 0o500), os.Symlink(outside, temporary.dir.Path()+"/link")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o700) })
	closeNested(t, temporary.dir.Path())
	if err := temporary.close(); err != nil {
		t.Fatal(err)
	}
	temporary.remove()
	if _, err := os.Lstat(temporary.root); !os.IsNotExist(err) {
		t.Errorf("the temporary directory stayed: %v", err)
	}
	if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("a directory behind a link was changed: %v, %v", info, err)
	}
}

// The policy of a writer opens what its builds read and leaves out what would
// open more.
func TestBuildPathsLeaveOutWhatWouldOpenMoreThanAToolchain(t *testing.T) {
	newFixture(t)
	home := canonical(t, os.Getenv("HOME"))
	checkout := canonical(t, t.TempDir())
	for _, path := range []string{home + "/go/pkg/mod", home + "/.ssh/mods", home + "/state/runtime-records", checkout + "/mods", home + "/.local/go"} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(home+"/.ssh/mods", home+"/linked"); err != nil {
		t.Fatal(err)
	}
	in := policyInputs{home: home + "/state/copilot-home/a", checkout: checkout, stores: []sandbox.SecretStore{{Path: home + "/.ssh"}, {Path: home + "/state", State: true}}}
	got := buildPaths([]string{
		home + "/go/pkg/mod", home + "/missing", home, filepath.Dir(home), home + "/.ssh/mods", home + "/linked", home + "/state", home + "/state/runtime-records",
		// A shared prefix, as the root of a Go installation or a JDK.
		home + "/.local", home + "/.local/share", checkout + "/mods", filepath.Dir(checkout),
	}, in)
	if !slices.Equal(got, []string{home + "/go/pkg/mod"}) {
		t.Errorf("build paths = %v", got)
	}

	// Also without a state directory in the home, which would be caught first.
	in = policyInputs{home: "/elsewhere/copilot-home/a", checkout: checkout}
	if got := buildPaths([]string{home, filepath.Dir(home), filepath.Dir(checkout)}, in); len(got) != 0 {
		t.Errorf("build paths = %v, want none around the home directory or the checkout", got)
	}
}

// A Node in a shared prefix must not open its neighbors.
func TestWorkerReadsNodeBelowTheHomeButNotItsCredentials(t *testing.T) {
	f := newFixture(t)
	node := canonical(t, os.Getenv("HOME")) + "/.local"
	credentials := []string{"etc/npmrc", "share/opencode/auth.json", "share/opencode/opencode.db", "bin/other", "lib/other"}
	for _, name := range append([]string{"bin/node", "include/node/node_version.h", "lib/node_modules/npm/package.json"}, credentials...) {
		if err := errors.Join(os.MkdirAll(filepath.Dir(node+"/"+name), 0o700), os.WriteFile(node+"/"+name, []byte("#!/bin/sh\n"), 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", node+"/bin:"+os.Getenv("PATH"))
	session, _ := f.openWorker(t)
	session.Close()
	files := startPolicy(t, f.starts()[0])
	for _, name := range []string{"bin/node", "include/node/node_version.h", "lib/node_modules/npm/package.json"} {
		if path := node + "/" + name; !files.readable(path) || files.writable(path) {
			t.Errorf("%s is closed or writable: %+v", name, files)
		}
	}
	for _, name := range credentials {
		if files.readable(node + "/" + name) {
			t.Errorf("%s is readable", name)
		}
	}
}

// The base brings agent settings and drops them again. The directory must
// stay, because the sandbox protects it only while it exists.
func TestMergesKeepTheWritersAgentSettingsDirectory(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	merge := func() {
		t.Helper()
		seen, _, err := w.run(t, session, copilottest.Step{Git: "git merge main"})
		for _, step := range seen.final() {
			if err != nil || step.ExitCode == nil || *step.ExitCode != 0 {
				t.Fatalf("merge = %+v, %v", step, err)
			}
		}
	}
	w.write(t, w.repository+"/.codex/config.toml", "# base\n")
	git(t, w.repository, "add", ".codex")
	git(t, w.repository, "commit", "-q", "-m", "settings")
	merge()
	if _, err := os.Stat(w.checkout + "/.codex/config.toml"); err != nil {
		t.Errorf("the base's settings are missing: %v", err)
	}
	git(t, w.repository, "rm", "-q", ".codex/config.toml")
	git(t, w.repository, "commit", "-q", "-m", "no settings")
	merge()
	if entries, err := os.ReadDir(w.checkout + "/.codex"); err != nil || len(entries) != 0 {
		t.Errorf(".codex = %v, %v; want it empty", entries, err)
	}
}

// permissionOf asks a writer's session about one request in the measured
// form, after change.
func permissionOf(session *Session, id string, tool object, change func(params, tool object)) string {
	tool["toolCallId"], tool["status"] = id, "pending"
	params := object{"sessionId": session.sessionID, "toolCall": tool, "options": []object{
		{"optionId": "once", "kind": "allow_once"}, {"optionId": "always", "kind": "allow_always"}, {"optionId": "no", "kind": "reject_once"},
	}}
	if change != nil {
		change(params, tool)
	}
	data, _ := json.Marshal(params)
	_, reason := session.decidePermission(data)
	return reason
}

func commandRequest(command string) object {
	return object{"title": command, "kind": "execute", "rawInput": object{"command": command, "commands": []string{"x"}}}
}

func editRequest(path string) object {
	return object{"title": "Edit file", "kind": "edit", "locations": []object{{"path": path}}, "rawInput": object{
		// The body is measured: a changed SQL comment looks like a file name.
		"fileName": path, "diff": "\ndiff --git a" + path + " b" + path + "\nindex 0000000..0000000 100644\n--- a" + path + "\n+++ b" + path +
			"\n@@ -1,3 +1,3 @@\n--- a comment\n+++ plus\n b\n-rename from here\n+diff --git a/x b/y\n",
	}}
}

// writerPermissions is a writer's session without a process.
func writerPermissions(t *testing.T) (session *Session, temp string) {
	t.Helper()
	root := canonical(t, t.TempDir())
	checkout, temp := root+"/wt", root+"/tmp"
	for _, directory := range []string{checkout + "/.codex", checkout + "/.agents", checkout + "/sub", temp, root + "/outside"} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(checkout+"/.git", []byte("gitdir: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"out": root + "/outside", "inside": checkout + "/sub", "nowhere": root + "/missing"} {
		if err := os.Symlink(target, checkout+"/"+link); err != nil {
			t.Fatal(err)
		}
	}
	return &Session{
		sessionID: "session-1", role: worker.Writing, checkout: checkout, askedCommands: map[string]bool{},
		policy: filesystemPolicy{
			ReadwritePaths: []string{temp, checkout}, ReadonlyPaths: []string{checkout + "/.git", checkout + "/.codex", checkout + "/.agents"},
		},
	}, temp
}

func TestWritersPermissionTable(t *testing.T) {
	session, temp := writerPermissions(t)
	wt, outside := session.checkout, filepath.Dir(session.checkout)+"/outside"
	next := 0
	ask := func(tool object, change func(params, tool object)) string {
		next++
		return permissionOf(session, strconv.Itoa(next), tool, change)
	}

	for _, command := range []string{"go test ./...", "echo x > file", "cat > f <<'E'\nx\nE", "git status && git diff", "sh build.sh", "git stash list"} {
		if reason := ask(commandRequest(command), nil); reason != "" {
			t.Errorf("%q refused: %s", command, reason)
		}
	}
	for command, want := range map[string]string{
		"git push": "`git push`", "go test ./... && git commit -m x": "`git commit`", "git -C sub checkout main": "`git checkout`",
		"git tag v1": "`git tag`", "git stash": "`git stash`", "git config user.name x": "`git config`", "sh -c 'git add .'": "`git add`",
	} {
		if reason := ask(commandRequest(command), nil); !strings.HasPrefix(reason, want) || !strings.Contains(reason, gitToolTitle) {
			t.Errorf("%q = %q, want a refusal that names %s and the tool", command, reason, want)
		}
	}

	for path, want := range map[string]string{
		wt + "/new.txt": "", wt + "/sub/deep/new.txt": "", wt + "/inside/x": "", temp + "/message": "", wt + "/docs/.codex/x": "", wt + "/.codexrc": "",
		outside + "/x": outsideRefusal, wt + "/out/x": outsideRefusal, wt + "/nowhere": outsideRefusal, wt + "/../outside/x": outsideRefusal, "relative.txt": outsideRefusal,
		wt + "/.git": gitFileRefusal, wt + "/.GIT": gitFileRefusal, wt + "/sub/.git/config": gitFileRefusal, wt + "/sub/.GIT/config": gitFileRefusal,
		wt + "/.codex/config.toml": agentSettingsRefusal, wt + "/.CODEX/config.toml": agentSettingsRefusal, wt + "/.agents/x": agentSettingsRefusal,
		wt + "/.agentſ/x": agentSettingsRefusal, wt + "/.codex": agentSettingsRefusal,
	} {
		if reason := ask(editRequest(path), nil); reason != want {
			t.Errorf("edit of %s = %q, want %q", path, reason, want)
		}
	}

	// Where the directory is missing, only the name tells.
	if err := os.Remove(wt + "/.codex"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"/.codex/x", "/.CoDeX/x"} {
		if reason := ask(editRequest(wt+name), nil); reason != agentSettingsRefusal {
			t.Errorf("edit of %s = %q", name, reason)
		}
	}

	raw := func(tool object) object { return tool["rawInput"].(object) }
	for name, test := range map[string]struct {
		tool   object
		change func(params, tool object)
		want   string
	}{
		"fetch":             {object{"title": "Fetch", "kind": "fetch", "rawInput": object{"url": "https://example.com"}}, nil, networkRefusal},
		"unknown kind":      {object{"title": "Delete", "kind": "delete", "rawInput": object{"path": wt + "/a"}}, nil, unknownRefusal},
		"no kind":           {object{"title": "Tool", "rawInput": object{}}, nil, unknownRefusal},
		"MCP tool":          {object{"title": gitToolTitle, "kind": "other", "rawInput": object{"command": "git add ."}}, nil, unknownRefusal},
		"read outside":      {object{"title": pathAccessTitle, "kind": "read", "rawInput": object{"path": outside + "/x"}, "locations": []object{{"path": outside + "/x"}}}, nil, outsideRefusal},
		"another session":   {commandRequest("ls"), func(params, _ object) { params["sessionId"] = "session-2" }, unreadableRefusal},
		"no tool call ID":   {commandRequest("ls"), func(_, tool object) { delete(tool, "toolCallId") }, unreadableRefusal},
		"no option":         {commandRequest("ls"), func(params, _ object) { params["options"] = []object{{"optionId": "always", "kind": "allow_always"}} }, unreadableRefusal},
		"command of a list": {commandRequest("ls"), func(_, tool object) { raw(tool)["command"] = []string{"ls"} }, unreadableRefusal},
		"no command":        {commandRequest("ls"), func(_, tool object) { raw(tool)["command"] = " " }, unreadableRefusal},
		"command with more": {commandRequest("ls"), func(_, tool object) { raw(tool)["requestSandboxBypass"] = true }, unreadableRefusal},
		"command twice":     {commandRequest("ls"), func(_, tool object) { raw(tool)["Command"] = "rm" }, unreadableRefusal},
		"call with more":    {commandRequest("ls"), func(_, tool object) { tool["content"] = []string{} }, unreadableRefusal},
		"no longer pending": {commandRequest("ls"), func(_, tool object) { tool["status"] = "completed" }, unreadableRefusal},
		"edit without path": {editRequest(wt + "/a"), func(_, tool object) { raw(tool)["fileName"] = "" }, unreadableRefusal},
		"edit without diff": {editRequest(wt + "/a"), func(_, tool object) { delete(raw(tool), "diff") }, unreadableRefusal},
		"commands null":     {commandRequest("ls"), func(_, tool object) { raw(tool)["commands"] = nil }, unreadableRefusal},
		"a command null":    {commandRequest("ls"), func(_, tool object) { raw(tool)["commands"] = []any{nil} }, unreadableRefusal},
		"diff null":         {editRequest(wt + "/a"), func(_, tool object) { raw(tool)["diff"] = nil }, unreadableRefusal},
		"empty diff":        {editRequest(wt + "/a"), func(_, tool object) { raw(tool)["diff"] = "" }, unreadableRefusal},
		"another old name": {editRequest(wt + "/a"), func(_, tool object) {
			raw(tool)["diff"] = strings.Replace(raw(tool)["diff"].(string), "--- a"+wt+"/a", "--- a"+outside+"/x", 1)
		}, unreadableRefusal},
		"another new name": {editRequest(wt + "/a"), func(_, tool object) {
			raw(tool)["diff"] = strings.Replace(raw(tool)["diff"].(string), "+++ b"+wt+"/a", "+++ b"+outside+"/x", 1)
		}, unreadableRefusal},
		"another location": {editRequest(wt + "/a"), func(_, tool object) { tool["locations"] = []object{{"path": outside + "/x"}} }, unreadableRefusal},
		"two locations": {editRequest(wt + "/a"), func(_, tool object) {
			tool["locations"] = []object{{"path": wt + "/a"}, {"path": outside + "/x"}}
		}, unreadableRefusal},
		"move of a file": {editRequest(wt + "/a"), func(_, tool object) { tool["title"] = "Move and update file" }, unreadableRefusal},
		"diff of another file": {editRequest(wt + "/a"), func(_, tool object) {
			raw(tool)["diff"] = raw(tool)["diff"].(string) + "diff --git a" + outside + "/x b" + outside + "/x\n"
		}, unreadableRefusal},
		"diff of a rename": {editRequest(wt + "/a"), func(_, tool object) { raw(tool)["diff"] = "rename from " + outside + "/x\n" }, unreadableRefusal},
	} {
		if reason := ask(test.tool, test.change); reason != test.want {
			t.Errorf("%s = %q, want %q", name, reason, test.want)
		}
	}
	if _, reason := session.decidePermission(json.RawMessage(`{"sessionId":`)); reason == "" {
		t.Error("a broken request was allowed")
	}

	// Measured requests that a stricter check would refuse.
	redirect := commandRequest("echo hi > b.txt")
	raw(redirect)["commands"] = []string{}
	empty := editRequest(wt + "/empty.txt")
	empty["title"] = "Create file"
	raw(empty)["diff"] = "\ndiff --git a" + wt + "/empty.txt b" + wt + "/empty.txt\ncreate file mode 100644\nindex 0000000..0000000\n--- a/dev/null\n+++ b" +
		wt + "/empty.txt\n@@ -1,0 +1,1 @@\n+\n"
	for name, tool := range map[string]object{"redirect without a program": redirect, "new empty file": empty} {
		if reason := ask(tool, nil); reason != "" {
			t.Errorf("%s refused: %s", name, reason)
		}
	}
}

// Copilot's second request for a command counts as one also when the first
// could not be read.
func TestRequestThatCannotBeReadTakesItsID(t *testing.T) {
	for name, change := range map[string]func(params, tool object){
		"command of a list": func(_, tool object) { tool["rawInput"].(object)["command"] = []string{"ls"} },
		"kind of a number":  func(_, tool object) { tool["kind"] = 1 },
		"title of a list":   func(_, tool object) { tool["title"] = []string{} },
		"options of a text": func(params, _ object) { params["options"] = "x" },
	} {
		session, _ := writerPermissions(t)
		if reason := permissionOf(session, "same", commandRequest("ls"), change); reason != unreadableRefusal {
			t.Errorf("%s: first request = %q", name, reason)
		}
		if reason := permissionOf(session, "same", commandRequest("ls"), nil); reason != repeatedCommandRefusal {
			t.Errorf("%s: second request = %q, want it refused as repeated", name, reason)
		}
	}
	// A path request comes before the command it belongs to, with its ID.
	session, temp := writerPermissions(t)
	path := object{"title": pathAccessTitle, "kind": "read", "rawInput": object{"path": temp}, "locations": []object{{"path": temp}}}
	if reason := permissionOf(session, "same", path, nil); reason != "" {
		t.Errorf("path request = %q", reason)
	}
	if reason := permissionOf(session, "same", commandRequest("ls "+temp), nil); reason != "" {
		t.Errorf("the command after its path request = %q", reason)
	}
}

// The first answer was a yes, and the second request for the same call would
// run the command outside the sandbox.
func TestSecondRequestForAnAllowedCommandIsRefused(t *testing.T) {
	session, _ := writerPermissions(t)
	if reason := permissionOf(session, "same", commandRequest("go test ./..."), nil); reason != "" {
		t.Fatalf("first request refused: %s", reason)
	}
	if reason := permissionOf(session, "same", commandRequest("go test ./..."), nil); reason != repeatedCommandRefusal {
		t.Errorf("second request = %q", reason)
	}
}
