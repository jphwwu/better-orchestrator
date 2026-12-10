package integration

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
)

const (
	simulatorTool = "worktree_simulator_test"
	simulatorTest = "xcodebuild test -scheme App -destination 'platform=iOS Simulator,name=iPhone 17'"
	// slowSimulatorTest makes the fake xcodebuild run for run-seconds.
	slowSimulatorTest = simulatorTest + " -only-testing:SlowTests"
)

// fakeXcodebuild puts a fake xcodebuild first on the service's PATH, in a
// directory the writer gets as a read path, so the host sandbox can run
// it. A slow test records its pid in the worktree and runs for runSeconds.
func fakeXcodebuild(t *testing.T, runSeconds int) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bo-fake-xcodebuild-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "fake xcodebuild $*"
case "$*" in *SlowTests*) echo $$ > xcodebuild.pid; sleep ` + strconv.Itoa(runSeconds) + `;; esac
echo "** TEST SUCCEEDED **"
`
	if err := os.WriteFile(filepath.Join(dir, "xcodebuild"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// commitSimulatorTestList commits the repository's list of simulator tests.
func commitSimulatorTestList(h *harness, content string) {
	h.t.Helper()
	commitInitialFile(h)
	if err := os.MkdirAll(filepath.Join(h.repo, ".better-orchestrator"), 0700); err != nil {
		h.t.Fatal(err)
	}
	writeTestFile(h.t, filepath.Join(h.repo, ".better-orchestrator", "simulator-tests"), content)
	gitInCheckout(h, h.repo, "add", ".better-orchestrator")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "List simulator tests")
}

func startSimulatorWriter(h *harness, fakeBin string, extra ...string) testReceipt {
	h.t.Helper()
	args := append([]string{"start", "--repo", h.repo, "--role", "writing", "--simulator-tests", "--read-path", fakeBin, "--no-review",
		"--task", "Run the simulator tests."}, extra...)
	return cliJSON[testReceipt](h, args...)
}

// A Codex writer with --simulator-tests runs a listed test through the tool
// in the service's host sandbox for simulator tests, without any approval
// or TUI confirmation, under approval policy never and with
// --ask-approvals. A command the list does not cover is refused naming the
// list, and an edit of the list in the worker's worktree changes nothing.
func TestCodexWriterRunsListedSimulatorTestsThroughTheService(t *testing.T) {
	for _, askApprovals := range []bool{false, true} {
		t.Run("ask-approvals="+strconv.FormatBool(askApprovals), func(t *testing.T) {
			fakeBin := fakeXcodebuild(t, 0)
			model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
				{command: simulatorTest, tool: simulatorTool},
				{command: "xcodebuild build-for-testing -scheme App -destination 'platform=iOS Simulator,name=iPhone 17'", tool: simulatorTool},
				{command: "printf 'xcodebuild build-for-testing *\\n' >> .better-orchestrator/simulator-tests"},
				{command: "xcodebuild build-for-testing -scheme App -destination 'platform=iOS Simulator,name=iPhone 17'", tool: simulatorTool},
				{command: "xcrun simctl boot 'iPhone 17'", tool: simulatorTool},
			}}
			h := newHarness(t, model)
			commitSimulatorTestList(h, "# Simulator tests\nxcodebuild test *\nxcrun simctl boot *\n")

			var extra []string
			if askApprovals {
				extra = append(extra, "--ask-approvals")
			}
			receipt := startSimulatorWriter(h, fakeBin, extra...)
			result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
			if result.Status != "completed" || !result.SimulatorTests {
				t.Fatalf("request %s, simulator_tests %t (%s)", result.Status, result.SimulatorTests, result.Error)
			}
			if len(result.Approvals) != 0 {
				t.Errorf("the run asked for approvals: %+v", result.Approvals)
			}

			ran := model.output(0)
			if !strings.Contains(ran, "fake xcodebuild test -scheme App") || !strings.Contains(ran, "** TEST SUCCEEDED **") ||
				!strings.Contains(ran, "host sandbox for simulator tests") || !strings.Contains(ran, "exit code 0") {
				t.Errorf("the listed test did not run through the service:\n%s", ran)
			}
			for _, index := range []int{1, 3, 4} {
				if output := model.output(index); !strings.Contains(output, ".better-orchestrator/simulator-tests") || strings.Contains(output, "fake xcodebuild") {
					t.Errorf("step %d was not refused naming the list:\n%s", index, output)
				}
			}
			if output := model.output(4); !strings.Contains(output, "line 3: xcrun simctl boot *") {
				t.Errorf("the refusal does not name the ignored line:\n%s", output)
			}
			if !model.received(simulatorTool) {
				t.Error("the thread did not offer the simulator test tool")
			}
		})
	}
}

// Without the option the thread offers no simulator tool.
func TestCodexWriterWithoutSimulatorTestsGetsNoTool(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{{command: "true"}}}
	h := newHarness(t, model)
	commitSimulatorTestList(h, "xcodebuild test *\n")

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--no-review", "--task", "Run the simulator tests.")
	if result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); result.Status != "completed" || result.SimulatorTests {
		t.Fatalf("request %s, simulator_tests %t (%s)", result.Status, result.SimulatorTests, result.Error)
	}
	if model.received(simulatorTool) {
		t.Error("a writer without the option was offered the simulator test tool")
	}
}

// A listed test waits for a heavy-command slot, shown as the wait and never
// as a stall, then runs longer than the stall limit without being reported
// stalled; it counts as one heavy command.
func TestCodexSimulatorTestWaitsForASlotAndIsNeverStalled(t *testing.T) {
	wait := slotWait(t)
	longHarness(t, wait)
	runSeconds := 8
	fakeBin := fakeXcodebuild(t, runSeconds)
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{{command: slowSimulatorTest, tool: simulatorTool}}}
	h := newHarness(t, model)
	commitSimulatorTestList(h, "xcodebuild test *\n")
	held := holdEverySlot(t, h)

	receipt := startSimulatorWriter(h, fakeBin, "--stall-after", "2s")
	waitInSlotQueue(t, h, receipt.RequestID, held, wait)

	store, err := heavyslots.Open(filepath.Join(h.stateDir, "heavy-slots"), func() int { return 1 })
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Duration(runSeconds) * time.Second)
	for time.Now().Before(deadline) {
		status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
		if status.Status == "completed" {
			break
		}
		if status.Stalled != nil || status.Status != "working" {
			t.Fatalf("while the test ran: %s, stalled %+v", status.Status, status.Stalled)
		}
		if usage := store.Usage(); usage.Running > 1 {
			t.Fatalf("%d heavy commands run for one simulator test", usage.Running)
		}
		time.Sleep(time.Second)
	}
	result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if result.Status != "completed" || !strings.Contains(model.output(0), "** TEST SUCCEEDED **") {
		t.Fatalf("request %s (%s):\n%s", result.Status, result.Error, model.output(0))
	}
	if usage := store.Usage(); usage.Running != 0 {
		t.Fatalf("running after the request = %d", usage.Running)
	}
}

// A cancel during the wait for a slot ends the request at once; a cancel
// during the run ends the test's process group.
func TestCodexSimulatorTestCancelEndsTheWaitAndTheRun(t *testing.T) {
	t.Run("wait", func(t *testing.T) {
		fakeBin := fakeXcodebuild(t, 0)
		model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{{command: simulatorTest, tool: simulatorTool}}}
		h := newHarness(t, model)
		commitSimulatorTestList(h, "xcodebuild test *\n")
		held := holdEverySlot(t, h)
		receipt := startSimulatorWriter(h, fakeBin)
		pollUntilContext(t, h.context, func() bool {
			status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
			return status.HeavySlot != nil && status.HeavySlot.Waiting
		})

		started := time.Now()
		cliJSON[cancelReceipt](h, "cancel", receipt.WorkerID)
		result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
		if result.Status != "canceled" || time.Since(started) > 20*time.Second {
			t.Fatalf("request %s after %s", result.Status, time.Since(started))
		}
		held.Release()
		if strings.Contains(model.output(0), "fake xcodebuild") {
			t.Errorf("the canceled test ran:\n%s", model.output(0))
		}
	})

	t.Run("run", func(t *testing.T) {
		fakeBin := fakeXcodebuild(t, 300)
		model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{{command: slowSimulatorTest, tool: simulatorTool}}}
		h := newHarness(t, model)
		commitSimulatorTestList(h, "xcodebuild test *\n")
		receipt := startSimulatorWriter(h, fakeBin)
		tree := waitForWritingCheckout(h, receipt.WorkerID)
		pidFile := filepath.Join(tree.Path, "xcodebuild.pid")
		var pid int
		pollUntilContext(t, h.context, func() bool {
			data, err := os.ReadFile(pidFile)
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			return err == nil && pid > 0
		})

		cliJSON[cancelReceipt](h, "cancel", receipt.WorkerID)
		if result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); result.Status != "canceled" {
			t.Fatalf("request %s", result.Status)
		}
		pollUntilContext(t, h.context, func() bool { return syscall.Kill(pid, 0) != nil })
	})
}

// Two writers' simulator tests and a third writer's check share the
// machine's heavy-command limit of two: at most two of them run at a time.
func TestCodexSimulatorTestsAndACheckShareTheHeavyCommandLimit(t *testing.T) {
	runSeconds := 6
	fakeBin := fakeXcodebuild(t, runSeconds)
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{{command: slowSimulatorTest, tool: simulatorTool}}}
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if strings.Contains(string(body), "Implement the export") {
			scriptedReply(w, r)
			return
		}
		model.ServeHTTP(w, r)
	}))
	commitSimulatorTestList(h, "xcodebuild test *\n")
	settings, err := json.Marshal(map[string]any{"context_warning_threshold": 80, "heavy_command_limit": 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.stateDir, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}

	receipts := []testReceipt{startSimulatorWriter(h, fakeBin), startSimulatorWriter(h, fakeBin),
		cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--no-review",
			"--task", "Implement the export", "--check", "sleep "+strconv.Itoa(runSeconds))}

	store, err := heavyslots.Open(filepath.Join(h.stateDir, "heavy-slots"), func() int { return 2 })
	if err != nil {
		t.Fatal(err)
	}
	most, waited := 0, false
	for done := 0; done < len(receipts); {
		if usage := store.Usage(); usage.Running > 2 {
			t.Fatalf("%d heavy commands run at once", usage.Running)
		} else {
			most = max(most, usage.Running)
		}
		done = 0
		for _, receipt := range receipts {
			status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
			if status.HeavySlot != nil && status.HeavySlot.Waiting {
				waited = true
			}
			if status.Status == "completed" || status.Status == "failed" || status.Status == "canceled" {
				done++
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, receipt := range receipts {
		if result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); result.Status != "completed" {
			t.Fatalf("request %s: %s (%s)", receipt.RequestID, result.Status, result.Error)
		}
	}
	if most != 2 || !waited {
		t.Fatalf("at most %d ran at once, a command waited: %t", most, waited)
	}
}
