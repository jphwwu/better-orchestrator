package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

func TestRuntimeCleanupAfterCloseAndCrash(t *testing.T) {
	runRuntimeCleanupCycles(t, 1)
}

func TestRuntimeCleanupOnPrivateMCPDisconnect(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS writer sandbox")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := newHarness(t, http.NotFoundHandler())
	commitInitialFile(h)
	session := connectSession(h, "cleanup", "--session", "clean")
	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
	t.Cleanup(func() {
		_ = session.Close()
		cleanRuntimeFixtureRecords(t, info.StateDir)
	})
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "commit": "never", "task": independent,
	})
	status := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if status.Status != "completed" || status.AckID == "" {
		t.Fatalf("private request = %s, ack %q", status.Status, status.AckID)
	}
	mcpJSON[core.DeliveryAck](h, session, "ack_delivery", map[string]any{"ack_id": status.AckID})

	dir := runtimeowner.Directory(info.StateDir, receipt.WorkerID)
	ids, err := runtimeowner.Pending(dir)
	if err != nil || len(ids) != 1 {
		t.Fatalf("worker attempt records = %v, %v", ids, err)
	}
	path := filepath.Join(dir, ids[0]+".json")
	record := readCleanupRecord(t, path)
	if record.Ended || record.Temporary == nil {
		t.Fatalf("expected a live registered runtime, got %+v", record)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	cleanupWorkerFixture{record: record, path: path}.requireCollected(t)
}

// A fixture that runs the service in the test process owns the temporary
// directory of its runtimes. A result without an acknowledgement keeps a Codex
// writer's private directory past the shutdown, and the record that names it
// goes with the fixture's state directory, so nothing could collect it later.
func TestRuntimeCleanupOfInProcessServiceFixtures(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS writer sandbox")
	}
	for _, tc := range []struct {
		name, task string
		abort      bool
	}{
		{"after a successful run", independent, false},
		{"after an aborted run", pendingQuestionTask, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			t.Setenv("TMPDIR", parent)
			var private string
			t.Run("fixture", func(t *testing.T) {
				service, _, repo, state := openMCPServerService(t, t.TempDir())
				receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Role: "writing", Task: tc.task})
				if tc.abort {
					pollUntil(t, func() bool {
						status, _ := service.Status(receipt.RequestID)
						return len(status.Questions) > 0
					})
				} else if status := waitForMCPServerRequest(t, service, receipt.RequestID); status.Status != "completed" {
					t.Fatalf("writer = %+v", status)
				}

				dir := runtimeowner.Directory(state, receipt.WorkerID)
				ids, err := runtimeowner.Pending(dir)
				if err != nil || len(ids) != 1 {
					t.Fatalf("worker attempt records = %v, %v", ids, err)
				}
				private = readCleanupRecord(t, filepath.Join(dir, ids[0]+".json")).Temporary.Path
				if _, err := os.Stat(private); err != nil {
					t.Fatal(err)
				}
				if tc.abort {
					// Skipping ends the fixture the way a failure does,
					// through the same cleanups, without failing the suite.
					t.SkipNow()
				}
			})

			if private == "" {
				t.Fatal("the fixture never had a private directory")
			}
			if _, err := os.Lstat(private); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the fixture left its private directory %s: %v", private, err)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 0 {
				t.Errorf("the parent temporary directory holds %v, %v", entries, err)
			}
		})
	}
}

func TestRuntimeCleanupOneHundredCycles(t *testing.T) {
	if os.Getenv("BETTER_ORCHESTRATOR_TEST_RUNTIME_CLEANUP_100") != "1" {
		t.Skip("set BETTER_ORCHESTRATOR_TEST_RUNTIME_CLEANUP_100=1 to run all 100 cycles")
	}
	runRuntimeCleanupCycles(t, 100)
}

type cleanupWorkerFixture struct {
	h       *harness
	owner   *harness
	receipt testReceipt
	tree    workerCheckout
	record  runtimeowner.Record
	path    string
}

func runRuntimeCleanupCycles(t *testing.T, cycles int) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS writer sandboxes")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	copilottest.Install(t, executable)
	copilottest.Set(t, copilottest.ScenarioVariable, copilottest.IgnoreEOF)
	for cycle := range cycles {
		t.Run(fmt.Sprintf("cycle-%03d", cycle+1), func(t *testing.T) {
			// Both services are live together, each with its own repository
			// and state directory. Each service runs a different fake.
			codex := newHarness(t, http.NotFoundHandler())
			copilot := newHarness(t, http.NotFoundHandler())
			cleanRuntimeFixtures(t, codex)
			cleanRuntimeFixtures(t, copilot)
			commitInitialFile(codex)
			commitInitialFile(copilot)

			closedCodex := startCleanupWorker(t, codex, "codex", sendNowUnconfirmedTask, partialReply)
			closedCopilot := startCleanupWorker(t, copilot, "copilot", copilottest.WaitTask, "Waiting.")
			for _, fixture := range []cleanupWorkerFixture{closedCodex, closedCopilot} {
				cliJSON[core.CancelResult](fixture.owner, "cancel", fixture.receipt.WorkerID)
				fixture.acknowledge(t, "canceled")
				cliJSON[core.CloseResult](fixture.owner, "close", fixture.receipt.WorkerID, "--wait")
			}
			for _, fixture := range []cleanupWorkerFixture{closedCodex, closedCopilot} {
				fixture.requireCollected(t)
				fixture.requireWorktree(t)
				fixture.socketStats(t)
			}

			crashedCodex := startCleanupWorker(t, codex, "codex", sendNowUnconfirmedTask, partialReply)
			crashedCopilot := startCleanupWorker(t, copilot, "copilot", copilottest.WaitTask, "Waiting.")
			crashed := []cleanupWorkerFixture{crashedCodex, crashedCopilot}
			var sockets [][]os.FileInfo
			for _, fixture := range crashed {
				sockets = append(sockets, fixture.socketStats(t))
				fixture.h.crash()
				for i, info := range fixture.socketStats(t) {
					if !os.SameFile(info, sockets[len(sockets)-1][i]) {
						t.Fatal("a socket changed before recovery")
					}
				}
			}
			for _, fixture := range crashed {
				fixture.h.startService()
			}
			for i, fixture := range crashed {
				for j, socket := range fixture.socketStats(t) {
					if os.SameFile(socket, sockets[i][j]) {
						t.Fatal("recovery left the crashed service's socket in place")
					}
				}
				pollUntil(t, func() bool {
					fixture.record = readCleanupRecord(t, fixture.path)
					return fixture.record.Ended
				})
				if _, err := os.Stat(fixture.record.Temporary.Path); err != nil {
					t.Fatalf("private files disappeared before the interrupted result was acknowledged: %v", err)
				}
			}
			var busy *os.File
			if cycle == 0 {
				// A foreign process (the test process) holds a file in a
				// proven directory. The file is released after observing refusal.
				marker := filepath.Join(crashedCodex.record.Temporary.Path, "busy")
				busy, err = os.OpenFile(marker, os.O_CREATE|os.O_RDWR, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				defer busy.Close()
				if _, err := busy.WriteString("foreign data"); err != nil {
					t.Fatal(err)
				}
			}
			for _, fixture := range crashed {
				fixture.acknowledge(t, "interrupted")
			}
			if busy != nil {
				crashedCodex.requireBusy(t, busy)
				if err := busy.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for _, fixture := range crashed {
				fixture.requireCollected(t)
				fixture.requireWorktree(t)
			}
		})
	}
}

func startCleanupWorker(t *testing.T, h *harness, name, task, partial string) cleanupWorkerFixture {
	t.Helper()
	owner := inClaudeConversation(h, "runtime-cleanup-fixture")
	args := []string{"start", "--repo", h.repo, "--runtime", name, "--role", "writing", "--commit", "never", "--task", task}
	if name == "copilot" {
		args = append(args, "--model", "gpt-6.2-sol")
	}
	receipt := cliJSON[testReceipt](owner, args...)
	pollUntil(t, func() bool {
		return strings.Contains(cliJSON[testRequest](owner, "status", receipt.RequestID).Reply, partial)
	})
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](owner, "list"), receipt.WorkerID)
	if err := os.WriteFile(filepath.Join(tree.Path, "unsaved.txt"), []byte("keep this work"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := runtimeowner.Directory(h.stateDir, receipt.WorkerID)
	ids, err := runtimeowner.Pending(dir)
	if err != nil || len(ids) != 1 {
		t.Fatalf("worker attempt records = %v, %v", ids, err)
	}
	path := filepath.Join(dir, ids[0]+".json")
	record := readCleanupRecord(t, path)
	if record.Temporary == nil || record.Group <= 1 || record.Started <= 0 || record.Ended {
		t.Fatalf("no live resource registration for the fixture: %+v", record)
	}
	if name == "codex" {
		want, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(h.stateDir), "runtime-tmp"))
		if err != nil || filepath.Dir(record.Temporary.Path) != want {
			t.Fatalf("Codex private directory %s outside fixture temp %s: %v", record.Temporary.Path, want, err)
		}
	}
	started, err := processgroup.LeaderStart(record.Group)
	if err != nil || started != record.Started {
		t.Fatalf("the recorded fixture process is unavailable: %d, %v", started, err)
	}
	if _, err := os.Stat(record.Temporary.Path); err != nil {
		t.Fatal(err)
	}
	fixture := cleanupWorkerFixture{h: h, owner: owner, receipt: receipt, tree: tree, path: path, record: record}
	fixture.requireWorktree(t)
	return fixture
}

func cleanRuntimeFixtures(t *testing.T, h *harness) {
	t.Helper()
	t.Cleanup(func() {
		// This harness owns its service and every worker it started. Settle
		// still requires the birth and sandbox evidence for its processes.
		_ = h.service.Process.Signal(os.Interrupt)
		_ = h.service.Wait()
		cleanRuntimeFixtureRecords(t, h.stateDir)
	})
}

func cleanRuntimeFixtureRecords(t *testing.T, stateDir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), eventDeadline)
	defer cancel()
	root := runtimeowner.Directory(stateDir, "")
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Errorf("list crashed test fixtures: %v", err)
		return
	}
	for _, entry := range dirs {
		dir := filepath.Join(root, entry.Name())
		ids, err := runtimeowner.Pending(dir)
		if err == nil {
			err = runtimeowner.Settle(ctx, dir, ids)
		}
		if err == nil {
			err = runtimeowner.Collect(ctx, dir, func() bool { return true })
		}
		if err != nil {
			t.Errorf("clean crashed test fixtures in %s: %v", dir, err)
		}
	}
}

func readCleanupRecord(t *testing.T, path string) runtimeowner.Record {
	t.Helper()
	var record runtimeowner.Record
	if err := json.Unmarshal([]byte(readFile(t, path)), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func (f cleanupWorkerFixture) acknowledge(t *testing.T, want string) {
	t.Helper()
	status := cliJSON[core.CoordinatorRequest](f.owner, "wait", f.receipt.RequestID)
	if status.Status != want || status.AckID == "" {
		t.Fatalf("wait = %s, ack %q, want %s and a delivery ID", status.Status, status.AckID, want)
	}
	cliJSON[core.DeliveryAck](f.owner, "ack", status.AckID)
}

func (f cleanupWorkerFixture) requireBusy(t *testing.T, busy *os.File) {
	t.Helper()
	// A refusal for a different worker, a previous attempt or an incomplete
	// scan does not establish that the service detected this open file.
	want := fmt.Sprintf("worker %s: keep the private directory of codex attempt %s: lsof reported possible use of the private directory;",
		f.receipt.WorkerID, f.record.Attempt)
	pollUntil(t, func() bool {
		log := readFile(t, filepath.Join(f.h.stateDir, "service.log"))
		if strings.Contains(log, f.record.Temporary.Path) || strings.Contains(log, f.path) {
			f.h.suppressServiceLog = true
			t.Fatal("service log disclosed a private runtime or record path")
		}
		return strings.Contains(log, want)
	})
	record := readCleanupRecord(t, f.path)
	if !record.Ended || record.Attempt != f.record.Attempt || record.Temporary == nil || *record.Temporary != *f.record.Temporary {
		t.Fatal("cleanup failed to retain the settled ownership record")
	}
	open, openErr := busy.Stat()
	current, statErr := os.Lstat(busy.Name())
	if openErr != nil || statErr != nil || !os.SameFile(open, current) {
		t.Fatal("cleanup removed or replaced the open file")
	}
	if data, err := os.ReadFile(busy.Name()); err != nil || string(data) != "foreign data" {
		t.Fatal("cleanup changed the contents of the open file")
	}
}

func (f cleanupWorkerFixture) requireCollected(t *testing.T) {
	t.Helper()
	pollUntil(t, func() bool {
		_, dirErr := os.Lstat(f.record.Temporary.Path)
		_, recordErr := os.Lstat(f.path)
		return errors.Is(dirErr, os.ErrNotExist) && errors.Is(recordErr, os.ErrNotExist)
	})
	pollUntil(t, func() bool {
		started, err := processgroup.LeaderStart(f.record.Group)
		return err == nil && started != f.record.Started
	})
}

func (f cleanupWorkerFixture) requireWorktree(t *testing.T) {
	t.Helper()
	if got := readFile(t, filepath.Join(f.tree.Path, "unsaved.txt")); got != "keep this work" {
		t.Fatalf("unsaved work changed: %q", got)
	}
	worktrees := gitInCheckout(f.h, f.h.repo, "worktree", "list", "--porcelain")
	lines := "\n" + worktrees + "\n"
	if !strings.Contains(lines, "\nworktree "+f.tree.Path+"\n") || !strings.Contains(lines, "\nbranch refs/heads/"+f.tree.Branch+"\n") {
		t.Fatalf("the worker's worktree is no longer registered: %s", worktrees)
	}
}

func (f cleanupWorkerFixture) socketStats(t *testing.T) []os.FileInfo {
	t.Helper()
	var sockets []os.FileInfo
	for _, name := range []string{"coordinator.sock", "tui.sock"} {
		path := filepath.Join(f.h.stateDir, name)
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != 0o600 {
			t.Fatalf("service socket %s has unexpected metadata: %v, %v", path, info, err)
		}
		sockets = append(sockets, info)
	}
	return sockets
}
