package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unsafe"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestFailureCauseAfterALongHTMLHead(t *testing.T) {
	filler := strings.Repeat(".box { margin: 0 }\n", 8000)
	for name, page := range map[string]string{
		"style":   "<html><head><style>" + filler + "</style></head><body><p>" + demoCause + "</p></body></html>",
		"comment": "<html><head></head><body><!--" + filler + "--><p>" + demoCause + "</p></body></html>",
	} {
		text := codexHTTPError(page)
		m := withFailure(failedWorkerModel(80, 24, core.RuntimeCodex), text)
		if got, want := m.failureCause(m.data.Workers[0]), "HTTP 400 Bad Request · "+demoCause; got != want {
			t.Errorf("%s: cause = %q, want %q", name, got, want)
		}
		if strings.Contains(allHistory(m), "margin: 0") {
			t.Errorf("%s: the collapsed history shows the page", name)
		}
		if !strings.Contains(allHistory(shortcut(m, tea.KeyCtrlT)), "margin: 0") {
			t.Errorf("%s: the full error is not accessible", name)
		}
		// Later frames do not parse the page again.
		if allocs := testing.AllocsPerRun(10, func() { summarizeFailure(text) }); allocs != 0 {
			t.Errorf("%s: %v allocations for a summary already read", name, allocs)
		}
	}
}

func TestFailureSummaryCacheIsBounded(t *testing.T) {
	reset := func() {
		summaryCache.Lock()
		defer summaryCache.Unlock()
		clear(summaryCache.entries)
		summaryCache.bytes = 0
	}
	reset()
	t.Cleanup(reset)

	// held checks the bounds and returns the number of entries.
	held := func() int {
		t.Helper()
		summaryCache.Lock()
		defer summaryCache.Unlock()
		total := 0
		for raw, summary := range summaryCache.entries {
			total += len(raw) + len(summary.line)
		}
		if total != summaryCache.bytes || total > failureCacheBytes || len(summaryCache.entries) > failureCachedEntries {
			t.Fatalf("%d entries hold %d bytes, counted %d", len(summaryCache.entries), total, summaryCache.bytes)
		}
		return len(summaryCache.entries)
	}

	// Three of these fit, so the fourth starts the cache over.
	body := strings.Repeat("x", 600<<10)
	for i, want := range []int{1, 2, 3, 1, 2, 3, 1} {
		summarizeFailure(fmt.Sprintf("error %d: %s", i, body))
		if got := held(); got != want {
			t.Errorf("after message %d: %d entries, want %d", i, got, want)
		}
	}

	huge := "HTTP 502: " + strings.Repeat("y", failureCacheBytes)
	if got := summarizeFailure(huge).line; !strings.HasPrefix(got, "HTTP 502 Bad Gateway · y") {
		t.Errorf("summary of an error too large to keep = %.60q", got)
	}
	if got := held(); got != 1 {
		t.Errorf("an error too large to keep left %d entries", got)
	}

	for i := range failureCachedEntries + 1 {
		summarizeFailure(fmt.Sprintf("error %d: %s", i, body[:failureCachedBytes]))
		held()
	}

	// What is kept does not point into the buffer the error was cut from.
	reset()
	buffer := strings.Repeat("z", 8<<10)
	raw := buffer[:failureCachedBytes+1]
	summarizeFailure(raw)
	summaryCache.Lock()
	defer summaryCache.Unlock()
	for key := range summaryCache.entries {
		if unsafe.StringData(key) == unsafe.StringData(buffer) {
			t.Error("the cached error keeps its source buffer")
		}
	}
}

// fullInboxModel has a failed selected worker, seven table rows and a pending
// approval of another worker.
func fullInboxModel(provider core.Runtime) model {
	m := withFailure(failedWorkerModel(80, 24, provider), codexHTTPError(demoPage))
	for _, id := range []string{"w1", "w2", "w3", "w4", "w5", "w6"} {
		m.data.Workers = append(m.data.Workers, core.Worker{
			WorkerIdentity: core.WorkerIdentity{Name: id}, ID: id, Repository: "/src/api", Role: "writing", Runtime: core.RuntimeCodex, Status: "ready",
		})
	}
	m.data.Workers[1].Status = "working"
	m.data.Workers[1].RequestIDs = []string{"r1"}
	m.data.Workers[1].LatestRequestID = "r1"
	m.data.Requests["r1"] = core.Request{
		Receipt: core.Receipt{WorkerID: "w1", RequestID: "r1"}, Task: "Run the tests.", Sender: core.Coordinator, Status: "running",
		Approvals: []core.Approval{{
			ID: "a1", State: "pending",
			Operation: runtime.Operation{Kind: "command", Command: "go test ./...", Cwd: "/src/api", Purpose: "Run the tests", Rights: "Write access"},
		}},
	}
	m.inboxOpen = true
	return m
}

func TestFullInboxKeepsFailureActionsAndPendingDecision(t *testing.T) {
	for _, provider := range []core.Runtime{core.RuntimeCodex, core.RuntimeClaudeCode} {
		for _, variant := range []string{"plain", "uncertain write", "draft error"} {
			m := fullInboxModel(provider)
			switch variant {
			case "uncertain write":
				request := m.data.Requests["r9"]
				request.UncertainWrite = true
				m.data.Requests["r9"] = request
			case "draft error":
				m.drafts["w9"] = draft{text: []rune("again"), notice: "Draft kept", err: errors.New("send failed")}
			}

			whole := strings.Join(screen(m), "\n")
			footer := strings.Join(screen(m)[m.height-m.footerHeight():], "\n")
			pinned := historyText(m)
			want := []string{"HTTP 400 Bad Request", demoCause, "Ctrl+R retry", "F1 close", "Ctrl+T"}
			if variant == "uncertain write" {
				want = append(want, "may have changed files")
			}
			for _, text := range want {
				if !strings.Contains(pinned, text) {
					t.Errorf("%s %s: history lacks %q:\n%s", provider, variant, text, whole)
				}
			}
			for _, text := range []string{"NEEDS YOU · 1", "F4 review"} {
				if !strings.Contains(whole, text) {
					t.Errorf("%s %s: the pending decision lacks %q:\n%s", provider, variant, text, whole)
				}
			}
			if !strings.Contains(footer, "Ctrl+R retry") {
				t.Errorf("%s %s: footer lacks the retry:\n%s", provider, variant, whole)
			}
			restart := provider != core.RuntimeClaudeCode
			if got := strings.Contains(footer, "F8 restart"); got != restart {
				t.Errorf("%s %s: footer offers F8 = %t:\n%s", provider, variant, got, whole)
			}
			if got := strings.Contains(pinned, "F8 restart"); got != restart {
				t.Errorf("%s %s: history offers F8 = %t:\n%s", provider, variant, got, whole)
			}
			if len(screen(m)) != m.height {
				t.Errorf("%s %s: %d screen lines", provider, variant, len(screen(m)))
			}

			m = shortcut(m, tea.KeyCtrlT)
			if rows := m.historyHeight(); rows < 4 {
				t.Errorf("%s %s: only %d rows for the full error:\n%s", provider, variant, rows, strings.Join(screen(m), "\n"))
			}
			if !strings.Contains(historyText(m), demoCause) || !strings.Contains(strings.Join(screen(m), "\n"), "F4 review") {
				t.Errorf("%s %s: the full error pushed away the cause or the decision:\n%s", provider, variant, strings.Join(screen(m), "\n"))
			}
		}
	}
}

func TestPinnedFailureCutsTheCauseBeforeTheActions(t *testing.T) {
	text := codexHTTPError(strings.Repeat("rejected ", 30))
	m := withFailure(failedWorkerModel(80, 24, core.RuntimeCodex), text)
	lines := m.failureLines(m.data.Workers[0], 40, 3)
	pinned := ansi.Strip(strings.Join(lines, " "))
	for _, want := range []string{"HTTP 400", "…", "Ctrl+R retry", "F1 close"} {
		if len(lines) != 3 || !strings.Contains(pinned, want) {
			t.Errorf("%d lines lack %q: %s", len(lines), want, pinned)
		}
	}
}
