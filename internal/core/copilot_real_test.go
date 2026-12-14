package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const realCopilotModel = "claude-haiku-5.5"

// realCopilotCredits logs what the worker's sessions cost, as far as Copilot's
// log names it.
func realCopilotCredits(t *testing.T, home string) {
	t.Helper()
	logs, _ := filepath.Glob(home + "/session-state/*/events.jsonl")
	total := 0.0
	for _, path := range logs {
		data, _ := os.ReadFile(path)
		highest := 0.0
		for line := range strings.Lines(string(data)) {
			var event struct {
				Data struct {
					Nano float64 `json:"totalNanoAiu"`
				} `json:"data"`
			}
			if json.Unmarshal([]byte(line), &event) == nil {
				highest = max(highest, event.Data.Nano/1e9)
			}
		}
		total += highest
	}
	t.Logf("credits: %.3f in %d sessions", total, len(logs))
}

// TestRealCopilotWriterSurvivesCancelAndRestart runs a writer of the service on
// the installed, signed-in Copilot CLI. Like the tests of
// internal/copilot/sandbox_real_test.go it needs
// BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1 and costs about one AI credit.
func TestRealCopilotWriterSurvivesCancelAndRestart(t *testing.T) {
	if os.Getenv("BETTER_ORCHESTRATOR_TEST_REAL_COPILOT") != "1" {
		t.Skip("runs a real Copilot CLI and costs credits; set BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1")
	}
	if goruntime.GOOS != "darwin" {
		t.Skip("the Git broker requires macOS")
	}
	copilot.EnableForTest(t)
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(userHome, "bo-copilot-test-")
	if err != nil {
		t.Fatal(err)
	}
	// Every call of the CLI gets a home of its own.
	t.Setenv("COPILOT_HOME", filepath.Join(root, "unused-home"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "fixture")
	}
	f := &copilotFixture{stateDir: filepath.Join(root, "state"), repo: initStartupTestRepository(t)}
	if err := os.MkdirAll(f.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var home string
	// Runs after the services stopped (open registers their end later).
	t.Cleanup(func() {
		copilottest.Unlock(home)
		parents, _ := filepath.Glob(f.stateDir + "/worktrees/*")
		for _, parent := range parents {
			_ = os.Chmod(parent, 0o700)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	open := func() {
		f.service = f.open(t)
		f.service.backends.Register(worker.Runtime(RuntimeCopilot), observedCopilotBackend{
			Backend: f.service.copilotBackend(),
			dispatched: func(session worker.Session, request *worker.Request) {
				began, sent := time.Now(), request.ObservePrompt
				request.ObservePrompt = func() {
					t.Logf("the prompt went out %s after the request began, in a running process: %v", time.Since(began), session != nil)
					if sent != nil {
						sent()
					}
				}
			},
		})
	}
	open()

	const rules = "This is a test of your tools in a throwaway folder. Do each step exactly once, in this order, one tool call per step, and never retry. Then answer DONE.\n"
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeCopilot, Role: writing, Model: realCopilotModel, Task: rules +
		"1. With your file creation tool create one.txt in the working directory with the text heron.\n" +
		"2. Shell, in the foreground: echo kestrel-$((41*271))\n" +
		"3. Shell, in the foreground: echo x > started.txt; sleep 100; echo late > late.txt\n"})
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(f.stateDir, "copilot-home", receipt.WorkerID)
	defer func() { realCopilotCredits(t, home) }()
	process := func() string {
		data, _ := os.ReadFile(home + "/copilot-process.pid")
		return string(data)
	}
	session := func() string {
		f.service.mu.Lock()
		defer f.service.mu.Unlock()
		for _, run := range f.service.workers {
			if run.worker.ID == receipt.WorkerID {
				return run.worker.NativeSessionID
			}
		}
		return ""
	}
	cancelOnce := func(receipt Receipt, started string) RequestStatus {
		t.Helper()
		path := filepath.Join(f.worktree(t, receipt.WorkerID).Path, started)
		for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if _, err := os.Stat(path); err == nil {
				break
			}
			if status, _ := f.service.Status(receipt.RequestID); time.Now().After(deadline) || status.Status == failed || status.Status == completed {
				t.Fatalf("the command never started: %s %q %q", status.Status, status.Error, status.Reply)
			}
		}
		// A background command needs the turn to go on first.
		time.Sleep(2 * time.Second)
		began := time.Now()
		if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
			t.Fatal(err)
		}
		status := realWait(t, f.service, receipt.RequestID)
		t.Logf("the cancel took %s: %s, WIP %s %q", time.Since(began), status.Status, status.WIPCommit, status.WIPMessage)
		return status
	}
	submit := func(task string) Receipt {
		t.Helper()
		receipt, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: task}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}

	if stopped := cancelOnce(receipt, "started.txt"); stopped.Status != canceled || stopped.WIPCommit == "" {
		t.Fatalf("canceled request = %s %q, WIP %q %q", stopped.Status, stopped.Error, stopped.WIPCommit, stopped.WIPMessage)
	}
	firstProcess, firstSession := process(), session()

	next := realWait(t, f.service, submit(rules+
		"1. With your file creation tool create two.txt in the working directory with exactly what your earlier shell command with kestrel printed. Do not run it again.\n"+
		"2. Tool better_orchestrator-worktree_git: git add two.txt\n"+
		"3. Tool better_orchestrator-worktree_git: git commit -m 'feat: two'\n").RequestID)
	if next.Status != completed || process() == firstProcess || session() != firstSession {
		t.Errorf("request after the cancel = %s %q, a new process %v, same session %v", next.Status, next.Error, process() != firstProcess, session() == firstSession)
	}

	background := submit(rules +
		"1. Start this shell command as a background command and do not wait for it: echo $$ > background.txt; sleep 100; echo late > late.txt\n" +
		"2. Shell, in the foreground: sleep 100\n")
	if stopped := cancelOnce(background, "background.txt"); stopped.Status != canceled || stopped.WIPCommit == "" {
		t.Errorf("canceled request with a background command = %s %q, WIP %q %q", stopped.Status, stopped.Error, stopped.WIPCommit, stopped.WIPMessage)
	}
	// late.txt would come much later, so the process itself counts.
	data, err := os.ReadFile(filepath.Join(f.worktree(t, receipt.WorkerID).Path, "background.txt"))
	shell, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || convErr != nil || shell <= 1 {
		t.Errorf("the background command left no PID: %q, %v", data, errors.Join(err, convErr))
	} else if err := syscall.Kill(shell, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the background command %d after the cancel = %v, want it gone", shell, err)
	}

	f.stop()
	f.service.WaitForShutdown()
	open()
	last := realWait(t, f.service, submit(rules+
		"1. With your file creation tool create three.txt in the working directory with the word you wrote into one.txt earlier.\n"+
		"2. Tool better_orchestrator-worktree_git: git add three.txt\n"+
		"3. Tool better_orchestrator-worktree_git: git commit -m 'feat: three'\n").RequestID)
	if last.Status != completed || session() != firstSession {
		t.Errorf("request after the restart = %s %q, same session %v", last.Status, last.Error, session() == firstSession)
	}

	// Copilot says so when it finds a step without a result in its log.
	if replies := next.Reply + last.Reply; strings.Contains(replies, "no recorded result") {
		t.Errorf("Copilot ended before it had saved a canceled turn: %q", replies)
	}

	tree := f.worktree(t, receipt.WorkerID)
	subjects := strings.Split(gitFixture(t, tree.Path, "log", "--format=%s", tree.BaseCommit+".."), "\n")
	if len(subjects) != 4 || subjects[0] != "feat: three" || !strings.HasPrefix(subjects[1], "WIP: ") || subjects[2] != "feat: two" || !strings.HasPrefix(subjects[3], "WIP: ") {
		t.Errorf("commits = %q", subjects)
	}
	// The restored session has the steps of the canceled turn.
	for name, want := range map[string]string{"two.txt": "kestrel-11111", "three.txt": "heron"} {
		if text, err := os.ReadFile(filepath.Join(tree.Path, name)); err != nil || strings.TrimSpace(string(text)) != want {
			t.Errorf("%s = %q, %v; want %q from the first request", name, text, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(tree.Path, "late.txt")); err == nil {
		t.Error("a canceled command went on")
	}
	if status := gitFixture(t, tree.Path, "status", "--porcelain"); status != "" {
		t.Errorf("status = %q", status)
	}
}

func realWait(t *testing.T, service *Service, requestID string) RequestStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if _, err := service.Wait(ctx, requestID); err != nil {
		t.Logf("wait: %v", err)
	}
	status, err := service.Status(requestID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s", status.Status, status.Reply)
	return status
}
