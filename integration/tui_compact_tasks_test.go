package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCompactTaskContextForEqualNamesInPTY(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_REPO", "")
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "")
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", fixture)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := prepareHarness(t, nil, suiteBinary, harnessLifetime)
	h.t = t

	const profile = "Review runtime in the profile. ProfileFixtureDetail"
	const checkout = "Review runtime tests in checkout. CheckoutFixtureDetail"
	// Restore completed history so the empty task also reaches the TUI and
	// no worker starts a model turn during this test.
	writeCompactTaskHistory(t, h, profile, checkout)
	h.startService()

	const rows, columns = 24, 80
	terminal := openTerminalWith(h, rows, columns, "tui", "--session", "shared")
	terminal.expectScreen(t, rows, columns, "chat layout", screenHas("Project 0", "V compact"))
	terminal.typeKeys(t, "\x1bv") // Alt+V

	listHasAllWorkers := screenHas("Compact ·", "Project 0", "Project 1", "Project 2",
		"#1 Tempo · Review runtime", "#2 Tempo · Review runtime tests",
		"Untasked", "Calendar", "Imports", "Release", "F2 group")
	checkPreview := func(description, selection, task string) {
		t.Helper()
		screen := terminal.expectScreen(t, rows, columns, description, func(screen string) bool {
			return listHasAllWorkers(screen) && screenHas(selection, "V chat", "Task preview ·", task)(screen)
		})
		preview := rowOf(screen, "Task preview ·")
		lines := strings.Split(screen, "\n")
		if preview < 0 || preview+1 >= len(lines) || !strings.Contains(lines[preview+1], task) {
			t.Fatalf("the selected task is missing from the preview:\n%s", screen)
		}
		list := strings.Join(lines[:preview], "\n")
		if !listHasAllWorkers(list) || strings.Contains(list, "ProfileFixtureDetail") || strings.Contains(list, "CheckoutFixtureDetail") {
			t.Fatalf("unexpected task or list rows:\n%s", screen)
		}
		for _, other := range []string{profile, checkout} {
			if other != task && strings.Contains(screen, other) {
				t.Fatalf("stale task from a different worker:\n%s", screen)
			}
		}
	}
	checkPreview("profile task at 80 × 24", "▌ ○ #1 Tempo", profile)
	terminal.typeKeys(t, "\x1b[B") // Down
	checkPreview("checkout task after changing selection", "▌ ○ #2 Tempo", checkout)

	resize := func(rows, columns uint16) {
		t.Helper()
		if err := pty.Setsize(terminal.input, &pty.Winsize{Rows: rows, Cols: columns}); err != nil {
			t.Fatal(err)
		}
	}
	resize(16, 60)
	shortScreen := func(selection string) func(string) bool {
		return func(screen string) bool {
			return screenHas("Compact ·", selection, "F2 group")(screen) && !strings.Contains(screen, "Task preview")
		}
	}
	terminal.expectScreen(t, 16, 60, "compact list without the preview", shortScreen("▌ ○ #2 Tempo"))
	terminal.typeKeys(t, "\x1b[B")
	terminal.expectScreen(t, 16, 60, "navigation in the short terminal", shortScreen("▌ ○ Untasked"))

	resize(32, 120)
	terminal.expectScreen(t, 32, 120, "missing task at 120 × 32", screenHas("Task preview · Untasked", "Task unavailable"))
	resize(rows, columns)
	checkPreview("missing task back at 80 × 24", "▌ ○ Untasked", "Task unavailable")
	terminal.detach(h.context, t)
}

func writeCompactTaskHistory(t *testing.T, h *harness, profile, checkout string) {
	t.Helper()
	if err := os.MkdirAll(h.stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, record any) {
		t.Helper()
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(h.stateDir, name+".json"), string(data))
	}
	now := time.Now()
	for i, entry := range []struct{ name, task string }{
		{"Tempo", profile}, {"Tempo", checkout}, {"Untasked", ""},
		{"Calendar", ""}, {"Imports", ""}, {"Release", ""},
	} {
		workerID, requestID := fmt.Sprintf("worker_compact_%d", i), fmt.Sprintf("request_compact_%d", i)
		worker := core.Worker{ID: workerID, WorkerIdentity: core.WorkerIdentity{Name: entry.name},
			Repository: h.repo, Runtime: core.RuntimeCodex, Role: "read-only",
			RequestIDs: []string{requestID}, LatestRequestID: requestID}
		request := core.Request{
			Receipt: core.Receipt{RequestID: requestID, WorkerID: workerID, Runtime: worker.Runtime},
			Task:    entry.task, Sender: core.Coordinator, Sequence: 1, Status: "completed", ResultRead: true,
			StartedAt: now.Add(time.Duration(i-10) * time.Second), FinishedAt: now,
		}
		write("worker."+workerID, map[string]any{
			"worker": worker, "worker_owner": fmt.Sprintf("owner-%d", i/2),
			"worker_owner_label": fmt.Sprintf("Project %d", i/2), "worker_owner_label_set": true,
		})
		write(requestID, map[string]any{"request": request, "delivered": true, "finished_since": now})
	}
}
