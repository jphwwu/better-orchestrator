package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// filterWordingModel holds one worker of each kind the filter tells apart:
// running without a question, awaiting an approval, failed and unread, unread
// reply, read and selected, read reply, and read failure.
// The names have three letters: at 50 columns the table cuts longer ones.
func filterWordingModel(width int) model {
	m := testModel(width, 60)
	// A short tab name leaves the count in view at 50 columns.
	m.sessions = []sessionTab{{info: local.SessionInfo{ID: "a", Label: "repo"}}}
	m.data = core.Snapshot{Requests: map[string]core.Request{}}
	add := func(name, status string, request core.Request) {
		id := "w" + strconv.Itoa(len(m.data.Workers)+1)
		worker := core.Worker{ID: id, Repository: "/src/x", Role: "read-only", Status: status, RequestIDs: []string{"r" + id}, LatestRequestID: "r" + id}
		worker.Name = name
		m.data.Workers = append(m.data.Workers, worker)
		request.Receipt = core.Receipt{WorkerID: id, RequestID: "r" + id}
		request.Task, request.Sender = "Do it.", core.Coordinator
		m.data.Requests["r"+id] = request
	}
	add("run", "working", core.Request{Status: "active"})
	add("ask", "awaiting approval", core.Request{Status: "active", Approvals: []core.Approval{shortApproval("approval_1", 1)}})
	add("bad", "ready", core.Request{Status: "failed", Error: "boom"})
	add("new", "ready", core.Request{Status: "completed", Reply: "New."})
	add("sel", "ready", core.Request{Status: "completed", Reply: "Old.", ResultRead: true})
	add("xx1", "ready", core.Request{Status: "completed", Reply: "Old.", ResultRead: true})
	add("xx2", "ready", core.Request{Status: "failed", Error: "boom", ResultRead: true})

	return m
}

// Acceptance (ticket 82): the title, the footer and the help say that running,
// awaiting and unread work is listed; at 50, 80 and 150 columns the count and
// "+ selected" show; the text alone tells the active filter from the next one.
func TestInboxFilterWordingNamesActiveAndUnreadWorkAtEveryWidth(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			withoutSettings(t)
			m := filterWordingModel(width)
			m.inboxOpen, m.selected = true, 4

			find(t, m, "WORKERS · all 7")
			if text := footerText(m); !strings.Contains(text, "Ctrl+F active & unread") {
				t.Errorf("the footer does not offer the filter: %s", text)
			}

			m.inboxNeedsReading = true
			find(t, m, "WORKERS · active & unread 4 + selected")
			for _, name := range []string{"run", "ask", "bad", "new", "sel"} {
				find(t, m, " "+name+" ")
			}
			text := strings.Join(screen(m), "\n")
			for _, name := range []string{"xx1", "xx2"} {
				if strings.Contains(text, name) {
					t.Errorf("the filter lists the read worker %q:\n%s", name, text)
				}
			}
			if strings.Contains(strings.ToLower(text), "needs reading") {
				t.Errorf("the screen still says needs reading:\n%s", text)
			}
			if footer := footerText(m); !strings.Contains(footer, "Ctrl+F all") {
				t.Errorf("the footer does not offer all workers: %s", footer)
			}
			fitsTheTerminal(t, m)

			var help []string
			for _, line := range m.helpLines(width) {
				help = append(help, ansi.Strip(line.text))
			}
			joined := strings.Join(strings.Fields(strings.Join(help, " ")), " ")
			want := "All workers, or only active & unread: running, awaiting a decision, or with an unread result"
			if !strings.Contains(joined, want) {
				t.Errorf("the help does not explain the filter: %s", joined)
			}
		})
	}
}

// Acceptance (ticket 82): a long tab name gives way to the count and
// "+ selected" of the active filter and to the count of all workers, and the key
// hint shows whole or not at all.
func TestInboxFilterWordingKeepsTheCountBesideALongTabName(t *testing.T) {
	const (
		repository = "better-orchestrator"
		german     = "Überprüfung-der-Änderungen-am-Posteingang"
		japanese   = "受信箱のフィルター表示と件数の確認作業を改善する長い名前"
		active     = " · WORKERS · active & unread 4 + selected"
		all        = " · WORKERS · all 7"
	)
	for _, test := range []struct {
		width       int
		name, shown string
		hint        bool
		// The same title without the filter.
		allShown string
		allHint  bool
	}{
		{50, repository, "better-…", false, repository, true},
		{50, german, "Überprü…", false, "Überprüfung-der-Änderungen-am-…", false},
		{50, japanese, "受信箱…", false, "受信箱のフィルター表示と件数の…", false},
		{80, repository, repository, true, repository, true},
		{80, german, "Überprüfung-der-Änderungen-am-Postein…", false, german, true},
		{80, japanese, "受信箱のフィルター表示と件数の確認作…", false, japanese, false},
		{150, repository, repository, true, repository, true},
		{150, german, german, true, german, true},
		{150, japanese, japanese, true, japanese, true},
	} {
		for _, filtered := range []bool{true, false} {
			mode, shown, count, hint := "active", test.shown, active, test.hint
			if !filtered {
				mode, shown, count, hint = "all", test.allShown, all, test.allHint
			}
			t.Run(strconv.Itoa(test.width)+" "+mode+" "+test.name, func(t *testing.T) {
				withoutSettings(t)
				m := filterWordingModel(test.width)
				m.height, m.sessions[0].info.Label = 24, test.name
				m.inboxOpen, m.selected, m.inboxNeedsReading = true, 4, filtered

				want := " " + shown + count
				if hint {
					want += " · " + m.keys.ctrl("F")
				}
				_, y := find(t, m, "WORKERS ·")
				if line := strings.TrimRight(screen(m)[y], " "); line != want {
					t.Errorf("title is %q, want %q", line, want)
				}
				fitsTheTerminal(t, m)
			})
		}
	}
}

// Acceptance (ticket 82): a saved "needs-reading" still turns the filter on
// after a restart, and Ctrl+F writes no new value.
func TestASavedNeedsReadingFilterIsStillReadAndWritten(t *testing.T) {
	withoutSettings(t)
	root := os.Getenv("BETTER_ORCHESTRATOR_STATE_DIR")
	path := filepath.Join(root, "settings.json")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"context_warning_threshold":70,"inbox_filter":"needs-reading"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	m := startModel(t.Context(), "", nil)
	if !m.inboxNeedsReading {
		t.Fatal("the saved filter is off after the start")
	}
	seeded := filterWordingModel(80)
	m.data, m.sessions, m.current = seeded.data, seeded.sessions, seeded.current
	m.width, m.height, m.discovered, m.inboxOpen = 80, 60, true, true
	find(t, m, "WORKERS · active & unread 4")

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlF})
	find(t, m, "WORKERS · all 7")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlF})
	find(t, m, "WORKERS · active & unread 4")
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `"needs-reading"`) {
		t.Fatalf("the saved filter changed: %s", saved)
	}
}
